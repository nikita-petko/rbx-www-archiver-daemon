package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
)

type LayoutMode string

const (
	LayoutHistorical LayoutMode = "historical"
	LayoutGit        LayoutMode = "git"
)

func (mode LayoutMode) Validate() error {
	if mode != LayoutHistorical && mode != LayoutGit {
		return fmt.Errorf("invalid archive layout %q: expected historical or git", mode)
	}
	return nil
}

func layoutPagePath(mode LayoutMode, metadata PageMetadata, omitRegistryKey bool) string {
	var path string
	if metadata.IdentityClassification == IdentityMisc {
		path = filepath.Join("misc-pages", snakeCaseKey(metadata.RegistryKey), safeSegment(metadata.AccessProfile))
	} else {
		path = filepath.Join("pages", safeSegment(metadata.ObservedInternalPageName), safeSegment(metadata.AccessProfile))
	}
	if !omitRegistryKey {
		path = filepath.Join(path, safeSegment(metadata.RegistryKey))
	}
	if mode == LayoutHistorical {
		path = filepath.Join(path, safeSegment(metadata.CrawlID))
	}
	return path
}

func layoutMiscAssetsPath(mode LayoutMode, metadata PageMetadata, omitRegistryKey bool) string {
	path := filepath.Join("misc-assets", snakeCaseKey(metadata.RegistryKey), safeSegment(metadata.AccessProfile))
	if !omitRegistryKey {
		path = filepath.Join(path, safeSegment(metadata.RegistryKey))
	}
	if mode == LayoutHistorical {
		path = filepath.Join(path, safeSegment(metadata.CrawlID))
	}
	return path
}

func layoutBundlePath(mode LayoutMode, metadata PageMetadata, bundle BundleMetadata, omitRegistryKey bool) string {
	bundleKey := bundle.BundleKey
	if bundleKey == "" {
		bundleKey = bundle.BundleName
	}
	path := filepath.Join("bundles", safeSegment(bundleKey))
	if mode == LayoutGit {
		assetType := bundle.AssetType
		if assetType == "" {
			assetType = "javascript"
		}
		path = filepath.Join(path, safeSegment(assetType))
	}
	path = filepath.Join(path, safeSegment(metadata.AccessProfile))
	if !omitRegistryKey {
		path = filepath.Join(path, safeSegment(metadata.RegistryKey))
	}
	if mode == LayoutHistorical {
		digest := sha256.Sum256([]byte(bundle.URL))
		path = filepath.Join(path, hex.EncodeToString(digest[:8]), safeSegment(metadata.CrawlID))
	}
	return path
}

func layoutSourcesPath(mode LayoutMode, crawlID string) string {
	if mode == LayoutHistorical {
		return filepath.Join("sources", safeSegment(crawlID))
	}
	return filepath.Join("sources", "current")
}

func snakeCaseKey(key string) string {
	return safeSegment(strings.NewReplacer("-", "_", ".", "_").Replace(key))
}
