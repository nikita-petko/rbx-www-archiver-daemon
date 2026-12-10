package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const pageMetadataSchemaVersion = 5
const pageNormalizationPolicyVersion = "raw-v1"

const (
	IdentityControl  = "control"
	IdentityVariant  = "variant"
	IdentityObserved = "observed"
	IdentityMisc     = "misc"
)

type PageMetadata struct {
	SchemaVersion              int               `json:"schema_version"`
	CrawlID                    string            `json:"crawl_id"`
	CrawledAt                  time.Time         `json:"crawled_at"`
	RegistryKey                string            `json:"registry_key"`
	AccessProfile              string            `json:"access_profile"`
	RequestedURL               string            `json:"requested_url"`
	FinalURL                   string            `json:"final_url"`
	ExpectedControlPageName    string            `json:"expected_control_page_name,omitempty"`
	ObservedInternalPageName   string            `json:"observed_internal_page_name,omitempty"`
	IdentityClassification     string            `json:"identity_classification"`
	IdentityMatchedExpected    *bool             `json:"identity_matched_expected,omitempty"`
	IdentityDiagnostic         string            `json:"identity_diagnostic,omitempty"`
	ResponseStatus             int               `json:"response_status"`
	ContentType                string            `json:"content_type,omitempty"`
	MiscAssetCaptureEnabled    bool              `json:"misc_asset_capture_enabled"`
	MiscAssetCaptureStatus     string            `json:"misc_asset_capture_status"`
	MiscAssetCaptureTruncated  bool              `json:"misc_asset_capture_truncated,omitempty"`
	MiscAssets                 []MiscAsset       `json:"misc_assets,omitempty"`
	BundleDiscoveryStatus      string            `json:"bundle_discovery_status"`
	BundleDiscoveryTruncated   bool              `json:"bundle_discovery_truncated,omitempty"`
	BundleReferences           []BundleReference `json:"bundle_references,omitempty"`
	BundleCaptureStatus        string            `json:"bundle_capture_status"`
	BundleCaptureTruncated     bool              `json:"bundle_capture_truncated,omitempty"`
	Bundles                    []BundleMetadata  `json:"bundles,omitempty"`
	SourceTreeStatus           string            `json:"source_tree_status"`
	SourceTreePath             string            `json:"source_tree_path,omitempty"`
	SourceTreeError            string            `json:"source_tree_error,omitempty"`
	ChangeSignals              PageChangeSignals `json:"change_signals"`
	RawHTMLSHA256              string            `json:"raw_html_sha256"`
	CanonicalPageSHA256        string            `json:"canonical_page_sha256"`
	NormalizationPolicyVersion string            `json:"normalization_policy_version"`
}

type BundleReference struct {
	URL          string   `json:"url"`
	AssetType    string   `json:"asset_type,omitempty"`
	Names        []string `json:"bundle_names,omitempty"`
	Sources      []string `json:"bundle_sources,omitempty"`
	PolicyStatus string   `json:"policy_status"`
	PolicyError  string   `json:"policy_error,omitempty"`
}

