package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type layoutMove struct {
	staged string
	target string
	backup string
}

type PreparedLayoutRun struct {
	root             string
	staging          string
	mode             LayoutMode
	moves            []layoutMove
	checks           []string
	published        int
	Metadata         PageMetadata
	State            PageState
	SourceTreeReused bool
	sourceStaging    string
	sourceMode       SourceLayoutMode
}

func PrepareLayoutRun(root string, mode LayoutMode, metadata PageMetadata, rawHTML []byte, sources []RecoveredSource, previous *PageState, complete bool) (_ *PreparedLayoutRun, err error) {
	return PrepareLayoutRunWithSourceLayout(root, mode, metadata, rawHTML, sources, previous, complete, SourceLayoutDefault)
}

func PrepareLayoutRunWithSourceLayout(root string, mode LayoutMode, metadata PageMetadata, rawHTML []byte, sources []RecoveredSource, previous *PageState, complete bool, sourceMode SourceLayoutMode) (_ *PreparedLayoutRun, err error) {
	return PrepareLayoutRunWithPathOptions(root, mode, metadata, rawHTML, sources, previous, complete, sourceMode, false)
}

func PrepareLayoutRunWithPathOptions(root string, mode LayoutMode, metadata PageMetadata, rawHTML []byte, sources []RecoveredSource, previous *PageState, complete bool, sourceMode SourceLayoutMode, omitRegistryKey bool) (_ *PreparedLayoutRun, err error) {
	return prepareLayoutRunWithPathOptions(root, mode, metadata, rawHTML, sources, previous, complete, sourceMode, omitRegistryKey, false)
}

func PrepareLayoutRunWithoutCombinedSourceTree(root string, mode LayoutMode, metadata PageMetadata, rawHTML []byte, sources []RecoveredSource, previous *PageState, complete bool, sourceMode SourceLayoutMode, omitRegistryKey bool) (_ *PreparedLayoutRun, err error) {
	return prepareLayoutRunWithPathOptions(root, mode, metadata, rawHTML, sources, previous, complete, sourceMode, omitRegistryKey, true)
}

