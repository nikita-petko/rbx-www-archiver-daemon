package archive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
)

const parallelGitStageThreshold = 128

func parallelBatchIndexInfo(ctx context.Context, root string, paths []string, hasHead bool) (indexInfo []byte, parallel bool, err error) {
	potentialParallel := len(paths) >= parallelGitStageThreshold
	for _, path := range paths {
		if filepath.ToSlash(filepath.Clean(path)) == "sources/current" {
			potentialParallel = true
			break
		}
	}
	if !potentialParallel {
		return nil, false, nil
	}
	files, err := batchFilesToStage(ctx, root, paths)
	if err != nil {
		return nil, false, err
	}
	if len(files) < parallelGitStageThreshold {
		return nil, false, nil
	}
	objectFormat, err := runGit(ctx, root, "rev-parse", "--show-object-format")
	if err != nil {
		return nil, false, fmt.Errorf("read Git object format: %w", err)
	}
	objectIDLength := 40
	switch strings.TrimSpace(string(objectFormat)) {
	case "sha1":
	case "sha256":
		objectIDLength = 64
	default:
		return nil, false, fmt.Errorf("unsupported Git object format %q", strings.TrimSpace(string(objectFormat)))
	}

	workerCount := min(4, runtime.GOMAXPROCS(0), len(files))
	groups := make([][]string, workerCount)
	for index, path := range files {
		groups[index%workerCount] = append(groups[index%workerCount], path)
	}
	temporaryDirectory, err := os.MkdirTemp("", "archive-batch-index-")
	if err != nil {
		return nil, false, fmt.Errorf("create temporary Git indexes: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(temporaryDirectory); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove temporary Git indexes: %w", cleanupErr))
		}
	}()

	type result struct {
		indexInfo []byte
		err       error
	}
	results := make([]result, workerCount)
	stageContext, cancel := context.WithCancel(ctx)
	defer cancel()
	var workers sync.WaitGroup
	workers.Add(workerCount)
	for index := range workerCount {
		go func(index int) {
			defer workers.Done()
			indexPath := filepath.Join(temporaryDirectory, fmt.Sprintf("index-%d", index))
			pathspecPath := filepath.Join(temporaryDirectory, fmt.Sprintf("paths-%d", index))
			var pathspecs bytes.Buffer
			for _, path := range groups[index] {
				pathspecs.WriteString(path)
				pathspecs.WriteByte(0)
			}
			if writeErr := os.WriteFile(pathspecPath, pathspecs.Bytes(), 0600); writeErr != nil {
				results[index].err = fmt.Errorf("write Git staging path list: %w", writeErr)
				cancel()
				return
			}
			environment := []string{"GIT_INDEX_FILE=" + indexPath}
			readTreeArgs := []string{"read-tree", "--empty"}
			if hasHead {
				readTreeArgs = []string{"read-tree", "HEAD"}
			}
			if _, readErr := runGitWithEnv(stageContext, root, environment, readTreeArgs...); readErr != nil {
				results[index].err = fmt.Errorf("initialize temporary Git index: %w", readErr)
				cancel()
				return
			}
			addArgs := []string{
				"--literal-pathspecs", "add", "--all",
				"--pathspec-from-file=" + pathspecPath, "--pathspec-file-nul",
			}
			if _, addErr := runGitWithEnv(stageContext, root, environment, addArgs...); addErr != nil {
				results[index].err = fmt.Errorf("stage temporary Git index: %w", addErr)
				cancel()
				return
			}
			diffArgs := []string{
				"--literal-pathspecs", "diff", "--cached", "--raw", "--no-renames",
				"--full-index", fmt.Sprintf("--abbrev=%d", objectIDLength), "-z",
			}
			rawDiff, diffErr := runGitWithEnv(stageContext, root, environment, diffArgs...)
			if diffErr != nil {
				results[index].err = fmt.Errorf("read temporary Git index changes: %w", diffErr)
				cancel()
				return
			}
			results[index].indexInfo, results[index].err = parseGitRawDiffIndexInfo(rawDiff, objectIDLength)
			if results[index].err != nil {
				cancel()
			}
		}(index)
	}
	workers.Wait()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	for _, workerResult := range results {
		if workerResult.err != nil && !errors.Is(workerResult.err, context.Canceled) {
			return nil, false, workerResult.err
		}
	}
	for _, workerResult := range results {
		if workerResult.err != nil {
			return nil, false, workerResult.err
		}
	}
	var combined bytes.Buffer
	for _, workerResult := range results {
		combined.Write(workerResult.indexInfo)
	}
	return combined.Bytes(), true, nil
}

