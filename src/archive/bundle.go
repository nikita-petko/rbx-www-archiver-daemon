package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type BundleMetadata struct {
	BundleName        string              `json:"bundle_name"`
	BundleKey         string              `json:"bundle_key,omitempty"`
	BundleNameMissing bool                `json:"bundle_name_missing"`
	AssetType         string              `json:"asset_type,omitempty"`
	BundleNames       []string            `json:"declared_bundle_names,omitempty"`
	BundleSources     []string            `json:"bundle_sources,omitempty"`
	URL               string              `json:"url"`
	ResponseURL       string              `json:"response_url,omitempty"`
	ContentType       string              `json:"content_type,omitempty"`
	ResponseStatus    int                 `json:"response_status,omitempty"`
	ETag              string              `json:"etag,omitempty"`
	LastModified      string              `json:"last_modified,omitempty"`
	SHA256            string              `json:"sha256,omitempty"`
	ContentVersion    string              `json:"content_version,omitempty"`
	FetchStatus       string              `json:"fetch_status"`
	FetchError        string              `json:"fetch_error,omitempty"`
	SourceMapStatus   string              `json:"source_map_status"`
	SourceMaps        []SourceMapMetadata `json:"source_maps,omitempty"`
	ReferringPages    []string            `json:"referring_pages"`
	ReferringBundles  []string            `json:"referring_bundles,omitempty"`
	ArchivePath       string              `json:"archive_path,omitempty"`
	Content           []byte              `json:"-"`
}

