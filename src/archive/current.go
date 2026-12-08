package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// CurrentPageUpdate keeps the previous current view available until the run commits.
type CurrentPageUpdate struct {
	Path   string
	backup string
}

func PublishCurrentPage(root string, metadata PageMetadata, snapshotPath string) (*CurrentPageUpdate, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve archive root: %w", err)
	}
	parent := filepath.Join(root, "current", safeSegment(metadata.RegistryKey))
	target := filepath.Join(parent, safeSegment(metadata.AccessProfile))
	if err := os.MkdirAll(parent, 0755); err != nil {
		return nil, fmt.Errorf("create current archive directory: %w", err)
	}
	staging, err := os.MkdirTemp(parent, ".current-pending-")
	if err != nil {
		return nil, fmt.Errorf("stage current archive: %w", err)
	}
	defer os.RemoveAll(staging)

	for _, file := range []string{"page.html", "metadata.json"} {
		if err := copyCurrentFile(filepath.Join(snapshotPath, file), filepath.Join(staging, file)); err != nil {
			return nil, fmt.Errorf("copy current %s: %w", file, err)
		}
	}
	if metadata.SourceTreePath != "" {
		sourceRoot := filepath.Join(root, filepath.FromSlash(metadata.SourceTreePath))
		if err := copyCurrentTree(sourceRoot, filepath.Join(staging, "sources")); err != nil {
			return nil, fmt.Errorf("copy current sources: %w", err)
		}
	}

	nameCounts := make(map[string]int)
	for _, bundle := range metadata.Bundles {
		if bundle.ArchivePath != "" {
			nameCounts[safeSegment(bundle.BundleName)]++
		}
	}
	for _, bundle := range metadata.Bundles {
		if bundle.ArchivePath == "" {
			continue
		}
		name := safeSegment(bundle.BundleName)
		if nameCounts[name] > 1 {
			digest := sha256.Sum256([]byte(bundle.URL))
			name += "-" + hex.EncodeToString(digest[:8])
		}
		directory := filepath.Join(staging, "bundles", name)
		if err := writeSyncedFile(filepath.Join(directory, "bundle.js"), bundle.Content); err != nil {
			return nil, fmt.Errorf("write current bundle: %w", err)
		}
		for _, sourceMap := range bundle.SourceMaps {
			if sourceMap.FetchStatus != "archived" {
				continue
			}
			digest := sha256.Sum256([]byte(sourceMap.URL))
			if err := writeSyncedFile(filepath.Join(directory, "source-maps", hex.EncodeToString(digest[:8])+".map"), sourceMap.Content); err != nil {
				return nil, fmt.Errorf("write current source map: %w", err)
			}
		}
	}
	for _, asset := range metadata.MiscAssets {
		if asset.Status == "archived" {
			if err := writeSyncedFile(filepath.Join(staging, "assets", assetFileName(asset.URL)), asset.Content); err != nil {
				return nil, fmt.Errorf("write current misc asset: %w", err)
			}
		}
	}

	update := &CurrentPageUpdate{Path: target}
	if info, err := os.Lstat(target); err == nil {
		if !info.IsDir() {
			return nil, fmt.Errorf("current archive path %q is not a directory", target)
		}
		backup, err := os.MkdirTemp(parent, ".current-previous-")
		if err != nil {
			return nil, fmt.Errorf("reserve previous current archive: %w", err)
		}
		if err := os.Remove(backup); err != nil {
			return nil, fmt.Errorf("prepare previous current archive: %w", err)
		}
		if err := os.Rename(target, backup); err != nil {
			return nil, fmt.Errorf("retain previous current archive: %w", err)
		}
		update.backup = backup
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("check current archive: %w", err)
	}
	if err := os.Rename(staging, target); err != nil {
		if update.backup != "" {
			if restoreErr := os.Rename(update.backup, target); restoreErr != nil {
				return nil, fmt.Errorf("publish current archive: %v; restore previous archive: %w", err, restoreErr)
			}
		}
		return nil, fmt.Errorf("publish current archive: %w", err)
	}
	return update, nil
}

func (update *CurrentPageUpdate) Finish(success bool) error {
	if !success {
		if err := os.RemoveAll(update.Path); err != nil {
			return fmt.Errorf("remove failed current archive: %w", err)
		}
		if update.backup != "" {
			if err := os.Rename(update.backup, update.Path); err != nil {
				return fmt.Errorf("restore previous current archive: %w", err)
			}
		}
		return nil
	}
	if update.backup != "" {
		if err := os.RemoveAll(update.backup); err != nil {
			return fmt.Errorf("remove previous current archive backup: %w", err)
		}
	}
	return nil
}

func copyCurrentTree(source, target string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		destination := filepath.Join(target, relative)
		if entry.IsDir() {
			return os.MkdirAll(destination, 0755)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("non-regular source file %q", path)
		}
		return copyCurrentFile(path, destination)
	})
}

func copyCurrentFile(source, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return err
	}
	if err := output.Sync(); err != nil {
		_ = output.Close()
		return err
	}
	return output.Close()
}