func batchFilesToStage(ctx context.Context, root string, paths []string) ([]string, error) {
	files := make(map[string]struct{})
	roots := append([]string(nil), paths...)
	const batchSize = 128
	for len(paths) > 0 {
		count := min(batchSize, len(paths))
		args := append([]string{"--literal-pathspecs", "ls-files", "-z", "--"}, paths[:count]...)
		tracked, err := runGit(ctx, root, args...)
		if err != nil {
			return nil, fmt.Errorf("list tracked batch archive files: %w", err)
		}
		for _, path := range bytes.Split(tracked, []byte{0}) {
			if len(path) == 0 {
				continue
			}
			if err := validateBatchGitPath(string(path)); err != nil {
				return nil, err
			}
			files[string(path)] = struct{}{}
		}
		paths = paths[count:]
	}

	for _, relative := range roots {
		if err := addWorkingTreeFiles(root, relative, files); err != nil {
			return nil, err
		}
	}
	result := make([]string, 0, len(files))
	for path := range files {
		result = append(result, path)
	}
	sort.Strings(result)
	return result, nil
}

func addWorkingTreeFiles(root, relative string, files map[string]struct{}) error {
	path := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect batch archive path %q: %w", relative, err)
	}
	if !info.IsDir() {
		files[relative] = struct{}{}
		return nil
	}
	err = filepath.WalkDir(path, func(name string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() && entry.Type()&os.ModeSymlink == 0 {
			return fmt.Errorf("batch archive path %q is not a regular file", name)
		}
		path, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(path)] = struct{}{}
		return nil
	})
	if err != nil {
		return fmt.Errorf("walk batch archive path %q: %w", relative, err)
	}
	return nil
}

func validateBatchGitPath(path string) error {
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(path)))
	if filepath.IsAbs(path) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("Git returned an invalid batch archive path")
	}
	return nil
}

func parseGitRawDiffIndexInfo(rawDiff []byte, objectIDLength int) ([]byte, error) {
	var indexInfo bytes.Buffer
	for len(rawDiff) > 0 {
		headerEnd := bytes.IndexByte(rawDiff, 0)
		if headerEnd < 0 {
			return nil, fmt.Errorf("Git returned a truncated raw diff header")
		}
		header := bytes.Fields(rawDiff[:headerEnd])
		rawDiff = rawDiff[headerEnd+1:]
		pathEnd := bytes.IndexByte(rawDiff, 0)
		if pathEnd < 0 || len(header) != 5 || len(header[0]) < 2 {
			return nil, fmt.Errorf("Git returned a malformed raw diff record")
		}
		path := rawDiff[:pathEnd]
		rawDiff = rawDiff[pathEnd+1:]
		mode := header[1]
		objectID := header[3]
		if string(mode) == "000000" {
			mode = []byte("0")
			objectID = bytes.Repeat([]byte{'0'}, objectIDLength)
		} else if len(objectID) != objectIDLength {
			return nil, fmt.Errorf("Git returned an invalid object ID in raw diff")
		}
		indexInfo.Write(mode)
		indexInfo.WriteByte(' ')
		indexInfo.Write(objectID)
		indexInfo.WriteString(" 0\t")
		indexInfo.Write(path)
		indexInfo.WriteByte(0)
	}
	return indexInfo.Bytes(), nil
}
