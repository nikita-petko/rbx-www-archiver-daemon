package archive

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const pageStateSchemaVersion = 5

type PageChangeSignals struct {
	BaselineAvailable  bool   `json:"baseline_available"`
	PreviousCrawlID    string `json:"previous_crawl_id,omitempty"`
	PageContentChanged *bool  `json:"page_content_changed,omitempty"`
	IdentityChanged    *bool  `json:"identity_changed,omitempty"`
	AssetSetChanged    *bool  `json:"asset_set_changed,omitempty"`
	BundleLinksChanged *bool  `json:"bundle_links_changed,omitempty"`
	Changed            *bool  `json:"changed,omitempty"`
}

type PageState struct {
	SchemaVersion              int                    `json:"schema_version"`
	RegistryKey                string                 `json:"registry_key"`
	AccessProfile              string                 `json:"access_profile"`
	LastSuccessfulCrawlID      string                 `json:"last_successful_crawl_id"`
	LastSuccessfulAt           time.Time              `json:"last_successful_at"`
	CanonicalPageSHA256        string                 `json:"canonical_page_sha256"`
	NormalizationPolicyVersion string                 `json:"normalization_policy_version,omitempty"`
	ChangeDetectionMode        string                 `json:"change_detection_mode,omitempty"`
	BundleLinksSHA256          string                 `json:"bundle_links_sha256,omitempty"`
	IdentityClassification     string                 `json:"identity_classification"`
	ObservedInternalPageName   string                 `json:"observed_internal_page_name,omitempty"`
	AssetSetSHA256             string                 `json:"asset_set_sha256,omitempty"`
	AssetSetCrawlID            string                 `json:"asset_set_crawl_id,omitempty"`
	BundleValidators           []BundleValidatorState `json:"bundle_validators,omitempty"`
	LayoutMode                 LayoutMode             `json:"layout_mode,omitempty"`
	OmitRegistryKeyFromPaths   bool                   `json:"omit_registry_key_from_paths,omitempty"`
	SourceLayout               SourceLayoutMode       `json:"source_layout,omitempty"`
}