type SourceMapMetadata struct {
	URL            string `json:"url"`
	RetrievalURL   string `json:"retrieval_url,omitempty"`
	ResponseURL    string `json:"response_url,omitempty"`
	ContentType    string `json:"content_type,omitempty"`
	ResponseStatus int    `json:"response_status,omitempty"`
	ETag           string `json:"etag,omitempty"`
	LastModified   string `json:"last_modified,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	FetchStatus    string `json:"fetch_status"`
	ParseStatus    string `json:"parse_status"`
	SourceCount    int    `json:"source_count,omitempty"`
	Error          string `json:"error,omitempty"`
	SkipReason     string `json:"skip_reason,omitempty"`
	ArchivePath    string `json:"archive_path,omitempty"`
	Content        []byte `json:"-"`
}

func WriteBundles(root, registryKey, accessProfile, crawlID string, bundles []BundleMetadata) ([]BundleMetadata, error) {
	return writeBundles(root, registryKey, accessProfile, crawlID, bundles, nil)
}

func writeBundles(root, registryKey, accessProfile, crawlID string, bundles []BundleMetadata, reusePath func(BundleMetadata, *SourceMapMetadata) string) ([]BundleMetadata, error) {
	results := make([]BundleMetadata, len(bundles))
	copy(results, bundles)
	if len(results) == 0 {
		return results, nil
	}
	if strings.TrimSpace(root) == "" || registryKey == "" || accessProfile == "" || crawlID == "" {
		return results, fmt.Errorf("archive root, registry key, access profile, and crawl ID are required")
	}
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return results, fmt.Errorf("resolve archive root: %w", err)
	}

	var writeErrors []error
	for index := range results {
		bundle := &results[index]
		if bundle.FetchStatus != "archived" && bundle.FetchStatus != "not_modified" {
			continue
		}
		if bundle.URL == "" {
			bundle.FetchStatus = "archive_failed"
			bundle.FetchError = "bundle URL is missing"
			writeErrors = append(writeErrors, fmt.Errorf("bundle %d has no URL", index))
			continue
		}
		if bundle.AssetType == "" {
			bundle.AssetType = "javascript"
		} else if bundle.AssetType != "javascript" && bundle.AssetType != "css" {
			bundle.FetchStatus = "archive_failed"
			bundle.FetchError = fmt.Sprintf("unsupported bundle asset type %q", bundle.AssetType)
			writeErrors = append(writeErrors, fmt.Errorf("bundle %d has unsupported asset type %q", index, bundle.AssetType))
			continue
		}

		digest := sha256.Sum256(bundle.Content)
		bundle.SHA256 = hex.EncodeToString(digest[:])
		bundle.ContentVersion = bundle.SHA256
		if bundle.BundleName == "" {
			urlDigest := sha256.Sum256([]byte(bundle.URL))
			bundle.BundleName = "unnamed-" + hex.EncodeToString(urlDigest[:8])
			bundle.BundleNameMissing = true
		}

		observationID := sha256.Sum256([]byte(bundle.URL))
		observationPath := filepath.Join(
			rootPath,
			"bundles",
			safeSegment(bundle.BundleName),
			safeSegment(accessProfile),
			safeSegment(bundle.ContentVersion),
			"observations",
			safeSegment(registryKey),
			safeSegment(crawlID),
			hex.EncodeToString(observationID[:8]),
		)
		parent := filepath.Dir(observationPath)
		if err := os.MkdirAll(parent, 0755); err != nil {
			markBundleArchiveFailure(bundle, err)
			writeErrors = append(writeErrors, fmt.Errorf("create bundle observation directory: %w", err))
			continue
		}
		if _, err := os.Lstat(observationPath); err == nil {
			markBundleArchiveFailure(bundle, fmt.Errorf("observation already exists"))
			writeErrors = append(writeErrors, fmt.Errorf("bundle observation already exists at %q", observationPath))
			continue
		} else if !os.IsNotExist(err) {
			markBundleArchiveFailure(bundle, err)
			writeErrors = append(writeErrors, fmt.Errorf("check bundle observation path: %w", err))
			continue
		}

		bundle.ArchivePath = filepath.ToSlash(filepath.Join(
			"bundles",
			safeSegment(bundle.BundleName),
			safeSegment(accessProfile),
			safeSegment(bundle.ContentVersion),
			"observations",
			safeSegment(registryKey),
			safeSegment(crawlID),
			hex.EncodeToString(observationID[:8]),
			bundleAssetFilename(bundle.AssetType),
		))
		staging, err := os.MkdirTemp(parent, ".bundle-pending-")
		if err != nil {
			markBundleArchiveFailure(bundle, err)
			writeErrors = append(writeErrors, fmt.Errorf("stage bundle observation: %w", err))
			continue
		}
		metadataPath := filepath.Join(staging, "metadata.json")
		bundlePath := filepath.Join(staging, bundleAssetFilename(bundle.AssetType))
		existingBundle := ""
		if reusePath != nil {
			existingBundle = reusePath(*bundle, nil)
		}
		if err := writeStagedFileReusing(bundlePath, bundle.Content, existingBundle, bundle.SHA256); err != nil {
			_ = os.RemoveAll(staging)
			markBundleArchiveFailure(bundle, err)
			writeErrors = append(writeErrors, fmt.Errorf("write bundle content: %w", err))
			continue
		}
		for mapIndex := range bundle.SourceMaps {
			sourceMap := &bundle.SourceMaps[mapIndex]
			if sourceMap.FetchStatus != "archived" {
				continue
			}
			mapDigest := sha256.Sum256(sourceMap.Content)
			sourceMap.SHA256 = hex.EncodeToString(mapDigest[:])
			mapURLDigest := sha256.Sum256([]byte(sourceMap.URL))
			mapFile := hex.EncodeToString(mapURLDigest[:8]) + "-" + sourceMap.SHA256 + ".map"
			sourceMap.ArchivePath = filepath.ToSlash(filepath.Join(
				"bundles",
				safeSegment(bundle.BundleName),
				safeSegment(accessProfile),
				safeSegment(bundle.ContentVersion),
				"observations",
				safeSegment(registryKey),
				safeSegment(crawlID),
				hex.EncodeToString(observationID[:8]),
				"source-maps",
				mapFile,
			))
			existingMap := ""
			if reusePath != nil {
				existingMap = reusePath(*bundle, sourceMap)
			}
			if err := writeStagedFileReusing(filepath.Join(staging, "source-maps", mapFile), sourceMap.Content, existingMap, sourceMap.SHA256); err != nil {
				sourceMap.FetchStatus = "archive_failed"
				sourceMap.Error = err.Error()
				sourceMap.ArchivePath = ""
				bundle.SourceMapStatus = "partial"
				writeErrors = append(writeErrors, fmt.Errorf("write raw source map: %w", err))
			}
		}
		metadataJSON, err := json.MarshalIndent(bundle, "", "  ")
		if err != nil {
			_ = os.RemoveAll(staging)
			markBundleArchiveFailure(bundle, err)
			writeErrors = append(writeErrors, fmt.Errorf("encode bundle metadata: %w", err))
			continue
		}
		metadataJSON = append(metadataJSON, '\n')
		if err := writeStagedFile(metadataPath, metadataJSON); err != nil {
			_ = os.RemoveAll(staging)
			markBundleArchiveFailure(bundle, err)
			writeErrors = append(writeErrors, fmt.Errorf("write bundle metadata: %w", err))
			continue
		}
		if err := os.Rename(staging, observationPath); err != nil {
			_ = os.RemoveAll(staging)
			markBundleArchiveFailure(bundle, err)
			writeErrors = append(writeErrors, fmt.Errorf("publish bundle observation: %w", err))
		}
	}
	return results, errors.Join(writeErrors...)
}

func bundleAssetFilename(assetType string) string {
	if assetType == "css" {
		return "bundle.css"
	}
	return "bundle.js"
}

func writeStagedFileReusing(path string, content []byte, existingPath, expectedSHA256 string) error {
	if existingPath != "" {
		matches, err := fileMatchesSHA256(existingPath, int64(len(content)), expectedSHA256)
		if err != nil {
			return fmt.Errorf("check reusable archive file: %w", err)
		}
		if matches {
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			if err := os.Link(existingPath, path); err == nil {
				return nil
			}
		}
	}
	return writeStagedFile(path, content)
}

func fileMatchesSHA256(path string, size int64, expectedSHA256 string) (bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() != size || info.Mode().Perm() != 0644 {
		return false, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	digest := sha256.New()
	_, copyErr := io.Copy(digest, file)
	closeErr := file.Close()
	if copyErr != nil {
		return false, copyErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	return hex.EncodeToString(digest.Sum(nil)) == expectedSHA256, nil
}

func markBundleArchiveFailure(bundle *BundleMetadata, err error) {
	bundle.FetchStatus = "archive_failed"
	bundle.FetchError = err.Error()
	bundle.ArchivePath = ""
}