func prepareLayoutRunWithPathOptions(root string, mode LayoutMode, metadata PageMetadata, rawHTML []byte, sources []RecoveredSource, previous *PageState, complete bool, sourceMode SourceLayoutMode, omitRegistryKey, deferCombinedSourceTree bool) (_ *PreparedLayoutRun, err error) {
	if err := mode.Validate(); err != nil {
		return nil, err
	}
	if err := sourceMode.Validate(); err != nil {
		return nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		return nil, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	staging, err := os.MkdirTemp(root, ".layout-pending-")
	if err != nil {
		return nil, fmt.Errorf("stage archive layout: %w", err)
	}
	prepared := &PreparedLayoutRun{root: root, staging: staging, mode: mode}
	if sourceMode == "" {
		sourceMode = SourceLayoutDefault
	}
	prepared.sourceMode = sourceMode
	prepared.checks = append(prepared.checks, pageStatePath(root, metadata.RegistryKey, metadata.AccessProfile))
	prefix := ""
	if !complete && mode == LayoutGit {
		prefix = filepath.Join("failures", "artifacts", safeSegment(metadata.CrawlID))
		prepared.mode = LayoutHistorical
	}
	defer func() {
		if err != nil {
			if cleanupErr := os.RemoveAll(staging); cleanupErr != nil {
				err = errors.Join(err, fmt.Errorf("remove staged archive: %w", cleanupErr))
			}
		}
	}()
	var reuseBundlePath func(BundleMetadata, *SourceMapMetadata) string
	if complete && mode == LayoutGit {
		reuseBundlePath = func(bundle BundleMetadata, sourceMap *SourceMapMetadata) string {
			path := filepath.Join(root, layoutBundlePath(mode, metadata, bundle, omitRegistryKey), bundleAssetFilename(bundle.AssetType))
			if sourceMap != nil {
				digest := sha256.Sum256([]byte(sourceMap.URL))
				path = filepath.Join(root, layoutBundlePath(mode, metadata, bundle, omitRegistryKey), "source-maps", hex.EncodeToString(digest[:8])+".map")
			}
			return path
		}
	}
	bundles, err := writeBundles(staging, metadata.RegistryKey, metadata.AccessProfile, metadata.CrawlID, metadata.Bundles, reuseBundlePath)
	if err != nil {
		return nil, err
	}
	for i := range bundles {
		bundle := &bundles[i]
		if bundle.ArchivePath == "" {
			continue
		}
		stagedDir := filepath.Dir(filepath.Join(staging, filepath.FromSlash(bundle.ArchivePath)))
		targetDir := filepath.Join(prefix, layoutBundlePath(prepared.mode, metadata, *bundle, omitRegistryKey))
		bundle.ArchivePath = filepath.ToSlash(filepath.Join(targetDir, bundleAssetFilename(bundle.AssetType)))
		for j := range bundle.SourceMaps {
			sourceMap := &bundle.SourceMaps[j]
			if sourceMap.ArchivePath == "" {
				continue
			}
			oldPath := filepath.Join(staging, filepath.FromSlash(sourceMap.ArchivePath))
			filename := filepath.Base(oldPath)
			if mode == LayoutGit {
				digest := sha256.Sum256([]byte(sourceMap.URL))
				filename = hex.EncodeToString(digest[:8]) + ".map"
				if err := os.Rename(oldPath, filepath.Join(stagedDir, "source-maps", filename)); err != nil {
					return nil, fmt.Errorf("stage source map: %w", err)
				}
			}
			sourceMap.ArchivePath = filepath.ToSlash(filepath.Join(targetDir, "source-maps", filename))
		}
		if mode == LayoutGit {
			metadataPath := filepath.Join(root, targetDir, "metadata.json")
			existingMetadata, err := readBundleMetadata(metadataPath)
			if err != nil {
				return nil, fmt.Errorf("read existing bundle metadata: %w", err)
			}
			if existingMetadata != nil {
				bundle.ReferringPages = mergeUniqueStrings(existingMetadata.ReferringPages, bundle.ReferringPages)
			}
		}
		if err := overwriteJSON(filepath.Join(stagedDir, "metadata.json"), bundle); err != nil {
			return nil, err
		}
		prepared.add(stagedDir, targetDir)
	}
	metadata.Bundles = bundles

	if complete {
		sourcePath := layoutSourcesPath(mode, metadata.CrawlID)
		if deferCombinedSourceTree {
			metadata.SourceTreePath = filepath.ToSlash(sourcePath)
		} else {
			combined, err := combinedSources(root, metadata, sources)
			if err != nil {
				return nil, err
			}
			var existingSources string
			if mode == LayoutGit && sourceMode == SourceLayoutSourcesOnly {
				info, statErr := os.Lstat(filepath.Join(root, "sources"))
				if statErr != nil && !os.IsNotExist(statErr) {
					return nil, fmt.Errorf("check existing source parent: %w", statErr)
				}
				if statErr == nil && info.IsDir() {
					existingSources = filepath.Join(root, sourcePath)
				}
			}
			stagedSources, reused, err := writeSourcesAtReusing(staging, sourcePath, combined, sourceMode, existingSources)
			if err != nil {
				return nil, err
			}
			if reused {
				prepared.checks = append(prepared.checks, existingSources)
			} else {
				prepared.add(stagedSources, sourcePath)
			}
			prepared.SourceTreeReused = reused
			prepared.sourceStaging = stagedSources
			metadata.SourceTreePath = filepath.ToSlash(sourcePath)
		}

		for i := range sources {
			sources[i].RegistryKey = metadata.RegistryKey
			sources[i].AccessProfile = metadata.AccessProfile
		}
		contributionPath, err := filepath.Rel(root, sourceContributionPath(root, metadata.RegistryKey, metadata.AccessProfile))
		if err != nil {
			return nil, err
		}
		data, err := json.Marshal(sourceContribution{
			CrawlID: metadata.CrawlID, RegistryKey: metadata.RegistryKey,
			AccessProfile: metadata.AccessProfile, Sources: sources,
		})
		if err != nil {
			return nil, err
		}
		stagedContribution := filepath.Join(staging, contributionPath)
		if err := writeStagedFile(stagedContribution, data); err != nil {
			return nil, fmt.Errorf("stage source contribution: %w", err)
		}
		prepared.add(stagedContribution, contributionPath)
	} else if len(sources) > 0 {
		for i := range sources {
			sources[i].RegistryKey = metadata.RegistryKey
			sources[i].AccessProfile = metadata.AccessProfile
		}
		sourcePath := filepath.Join("failures", "artifacts", safeSegment(metadata.CrawlID), "sources")
		stagedSources, err := writeSourcesAt(staging, sourcePath, sources, sourceMode)
		if err != nil {
			return nil, err
		}
		prepared.add(stagedSources, sourcePath)
		metadata.SourceTreePath = filepath.ToSlash(sourcePath)
	}

	signals, state := ComparePage(previous, metadata, rawHTML)
	metadata.ChangeSignals = signals
	stagedPage, err := WritePage(staging, metadata, rawHTML, metadata.MiscAssets...)
	if err != nil {
		return nil, err
	}
	pageData, err := os.ReadFile(filepath.Join(stagedPage, "metadata.json"))
	if err != nil {
		return nil, err
	}
	var persisted PageMetadata
	if err := json.Unmarshal(pageData, &persisted); err != nil {
		return nil, err
	}
	assetPath := filepath.Join(prefix, layoutMiscAssetsPath(mode, metadata, omitRegistryKey))
	var stagedAssetDir string
	for i := range persisted.MiscAssets {
		asset := &persisted.MiscAssets[i]
		if asset.ArchivePath == "" {
			continue
		}
		stagedAssetDir = filepath.Dir(filepath.Join(staging, filepath.FromSlash(asset.ArchivePath)))
		asset.ArchivePath = filepath.ToSlash(filepath.Join(assetPath, filepath.Base(asset.ArchivePath)))
	}
	if stagedAssetDir != "" {
		prepared.add(stagedAssetDir, assetPath)
	}
	if err := overwriteJSON(filepath.Join(stagedPage, "metadata.json"), persisted); err != nil {
		return nil, err
	}
	prepared.add(stagedPage, filepath.Join(prefix, layoutPagePath(mode, metadata, omitRegistryKey)))
	prepared.Metadata = persisted
	state.LayoutMode = mode
	state.OmitRegistryKeyFromPaths = omitRegistryKey
	state.SourceLayout = sourceMode
	prepared.State = state
	if complete && mode == LayoutGit && previous != nil && previous.LayoutMode == LayoutGit {
		if err := prepared.removeObsolete(*previous, metadata); err != nil {
			return nil, err
		}
	}
	return prepared, nil
}

func PrepareBatchSourceTree(root string, updates []BatchSourceContribution) (_ *PreparedLayoutRun, err error) {
	if len(updates) == 0 {
		return nil, nil
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve archive root: %w", err)
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		return nil, fmt.Errorf("create archive root: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve archive root symlinks: %w", err)
	}
	combined, err := combinedSourcesForBatch(root, updates)
	if err != nil {
		return nil, err
	}
	staging, err := os.MkdirTemp(root, ".batch-sources-pending-")
	if err != nil {
		return nil, fmt.Errorf("stage batch source tree: %w", err)
	}
	prepared := &PreparedLayoutRun{
		root: root, staging: staging, mode: LayoutGit, sourceMode: SourceLayoutSourcesOnly,
	}
	defer func() {
		if err != nil {
			if cleanupErr := os.RemoveAll(staging); cleanupErr != nil {
				err = errors.Join(err, fmt.Errorf("remove staged batch source tree: %w", cleanupErr))
			}
		}
	}()
	sourcePath := layoutSourcesPath(LayoutGit, "")
	existing := filepath.Join(root, sourcePath)
	staged, reused, err := writeSourcesAtReusing(staging, sourcePath, combined, SourceLayoutSourcesOnly, existing)
	if err != nil {
		return nil, fmt.Errorf("prepare combined batch source tree: %w", err)
	}
	prepared.SourceTreeReused = reused
	prepared.sourceStaging = staged
	if reused {
		prepared.checks = append(prepared.checks, existing)
	} else {
		prepared.add(staged, sourcePath)
	}
	return prepared, nil
}

func readBundleMetadata(path string) (*BundleMetadata, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var metadata BundleMetadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, err
	}
	return &metadata, nil
}