type BundleValidatorState struct {
	URL          string `json:"url"`
	ResponseURL  string `json:"response_url,omitempty"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
	SHA256       string `json:"sha256"`
	ArchivePath  string `json:"archive_path"`
}

type assetDigestInput struct {
	URL    string `json:"url"`
	Kind   string `json:"kind"`
	SHA256 string `json:"sha256"`
}

func ReadPageState(root, registryKey, accessProfile string) (*PageState, error) {
	if strings.TrimSpace(root) == "" || registryKey == "" || accessProfile == "" {
		return nil, fmt.Errorf("archive root, registry key, and access profile are required")
	}
	path := pageStatePath(root, registryKey, accessProfile)
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read page state: %w", err)
	}

	var state PageState
	if err := decodeStrictJSON(data, &state); err != nil {
		return nil, fmt.Errorf("decode page state: %w", err)
	}
	if state.RegistryKey != registryKey ||
		state.AccessProfile != accessProfile ||
		state.LastSuccessfulCrawlID == "" ||
		state.CanonicalPageSHA256 == "" {
		return nil, fmt.Errorf("page state at %q is invalid or incompatible", path)
	}
	if state.SchemaVersion == 1 {
		state.AssetSetSHA256 = ""
		state.AssetSetCrawlID = ""
		state.BundleValidators = nil
	} else if state.SchemaVersion == 2 {
		state.BundleValidators = nil
	} else if state.SchemaVersion != 3 && state.SchemaVersion != 4 && state.SchemaVersion != pageStateSchemaVersion {
		return nil, fmt.Errorf("page state at %q is invalid or incompatible", path)
	}
	if state.SchemaVersion != pageStateSchemaVersion {
		if state.SchemaVersion != 4 {
			state.NormalizationPolicyVersion = "raw-v1"
		}
		state.SchemaVersion = pageStateSchemaVersion
	}
	switch state.ChangeDetectionMode {
	case "", ChangeDetectionModePageContent, ChangeDetectionModeBundleLinksOnly:
	default:
		return nil, fmt.Errorf("page state at %q has an invalid change-detection mode", path)
	}
	for _, validator := range state.BundleValidators {
		if validator.URL == "" || validator.SHA256 == "" || validator.ArchivePath == "" ||
			strings.ContainsAny(validator.ETag+validator.LastModified, "\r\n") {
			return nil, fmt.Errorf("page state at %q has an invalid bundle validator", path)
		}
	}
	return &state, nil
}

func ComparePage(previous *PageState, metadata PageMetadata, rawHTML []byte) (PageChangeSignals, PageState) {
	pageDigestHex := canonicalPageDigest(rawHTML)
	changeDetectionMode := metadata.ChangeDetectionMode
	if changeDetectionMode == "" {
		changeDetectionMode = ChangeDetectionModePageContent
	}
	bundleLinksDigest, bundleLinksComparable := filteredBundleLinksDigest(metadata.BundleReferences, metadata.BundleDiscoveryTruncated)
	current := PageState{
		SchemaVersion:              pageStateSchemaVersion,
		RegistryKey:                metadata.RegistryKey,
		AccessProfile:              metadata.AccessProfile,
		LastSuccessfulCrawlID:      metadata.CrawlID,
		LastSuccessfulAt:           metadata.CrawledAt,
		CanonicalPageSHA256:        pageDigestHex,
		NormalizationPolicyVersion: pageNormalizationPolicyVersion,
		ChangeDetectionMode:        changeDetectionMode,
		BundleLinksSHA256:          bundleLinksDigest,
		IdentityClassification:     metadata.IdentityClassification,
		ObservedInternalPageName:   metadata.ObservedInternalPageName,
	}

	signals := PageChangeSignals{}
	if previous != nil {
		signals.BaselineAvailable = true
		signals.PreviousCrawlID = previous.LastSuccessfulCrawlID

		previousMode := previous.ChangeDetectionMode
		if previousMode == "" {
			previousMode = ChangeDetectionModePageContent
		}
		modeComparable := previousMode == changeDetectionMode
		contentComparable := modeComparable && previous.NormalizationPolicyVersion == pageNormalizationPolicyVersion
		contentChanged := contentComparable && previous.CanonicalPageSHA256 != pageDigestHex
		identityChanged := previous.IdentityClassification != metadata.IdentityClassification ||
			previous.ObservedInternalPageName != metadata.ObservedInternalPageName
		signals.IdentityChanged = boolPointer(identityChanged)
		if changeDetectionMode == ChangeDetectionModeBundleLinksOnly {
			if modeComparable && bundleLinksComparable && previous.BundleLinksSHA256 != "" {
				linksChanged := previous.BundleLinksSHA256 != bundleLinksDigest
				signals.BundleLinksChanged = boolPointer(linksChanged)
				signals.Changed = boolPointer(linksChanged)
			}
		} else {
			if contentComparable {
				signals.PageContentChanged = boolPointer(contentChanged)
			}
			knownChanged := contentChanged || (modeComparable && identityChanged)
			assetComparisonExpected := previous.AssetSetSHA256 != "" || metadata.BundleCaptureStatus != "" ||
				(metadata.IdentityClassification == IdentityMisc && metadata.MiscAssetCaptureEnabled)
			assetComparisonAvailable := !assetComparisonExpected

			if modeComparable && previous.AssetSetSHA256 != "" {
				currentAssetDigest, comparable := relevantAssetSetDigest(metadata)
				if comparable {
					assetSetChanged := previous.AssetSetSHA256 != currentAssetDigest
					signals.AssetSetChanged = boolPointer(assetSetChanged)
					knownChanged = knownChanged || assetSetChanged
					assetComparisonAvailable = true
				}
			}
			if knownChanged {
				signals.Changed = boolPointer(true)
			} else if assetComparisonAvailable && contentComparable {
				signals.Changed = boolPointer(false)
			}
		}

		current.AssetSetSHA256 = previous.AssetSetSHA256
		current.AssetSetCrawlID = previous.AssetSetCrawlID
		current.BundleValidators = append([]BundleValidatorState(nil), previous.BundleValidators...)
	}
	if assetDigest, comparable := relevantAssetSetDigest(metadata); comparable {
		current.AssetSetSHA256 = assetDigest
		current.AssetSetCrawlID = metadata.CrawlID
	}
	if metadata.BundleCaptureStatus == "complete" {
		current.BundleValidators = make([]BundleValidatorState, 0, len(metadata.Bundles))
		for _, bundle := range metadata.Bundles {
			if (bundle.FetchStatus != "archived" && bundle.FetchStatus != "not_modified") ||
				bundle.SHA256 == "" || bundle.ArchivePath == "" {
				continue
			}
			current.BundleValidators = append(current.BundleValidators, BundleValidatorState{
				URL: bundle.URL, ResponseURL: bundle.ResponseURL, ETag: bundle.ETag, LastModified: bundle.LastModified,
				SHA256: bundle.SHA256, ArchivePath: bundle.ArchivePath,
			})
		}
	}
	return signals, current
}

func filteredBundleLinksDigest(references []BundleReference, truncated bool) (string, bool) {
	if truncated {
		return "", false
	}
	type bundleLink struct {
		URL       string `json:"url"`
		AssetType string `json:"asset_type"`
	}
	links := make([]bundleLink, 0, len(references))
	for _, reference := range references {
		if reference.PolicyStatus != "allowed" || reference.URL == "" {
			continue
		}
		switch reference.AssetType {
		case "javascript", "css":
			links = append(links, bundleLink{URL: reference.URL, AssetType: reference.AssetType})
		}
	}
	sort.Slice(links, func(i, j int) bool {
		if links[i].URL == links[j].URL {
			return links[i].AssetType < links[j].AssetType
		}
		return links[i].URL < links[j].URL
	})
	hasher := sha256.New()
	var length [8]byte
	var previous bundleLink
	for index, link := range links {
		if index > 0 && link == previous {
			continue
		}
		binary.BigEndian.PutUint64(length[:], uint64(len(link.URL)))
		_, _ = hasher.Write(length[:])
		_, _ = hasher.Write([]byte(link.URL))
		binary.BigEndian.PutUint64(length[:], uint64(len(link.AssetType)))
		_, _ = hasher.Write(length[:])
		_, _ = hasher.Write([]byte(link.AssetType))
		previous = link
	}
	return hex.EncodeToString(hasher.Sum(nil)), true
}

func WritePageState(root string, state PageState) error {
	return writePageState(root, state, true)
}

func WriteBatchPageState(root string, state PageState) error {
	return writePageState(root, state, false)
}

func writePageState(root string, state PageState, syncFile bool) error {
	if strings.TrimSpace(root) == "" || state.RegistryKey == "" || state.AccessProfile == "" {
		return fmt.Errorf("archive root, registry key, and access profile are required")
	}
	if state.LastSuccessfulCrawlID == "" || state.CanonicalPageSHA256 == "" {
		return fmt.Errorf("page state requires a successful crawl ID and page digest")
	}
	state.SchemaVersion = pageStateSchemaVersion
	path := pageStatePath(root, state.RegistryKey, state.AccessProfile)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create page state directory: %w", err)
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode page state: %w", err)
	}
	data = append(data, '\n')

	file, err := os.CreateTemp(dir, ".page-state-")
	if err != nil {
		return fmt.Errorf("stage page state: %w", err)
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return fmt.Errorf("write page state: %w", err)
	}
	if syncFile {
		if err := file.Sync(); err != nil {
			_ = file.Close()
			return fmt.Errorf("sync page state: %w", err)
		}
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close page state: %w", err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("publish page state: %w", err)
	}
	return nil
}

func pageStatePath(root, registryKey, accessProfile string) string {
	return filepath.Join(root, "state", "pages", safeSegment(registryKey), safeSegment(accessProfile)+".json")
}

func PageStatePath(root, registryKey, accessProfile string) string {
	return pageStatePath(root, registryKey, accessProfile)
}

func relevantAssetSetDigest(metadata PageMetadata) (string, bool) {
	if metadata.BundleCaptureStatus != "complete" {
		return "", false
	}
	assets := make([]assetDigestInput, 0, len(metadata.Bundles)+len(metadata.MiscAssets))
	for _, bundle := range metadata.Bundles {
		if bundle.FetchStatus == "excluded" {
			assets = append(assets, assetDigestInput{URL: bundle.URL, Kind: "excluded-" + bundleAssetKind(bundle.AssetType)})
			continue
		}
		if bundle.FetchStatus != "archived" && bundle.FetchStatus != "not_modified" {
			return "", false
		}
		if bundle.SourceMapStatus == "partial" || bundle.SourceMapStatus == "failed" {
			return "", false
		}
		digest := bundle.SHA256
		if digest == "" {
			bundleDigest := sha256.Sum256(bundle.Content)
			digest = hex.EncodeToString(bundleDigest[:])
		}
		assets = append(assets, assetDigestInput{URL: bundle.URL, Kind: bundleAssetKind(bundle.AssetType), SHA256: digest})
		for _, sourceMap := range bundle.SourceMaps {
			if sourceMap.FetchStatus == "skipped" && sourceMap.SkipReason == "configured_host" {
				continue
			}
			if sourceMap.FetchStatus != "archived" || sourceMap.ParseStatus != "parsed" {
				return "", false
			}
			mapDigest := sourceMap.SHA256
			if mapDigest == "" {
				mapHash := sha256.Sum256(sourceMap.Content)
				mapDigest = hex.EncodeToString(mapHash[:])
			}
			assets = append(assets, assetDigestInput{URL: sourceMap.URL, Kind: "source-map", SHA256: mapDigest})
		}
	}
	if metadata.IdentityClassification == IdentityMisc && metadata.MiscAssetCaptureEnabled {
		if metadata.MiscAssetCaptureStatus != "complete" {
			return "", false
		}
		for _, asset := range metadata.MiscAssets {
			if asset.Status == "excluded" {
				assets = append(assets, assetDigestInput{URL: asset.URL, Kind: "excluded-" + asset.Kind})
				continue
			}
			if asset.Status != "archived" {
				return "", false
			}
			digest := asset.SHA256
			if digest == "" {
				assetDigest := sha256.Sum256(asset.Content)
				digest = hex.EncodeToString(assetDigest[:])
			}
			assets = append(assets, assetDigestInput{URL: asset.URL, Kind: asset.Kind, SHA256: digest})
		}
	}
	sort.Slice(assets, func(left, right int) bool {
		if assets[left].URL != assets[right].URL {
			return assets[left].URL < assets[right].URL
		}
		if assets[left].Kind != assets[right].Kind {
			return assets[left].Kind < assets[right].Kind
		}
		return assets[left].SHA256 < assets[right].SHA256
	})
	encoded, err := json.Marshal(assets)
	if err != nil {
		return "", false
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), true
}

func bundleAssetKind(assetType string) string {
	if assetType == "css" {
		return "css-bundle"
	}
	return "javascript-bundle"
}

func boolPointer(value bool) *bool {
	return &value
}

func decodeStrictJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return fmt.Errorf("multiple JSON values")
	} else if err != io.EOF {
		return err
	}
	return nil
}
