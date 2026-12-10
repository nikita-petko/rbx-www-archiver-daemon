package archive

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// SourceTreeChanged compares against the most recently committed combined tree,
// which may belong to a different page than the one currently being crawled.
func (run *PreparedLayoutRun) SourceTreeChanged(ctx context.Context) (bool, error) {
	if run.sourceStaging == "" {
		return true, nil
	}
	_, hasHead, err := gitHead(ctx, run.root)
	if err != nil {
		return false, fmt.Errorf("read archive Git HEAD: %w", err)
	}
	if !hasHead {
		return true, nil
	}
	output, err := runGit(ctx, run.root, "log", "-1", "--format=", "--name-only", "--diff-filter=AM", "--", "state/pages")
	if err != nil {
		return false, fmt.Errorf("find latest committed source tree: %w", err)
	}
	var statePaths []string
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "state/pages/") || !strings.HasSuffix(line, ".json") {
			return false, fmt.Errorf("invalid committed source state path")
		}
		statePaths = append(statePaths, line)
	}
	if len(statePaths) == 0 {
		return true, nil
	}
	var newFiles map[string][sha256.Size]byte
	for _, statePath := range statePaths {
		data, err := runGit(ctx, run.root, "show", "HEAD:"+statePath)
		if err != nil {
			return false, fmt.Errorf("read latest committed source state: %w", err)
		}
		var state PageState
		if err := decodeStrictJSON(data, &state); err != nil {
			return false, fmt.Errorf("decode latest committed source state: %w", err)
		}
		if state.RegistryKey == "" || state.AccessProfile == "" || state.LastSuccessfulCrawlID == "" ||
			filepath.ToSlash(pageStatePath(run.root, state.RegistryKey, state.AccessProfile)) != filepath.ToSlash(filepath.Join(run.root, filepath.FromSlash(statePath))) {
			return false, fmt.Errorf("latest committed source state is invalid")
		}
		if err := state.LayoutMode.Validate(); err != nil {
			continue
		}
		previous := filepath.Join(run.root, layoutSourcesPath(state.LayoutMode, state.LastSuccessfulCrawlID))
		if err := CheckArchivePathsClean(ctx, run.root, []string{previous}); err != nil {
			return false, fmt.Errorf("check previous source tree: %w", err)
		}
		previousMode := state.SourceLayout
		if previousMode == "" {
			previousMode, err = inferSourceLayout(previous)
			if err != nil {
				return false, err
			}
		}
		if err := previousMode.Validate(); err != nil {
			return false, err
		}
		if previousMode != run.sourceMode {
			continue
		}
		if filepath.Clean(previous) == filepath.Clean(run.sourceStaging) {
			return false, nil
		}
		if newFiles == nil {
			newFiles, err = sourceFileDigests(ctx, run.sourceStaging, run.sourceMode)
			if err != nil {
				return false, fmt.Errorf("compare staged source tree: %w", err)
			}
		}
		oldFiles, err := sourceFileDigests(ctx, previous, previousMode)
		if err != nil {
			return false, fmt.Errorf("compare previous source tree: %w", err)
		}
		if len(oldFiles) != len(newFiles) {
			continue
		}
		same := true
		for name, digest := range oldFiles {
			if newDigest, ok := newFiles[name]; !ok || newDigest != digest {
				same = false
				break
			}
		}
		if same {
			return false, nil
		}
	}
	return true, nil
}

func inferSourceLayout(root string) (SourceLayoutMode, error) {
	info, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return SourceLayoutSourcesOnly, nil
	}
	if err != nil {
		return "", fmt.Errorf("check previous source tree: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("previous source tree is not a directory")
	}
	indexPath := filepath.Join(root, "metadata.json")
	info, err = os.Lstat(indexPath)
	if os.IsNotExist(err) {
		return SourceLayoutSourcesOnly, nil
	}
	if err != nil {
		return "", fmt.Errorf("check previous source layout: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("previous source metadata is not a regular file")
	}
	data, err := os.ReadFile(indexPath)
	if os.IsNotExist(err) {
		return "", fmt.Errorf("previous source metadata disappeared: %w", err)
	}
	if err != nil {
		return "", fmt.Errorf("read previous source layout: %w", err)
	}
	var entries []RecoveredSourceMetadata
	if err := json.Unmarshal(data, &entries); err != nil || entries == nil {
		return SourceLayoutSourcesOnly, nil
	}
	for _, entry := range entries {
		if entry.SourcePath == "" || entry.SHA256 == "" || entry.ArchivePath == "" {
			return SourceLayoutSourcesOnly, nil
		}
	}
	return SourceLayoutDefault, nil
}

func sourceFileDigests(ctx context.Context, root string, mode SourceLayoutMode) (map[string][sha256.Size]byte, error) {
	files := make(map[string][sha256.Size]byte)
	info, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return files, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("source tree is not a directory")
	}
	err = filepath.WalkDir(root, func(name string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("source tree contains a non-regular file")
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		if mode == SourceLayoutDefault && relative == "metadata.json" {
			return nil
		}
		file, err := os.Open(name)
		if err != nil {
			return err
		}
		hash := sha256.New()
		_, readErr := io.Copy(hash, file)
		closeErr := file.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		var digest [sha256.Size]byte
		copy(digest[:], hash.Sum(nil))
		files[filepath.ToSlash(relative)] = digest
		return nil
	})
	return files, err
}