func mergeUniqueStrings(existing, added []string) []string {
	merged := make([]string, 0, len(existing)+len(added))
	seen := make(map[string]struct{}, len(existing)+len(added))
	for _, values := range [][]string{existing, added} {
		for _, value := range values {
			if _, ok := seen[value]; ok {
				continue
			}
			seen[value] = struct{}{}
			merged = append(merged, value)
		}
	}
	return merged
}

func overwriteJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	if _, err := file.Write(append(data, '\n')); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func (run *PreparedLayoutRun) add(staged, relativeTarget string) {
	run.moves = append(run.moves, layoutMove{staged: staged, target: filepath.Join(run.root, relativeTarget)})
}

func (run *PreparedLayoutRun) removeObsolete(previous PageState, metadata PageMetadata) error {
	newTargets := make(map[string]bool, len(run.moves))
	for _, move := range run.moves {
		newTargets[move.target] = true
	}
	oldMetadata := PageMetadata{
		RegistryKey: previous.RegistryKey, AccessProfile: previous.AccessProfile,
		IdentityClassification: previous.IdentityClassification, ObservedInternalPageName: previous.ObservedInternalPageName,
	}
	var paths []string
	oldPage := layoutPagePath(LayoutGit, oldMetadata, previous.OmitRegistryKeyFromPaths)
	if oldPage != layoutPagePath(LayoutGit, metadata, run.State.OmitRegistryKeyFromPaths) {
		paths = append(paths, oldPage)
	}
	if previous.IdentityClassification == IdentityMisc {
		oldAssets := layoutMiscAssetsPath(LayoutGit, oldMetadata, previous.OmitRegistryKeyFromPaths)
		paths = append(paths, oldAssets)
	}
	for _, validator := range previous.BundleValidators {
		parts := strings.Split(validator.ArchivePath, "/")
		assetType := ""
		if len(parts) > 0 {
			switch parts[len(parts)-1] {
			case "bundle.js":
				assetType = "javascript"
			case "bundle.css":
				assetType = "css"
			}
		}
		if previous.OmitRegistryKeyFromPaths && len(parts) == 4 &&
			parts[0] == "bundles" && parts[2] == safeSegment(previous.AccessProfile) &&
			(parts[3] == "bundle.js" || parts[3] == "bundle.css") {
			paths = append(paths, filepath.Join(parts[:3]...))
		} else if previous.OmitRegistryKeyFromPaths && len(parts) == 5 &&
			parts[0] == "bundles" && parts[2] == assetType &&
			parts[3] == safeSegment(previous.AccessProfile) &&
			(parts[4] == "bundle.js" || parts[4] == "bundle.css") {
			paths = append(paths, filepath.Join(parts[:4]...))
		} else if !previous.OmitRegistryKeyFromPaths && len(parts) == 5 &&
			parts[0] == "bundles" && parts[2] == safeSegment(previous.AccessProfile) &&
			parts[3] == safeSegment(previous.RegistryKey) && (parts[4] == "bundle.js" || parts[4] == "bundle.css") {
			paths = append(paths, filepath.Join(parts[:4]...))
		} else if !previous.OmitRegistryKeyFromPaths && len(parts) == 6 &&
			parts[0] == "bundles" && parts[2] == assetType &&
			parts[3] == safeSegment(previous.AccessProfile) &&
			parts[4] == safeSegment(previous.RegistryKey) &&
			(parts[5] == "bundle.js" || parts[5] == "bundle.css") {
			paths = append(paths, filepath.Join(parts[:5]...))
		} else if !previous.OmitRegistryKeyFromPaths && len(parts) == 6 &&
			parts[0] == "bundles" && parts[2] == safeSegment(previous.AccessProfile) &&
			parts[3] == safeSegment(previous.RegistryKey) && (parts[5] == "bundle.js" || parts[5] == "bundle.css") {
			paths = append(paths, filepath.Join(parts[:5]...))
		}
	}
	for _, path := range paths {
		target := filepath.Join(run.root, path)
		if newTargets[target] {
			continue
		}
		run.checks = append(run.checks, target)
		if _, err := os.Lstat(target); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		newTargets[target] = true
		run.moves = append(run.moves, layoutMove{target: target})
	}
	return nil
}