type MiscAsset struct {
	URL         string `json:"url"`
	Kind        string `json:"kind"`
	Status      string `json:"status"`
	ContentType string `json:"content_type,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	ArchivePath string `json:"archive_path,omitempty"`
	Error       string `json:"error,omitempty"`
	Content     []byte `json:"-"`
}

func WritePage(root string, metadata PageMetadata, rawHTML []byte, assets ...MiscAsset) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", fmt.Errorf("archive root is required")
	}
	if metadata.CrawlID == "" || metadata.RegistryKey == "" || metadata.AccessProfile == "" {
		return "", fmt.Errorf("crawl ID, registry key, and access profile are required")
	}
	switch metadata.IdentityClassification {
	case IdentityControl, IdentityVariant, IdentityObserved, IdentityMisc:
	default:
		return "", fmt.Errorf("invalid identity classification %q", metadata.IdentityClassification)
	}
	if len(assets) > 0 && metadata.IdentityClassification != IdentityMisc {
		return "", fmt.Errorf("misc assets can only be archived for misc page snapshots")
	}

	identityDirectory := IdentityMisc
	if metadata.IdentityClassification != IdentityMisc {
		if metadata.ObservedInternalPageName == "" {
			return "", fmt.Errorf("observed page name is required for identity classification %q", metadata.IdentityClassification)
		}
		identityDirectory = safeSegment(metadata.ObservedInternalPageName)
	}

	digest := sha256.Sum256(rawHTML)
	metadata.SchemaVersion = pageMetadataSchemaVersion
	metadata.RawHTMLSHA256 = hex.EncodeToString(digest[:])
	metadata.CanonicalPageSHA256 = canonicalPageDigest(rawHTML)
	metadata.NormalizationPolicyVersion = pageNormalizationPolicyVersion
	metadata.MiscAssets = make([]MiscAsset, len(assets))
	copy(metadata.MiscAssets, assets)

	rootPath, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve archive root: %w", err)
	}
	assetsPath := filepath.Join(
		rootPath,
		"assets",
		safeSegment(metadata.RegistryKey),
		safeSegment(metadata.AccessProfile),
		"misc",
		safeSegment(metadata.CrawlID),
	)
	parent := filepath.Join(
		rootPath,
		"pages",
		safeSegment(metadata.RegistryKey),
		safeSegment(metadata.AccessProfile),
		identityDirectory,
	)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return "", fmt.Errorf("create page archive directory: %w", err)
	}
	hasArchivedAssets := false
	for _, asset := range metadata.MiscAssets {
		if asset.Status == "archived" {
			hasArchivedAssets = true
			break
		}
	}
	if hasArchivedAssets {
		if _, err := os.Lstat(assetsPath); err == nil {
			return "", fmt.Errorf("misc asset snapshot already exists at %q", assetsPath)
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("check misc asset snapshot path: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(assetsPath), 0755); err != nil {
			return "", fmt.Errorf("create misc asset archive directory: %w", err)
		}
	}

	target := filepath.Join(parent, safeSegment(metadata.CrawlID))
	if _, err := os.Lstat(target); err == nil {
		return "", fmt.Errorf("page snapshot already exists at %q", target)
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("check page snapshot path: %w", err)
	}

	staging, err := os.MkdirTemp(parent, ".pending-")
	if err != nil {
		return "", fmt.Errorf("create page snapshot staging directory: %w", err)
	}
	defer os.RemoveAll(staging)
	assetsStaging := ""
	if hasArchivedAssets {
		assetsStaging, err = os.MkdirTemp(filepath.Dir(assetsPath), ".pending-")
		if err != nil {
			return "", fmt.Errorf("create misc asset staging directory: %w", err)
		}
		defer os.RemoveAll(assetsStaging)
	}

	if err := writeStagedFile(filepath.Join(staging, "page.html"), rawHTML); err != nil {
		return "", fmt.Errorf("write raw page HTML: %w", err)
	}
	for i := range metadata.MiscAssets {
		asset := &metadata.MiscAssets[i]
		if asset.Status != "archived" {
			continue
		}
		assetDigest := sha256.Sum256(asset.Content)
		asset.SHA256 = hex.EncodeToString(assetDigest[:])
		assetFile := assetFileName(asset.URL)
		asset.ArchivePath = filepath.ToSlash(filepath.Join(
			"assets",
			safeSegment(metadata.RegistryKey),
			safeSegment(metadata.AccessProfile),
			"misc",
			safeSegment(metadata.CrawlID),
			assetFile,
		))
		assetPath := filepath.Join(assetsStaging, assetFile)
		if err := writeStagedFile(assetPath, asset.Content); err != nil {
			return "", fmt.Errorf("write misc asset: %w", err)
		}
	}
	metadataJSON, err := json.MarshalIndent(metadata, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode page metadata: %w", err)
	}
	metadataJSON = append(metadataJSON, '\n')
	if err := writeStagedFile(filepath.Join(staging, "metadata.json"), metadataJSON); err != nil {
		return "", fmt.Errorf("write page metadata: %w", err)
	}
	assetsPublished := false
	if hasArchivedAssets {
		if err := os.Rename(assetsStaging, assetsPath); err != nil {
			return "", fmt.Errorf("publish misc asset snapshot: %w", err)
		}
		assetsPublished = true
	}
	if err := os.Rename(staging, target); err != nil {
		if assetsPublished {
			_ = os.RemoveAll(assetsPath)
		}
		return "", fmt.Errorf("publish immutable page snapshot: %w", err)
	}

	return target, nil
}

func canonicalPageDigest(rawHTML []byte) string {
	// No volatile field is confirmed safe to ignore, so raw-v1 preserves every byte.
	canonicalHTML := append([]byte(nil), rawHTML...)
	digest := sha256.Sum256(canonicalHTML)
	return hex.EncodeToString(digest[:])
}

func safeSegment(value string) string {
	var builder strings.Builder
	for _, character := range value {
		if (character >= 'a' && character <= 'z') ||
			(character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') ||
			character == '-' || character == '_' || character == '.' {
			builder.WriteRune(character)
		} else {
			builder.WriteByte('_')
		}
	}

	result := strings.Trim(builder.String(), ".")
	if result == "" {
		result = "unnamed"
	}
	if result != value || len(result) > 80 {
		digest := sha256.Sum256([]byte(value))
		if len(result) > 60 {
			result = result[:60]
		}
		result = strings.Trim(result, ".") + "-" + hex.EncodeToString(digest[:6])
	}
	return result
}

func assetFileName(rawURL string) string {
	digest := sha256.Sum256([]byte(rawURL))
	extension := ".bin"
	if parsed, err := url.Parse(rawURL); err == nil {
		candidate := strings.ToLower(filepath.Ext(parsed.Path))
		if len(candidate) > 1 && len(candidate) <= 10 {
			valid := true
			for _, character := range candidate[1:] {
				if (character < 'a' || character > 'z') && (character < '0' || character > '9') {
					valid = false
					break
				}
			}
			if valid {
				extension = candidate
			}
		}
	}
	return hex.EncodeToString(digest[:]) + extension
}

func writeStagedFile(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return writeStagedFileInExistingDir(path, content)
}

func writeStagedFileInExistingDir(path string, content []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