func (run *PreparedLayoutRun) Paths() []string {
	paths := make([]string, len(run.moves))
	for i, move := range run.moves {
		paths[i] = move.target
	}
	return paths
}

func (run *PreparedLayoutRun) CheckPaths() []string {
	return append(run.Paths(), run.checks...)
}

func (run *PreparedLayoutRun) BatchSources() ([]RecoveredSource, error) {
	if run == nil || run.root == "" || run.Metadata.RegistryKey == "" || run.Metadata.AccessProfile == "" {
		return nil, fmt.Errorf("prepared source contribution is unavailable")
	}
	if run.published != len(run.moves) {
		return nil, fmt.Errorf("prepared source contribution has not been published")
	}
	data, err := os.ReadFile(sourceContributionPath(run.root, run.Metadata.RegistryKey, run.Metadata.AccessProfile))
	if err != nil {
		return nil, fmt.Errorf("read source contribution: %w", err)
	}
	var contribution sourceContribution
	if err := decodeStrictJSON(data, &contribution); err != nil {
		return nil, fmt.Errorf("decode source contribution: %w", err)
	}
	if contribution.RegistryKey != run.Metadata.RegistryKey ||
		contribution.AccessProfile != run.Metadata.AccessProfile ||
		contribution.CrawlID != run.Metadata.CrawlID {
		return nil, fmt.Errorf("source contribution does not match prepared page")
	}
	return contribution.Sources, nil
}

func (run *PreparedLayoutRun) Publish() error {
	for i := range run.moves {
		move := &run.moves[i]
		if err := createLayoutParents(run.root, filepath.Dir(move.target)); err != nil {
			return err
		}
		if info, err := os.Lstat(move.target); err == nil {
			if !info.IsDir() && !info.Mode().IsRegular() {
				return fmt.Errorf("archive target %q is not a regular file or directory", move.target)
			}
			if move.staged != "" {
				stagedInfo, err := os.Lstat(move.staged)
				if err != nil {
					return err
				}
				if info.IsDir() != stagedInfo.IsDir() {
					return fmt.Errorf("archive target %q has an incompatible type", move.target)
				}
			}
			if run.mode == LayoutHistorical && move.target != sourceContributionPath(run.root, run.Metadata.RegistryKey, run.Metadata.AccessProfile) {
				return fmt.Errorf("historical archive already exists at %q", move.target)
			}
			backup, err := os.MkdirTemp(filepath.Dir(move.target), ".layout-previous-")
			if err != nil {
				return err
			}
			if err := os.Remove(backup); err != nil {
				return err
			}
			if err := os.Rename(move.target, backup); err != nil {
				return err
			}
			move.backup = backup
		} else if !os.IsNotExist(err) {
			return err
		}
		if move.staged == "" {
			run.published++
			continue
		}
		if err := os.Rename(move.staged, move.target); err != nil {
			if move.backup != "" {
				if restoreErr := os.Rename(move.backup, move.target); restoreErr != nil {
					return errors.Join(err, fmt.Errorf("restore previous archive: %w", restoreErr))
				}
				move.backup = ""
			}
			return err
		}
		run.published++
	}
	return nil
}

func createLayoutParents(root, parent string) error {
	relative, err := filepath.Rel(root, parent)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return fmt.Errorf("archive target is outside archive root")
	}
	current := root
	for _, segment := range strings.Split(relative, string(filepath.Separator)) {
		if segment == "." {
			continue
		}
		current = filepath.Join(current, segment)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			if err := os.Mkdir(current, 0755); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else if !info.IsDir() {
			return fmt.Errorf("archive parent %q is not a directory", current)
		}
	}
	return nil
}

func (run *PreparedLayoutRun) Finish(success bool) error {
	var errs []error
	for i := run.published - 1; i >= 0; i-- {
		move := &run.moves[i]
		if success {
			if move.backup != "" {
				if err := os.RemoveAll(move.backup); err != nil {
					errs = append(errs, err)
				}
			}
		} else {
			if move.staged != "" {
				if err := os.RemoveAll(move.target); err != nil {
					errs = append(errs, err)
					continue
				}
			}
			if move.backup != "" {
				if err := os.Rename(move.backup, move.target); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	if err := os.RemoveAll(run.staging); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
