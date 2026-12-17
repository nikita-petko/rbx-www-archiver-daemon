package archive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

var gitRootLocks sync.Map

type BatchPageCommit struct {
	Paths         []string
	State         PageState
	PreviousState []byte
	StateExisted  bool
}

func WriteBatchPageStates(root string, commits []BatchPageCommit) error {
	written := 0
	for index, commit := range commits {
		if err := WriteBatchPageState(root, commit.State); err != nil {
			rollbackErrors := make([]error, 0)
			for restoreIndex := written - 1; restoreIndex >= 0; restoreIndex-- {
				previous := commits[restoreIndex]
				statePath := pageStatePath(root, previous.State.RegistryKey, previous.State.AccessProfile)
				if restoreErr := restoreStateFile(statePath, previous.PreviousState, previous.StateExisted); restoreErr != nil {
					rollbackErrors = append(rollbackErrors, fmt.Errorf("restore page state %s/%s: %w",
						previous.State.RegistryKey, previous.State.AccessProfile, restoreErr))
				}
			}
			return errors.Join(append([]error{fmt.Errorf("write batch page state %s/%s: %w",
				commit.State.RegistryKey, commit.State.AccessProfile, err)}, rollbackErrors...)...)
		}
		written = index + 1
	}
	return nil
}

func RestoreBatchPageStates(root string, commits []BatchPageCommit) error {
	var errs []error
	for index := len(commits) - 1; index >= 0; index-- {
		commit := commits[index]
		statePath := pageStatePath(root, commit.State.RegistryKey, commit.State.AccessProfile)
		if err := restoreStateFile(statePath, commit.PreviousState, commit.StateExisted); err != nil {
			errs = append(errs, fmt.Errorf("restore page state %s/%s: %w",
				commit.State.RegistryKey, commit.State.AccessProfile, err))
		}
	}
	return errors.Join(errs...)
}

type previousBatchState struct {
	path    string
	data    []byte
	existed bool
}

func CheckArchivePathsClean(ctx context.Context, root string, paths []string) error {
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolve archive root: %w", err)
	}
	rootPath, err = filepath.EvalSymlinks(rootPath)
	if err != nil {
		return fmt.Errorf("resolve archive root symlinks: %w", err)
	}
	if err := ensureArchiveRepository(ctx, rootPath); err != nil {
		return err
	}
	if err := ensureCleanGitIndex(ctx, rootPath); err != nil {
		return err
	}
	var existing, missing []string
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			path = filepath.Join(rootPath, path)
		}
		relative, err := filepath.Rel(rootPath, path)
		if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return fmt.Errorf("archive path is outside the archive root")
		}
		relative = filepath.ToSlash(relative)
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			missing = append(missing, relative)
			continue
		} else if err != nil {
			return fmt.Errorf("check archive path: %w", err)
		}
		existing = append(existing, relative)
	}
	for len(missing) > 0 {
		count := gitPathBatchSize(missing)
		args := append([]string{"--literal-pathspecs", "ls-files", "--"}, missing[:count]...)
		tracked, err := runGit(ctx, rootPath, args...)
		if err != nil {
			return fmt.Errorf("check tracked archive path: %w", err)
		}
		if len(bytes.TrimSpace(tracked)) != 0 {
			return fmt.Errorf("archive path has uncommitted deletions; refusing to overwrite it")
		}
		missing = missing[count:]
	}
	for len(existing) > 0 {
		count := gitPathBatchSize(existing)
		trackedArgs := append([]string{"--literal-pathspecs", "ls-files", "-z", "--"}, existing[:count]...)
		tracked, err := runGit(ctx, rootPath, trackedArgs...)
		if err != nil {
			return fmt.Errorf("check tracked archive paths: %w", err)
		}
		trackedPaths := bytes.Split(tracked, []byte{0})
		for len(trackedPaths) > 0 {
			for len(trackedPaths) > 0 && len(trackedPaths[len(trackedPaths)-1]) == 0 {
				trackedPaths = trackedPaths[:len(trackedPaths)-1]
			}
			if len(trackedPaths) == 0 {
				break
			}
			trackedCount := gitPathBatchSizeBytes(trackedPaths)
			refreshArgs := append([]string{"update-index", "--refresh", "--"}, bytePathsToStrings(trackedPaths[:trackedCount])...)
			if _, err := runGit(ctx, rootPath, refreshArgs...); err != nil && !strings.Contains(err.Error(), "needs update") {
				return fmt.Errorf("refresh archive Git index: %w", err)
			}
			trackedPaths = trackedPaths[trackedCount:]
		}
		args := append([]string{"--literal-pathspecs", "status", "--porcelain", "--untracked-files=all", "--ignored", "--"}, existing[:count]...)
		status, err := runGit(ctx, rootPath, args...)
		if err != nil {
			return fmt.Errorf("check archive worktree: %w", err)
		}
		if len(bytes.TrimSpace(status)) != 0 {
			return fmt.Errorf("archive path has uncommitted or ignored changes; refusing to overwrite it")
		}
		existing = existing[count:]
	}
	return nil
}

func gitPathBatchSizeBytes(paths [][]byte) int {
	maxArgumentBytes := gitPathArgumentLimit()
	size := 0
	for index, path := range paths {
		pathSize := len(path) + 1
		if index > 0 && size+pathSize > maxArgumentBytes {
			return index
		}
		size += pathSize
	}
	return len(paths)
}

func bytePathsToStrings(paths [][]byte) []string {
	result := make([]string, len(paths))
	for index, path := range paths {
		result[index] = string(path)
	}
	return result
}

func gitPathBatchSize(paths []string) int {
	maxArgumentBytes := gitPathArgumentLimit()
	size := 0
	for index, path := range paths {
		pathSize := len(path) + 1
		if index > 0 && size+pathSize > maxArgumentBytes {
			return index
		}
		size += pathSize
	}
	return len(paths)
}

func gitPathArgumentLimit() int {
	maxArgumentBytes := 16 * 1024
	switch runtime.GOOS {
	case "linux":
		maxArgumentBytes = 1 << 20
	case "darwin":
		maxArgumentBytes = 64 * 1024
	}
	return maxArgumentBytes
}

func FilterGitCommitPaths(ctx context.Context, root string, paths []string, filterValue string) ([]string, error) {
	filter, err := ParseGitCommitFilter(filterValue)
	if err != nil {
		return nil, err
	}
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve archive root: %w", err)
	}
	rootPath, err = filepath.EvalSymlinks(rootPath)
	if err != nil {
		return nil, fmt.Errorf("resolve archive root symlinks: %w", err)
	}
	if err := ensureArchiveRepository(ctx, rootPath); err != nil {
		return nil, err
	}
	relativePaths := make([]string, 0, len(paths))
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			path = filepath.Join(rootPath, path)
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("resolve archive path for Git commit filter: %w", err)
		}
		relative, err := filepath.Rel(rootPath, absolute)
		if err != nil || relative == "." || relative == ".." ||
			strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("archive path is outside the archive root")
		}
		relativePaths = append(relativePaths, filepath.ToSlash(relative))
	}
	files, err := batchFilesToStage(ctx, rootPath, relativePaths)
	if err != nil {
		return nil, err
	}
	return filter.FilterPaths(files), nil
}

func CommitPageRun(ctx context.Context, root, message string, paths []string, state PageState) error {
	_, err := CommitPageRunWithFilter(ctx, root, message, paths, state, "")
	return err
}

func CommitPageRunWithFilterAndCategorization(ctx context.Context, root, message string, paths []string, state PageState, filterValue string, categorize bool) (bool, error) {
	if !categorize {
		return CommitPageRunWithFilter(ctx, root, message, paths, state, filterValue)
	}
	filter, err := ParseGitCommitFilter(filterValue)
	if err != nil {
		return false, err
	}
	committed := false
	for _, categoryFilter := range filter.CategorizedFilterValues() {
		categoryCommitted, err := CommitPageRunWithFilter(ctx, root, message+" ("+categoryFilter+")", paths, state, categoryFilter)
		if err != nil {
			return false, err
		}
		committed = committed || categoryCommitted
	}
	return committed, nil
}

func CommitPageRunWithFilter(ctx context.Context, root, message string, paths []string, state PageState, filterValue string) (bool, error) {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(message) == "" || len(paths) == 0 {
		return false, fmt.Errorf("archive root, commit message, and page artifact paths are required")
	}
	filter, err := ParseGitCommitFilter(filterValue)
	if err != nil {
		return false, err
	}
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return false, fmt.Errorf("resolve archive root: %w", err)
	}
	if err := os.MkdirAll(rootPath, 0755); err != nil {
		return false, fmt.Errorf("create archive root: %w", err)
	}
	rootPath, err = filepath.EvalSymlinks(rootPath)
	if err != nil {
		return false, fmt.Errorf("resolve archive root symlinks: %w", err)
	}
	lock, _ := gitRootLocks.LoadOrStore(rootPath, &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	defer mutex.Unlock()
	if err := ensureArchiveRepository(ctx, rootPath); err != nil {
		return false, err
	}
	for _, identity := range []string{"GIT_AUTHOR_IDENT", "GIT_COMMITTER_IDENT"} {
		if _, err := runGit(ctx, rootPath, "var", identity); err != nil {
			return false, fmt.Errorf("local Git integration requires a configured Git author and committer identity: %w", err)
		}
	}
	if err := ensureCleanGitIndex(ctx, rootPath); err != nil {
		return false, err
	}
	_, hasPreviousHead, err := gitHead(ctx, rootPath)
	if err != nil {
		return false, fmt.Errorf("read archive Git HEAD: %w", err)
	}
	statePath := pageStatePath(rootPath, state.RegistryKey, state.AccessProfile)
	previousState, previousStateErr := os.ReadFile(statePath)
	stateExisted := previousStateErr == nil
	if previousStateErr != nil && !os.IsNotExist(previousStateErr) {
		return false, fmt.Errorf("read previous page state before Git commit: %w", previousStateErr)
	}
	if err := WritePageState(rootPath, state); err != nil {
		return false, fmt.Errorf("write page state before Git commit: %w", err)
	}
	if filter.IncludesState() {
		paths = append(append([]string(nil), paths...), statePath)
	}
	relativePaths, err := relativeGitPaths(rootPath, paths)
	if err != nil {
		return false, rollbackPageCommit(rootPath, relativePaths, statePath, previousState, stateExisted, hasPreviousHead, err)
	}
	files, err := batchFilesToStage(ctx, rootPath, relativePaths)
	if err != nil {
		return false, rollbackPageCommit(rootPath, relativePaths, statePath, previousState, stateExisted, hasPreviousHead, err)
	}
	files = filter.FilterPaths(files)
	if len(files) == 0 {
		return false, nil
	}
	if err := stageGitPaths(ctx, rootPath, files, hasPreviousHead); err != nil {
		return false, rollbackPageCommit(rootPath, files, statePath, previousState, stateExisted, hasPreviousHead, fmt.Errorf("stage completed page archive: %w", err))
	}
	hasChanges, err := hasStagedGitChanges(ctx, rootPath)
	if err != nil {
		return false, rollbackPageCommit(rootPath, files, statePath, previousState, stateExisted, hasPreviousHead, err)
	}
	if !hasChanges {
		return false, nil
	}
	if _, err := runGit(ctx, rootPath, "commit", "--quiet", "-m", message); err != nil {
		return false, rollbackPageCommit(rootPath, files, statePath, previousState, stateExisted, hasPreviousHead, fmt.Errorf("commit completed page archive: %w", err))
	}
	return true, nil
}

func CommitBatch(ctx context.Context, root, message string, commits []BatchPageCommit) error {
	_, err := CommitBatchWithFilter(ctx, root, message, commits, "")
	return err
}

func CommitBatchWithFilterAndCategorization(ctx context.Context, root, message string, commits []BatchPageCommit, filterValue string, categorize bool) (bool, error) {
	if !categorize {
		return CommitBatchWithFilter(ctx, root, message, commits, filterValue)
	}
	filter, err := ParseGitCommitFilter(filterValue)
	if err != nil {
		return false, err
	}
	committed := false
	for _, categoryFilter := range filter.CategorizedFilterValues() {
		categoryCommitted, err := CommitBatchWithFilter(ctx, root, message+" ("+categoryFilter+")", commits, categoryFilter)
		if err != nil {
			return false, err
		}
		committed = committed || categoryCommitted
	}
	return committed, nil
}

func CommitBatchWithFilter(ctx context.Context, root, message string, commits []BatchPageCommit, filterValue string) (bool, error) {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(message) == "" {
		return false, fmt.Errorf("archive root and commit message are required")
	}
	if len(commits) == 0 {
		return false, nil
	}
	filter, err := ParseGitCommitFilter(filterValue)
	if err != nil {
		return false, err
	}
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return false, fmt.Errorf("resolve archive root: %w", err)
	}
	if err := os.MkdirAll(rootPath, 0755); err != nil {
		return false, fmt.Errorf("create archive root: %w", err)
	}
	rootPath, err = filepath.EvalSymlinks(rootPath)
	if err != nil {
		return false, fmt.Errorf("resolve archive root symlinks: %w", err)
	}
	lock, _ := gitRootLocks.LoadOrStore(rootPath, &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	defer mutex.Unlock()
	if err := ensureArchiveRepository(ctx, rootPath); err != nil {
		return false, err
	}
	for _, identity := range []string{"GIT_AUTHOR_IDENT", "GIT_COMMITTER_IDENT"} {
		if _, err := runGit(ctx, rootPath, "var", identity); err != nil {
			return false, fmt.Errorf("local Git integration requires a configured Git author and committer identity: %w", err)
		}
	}
	if err := ensureCleanGitIndex(ctx, rootPath); err != nil {
		return false, err
	}
	_, hasPreviousHead, err := gitHead(ctx, rootPath)
	if err != nil {
		return false, fmt.Errorf("read archive Git HEAD: %w", err)
	}

	previousStates := make([]previousBatchState, 0, len(commits))
	allPaths := make([]string, 0)
	seenStates := make(map[string]struct{}, len(commits))
	for _, commit := range commits {
		statePath := pageStatePath(rootPath, commit.State.RegistryKey, commit.State.AccessProfile)
		if _, exists := seenStates[statePath]; exists {
			return false, fmt.Errorf("duplicate page state in archive batch: %s", statePath)
		}
		seenStates[statePath] = struct{}{}
		previous := previousBatchState{
			path: statePath, data: append([]byte(nil), commit.PreviousState...), existed: commit.StateExisted,
		}
		previousStates = append(previousStates, previous)
		allPaths = append(allPaths, commit.Paths...)
		if filter.IncludesState() {
			allPaths = append(allPaths, statePath)
		}
	}
	relativePaths, err := relativeGitPaths(rootPath, allPaths)
	if err != nil {
		return false, rollbackBatchCommit(rootPath, relativePaths, previousStates, hasPreviousHead, err)
	}
	files, err := batchFilesToStage(ctx, rootPath, relativePaths)
	if err != nil {
		return false, rollbackBatchCommit(rootPath, relativePaths, previousStates, hasPreviousHead, err)
	}
	files = filter.FilterPaths(files)
	if len(files) == 0 {
		return false, nil
	}
	if err := stageGitPaths(ctx, rootPath, files, hasPreviousHead); err != nil {
		return false, rollbackBatchCommit(rootPath, files, previousStates, hasPreviousHead, fmt.Errorf("stage completed archive batch: %w", err))
	}
	hasChanges, err := hasStagedGitChanges(ctx, rootPath)
	if err != nil {
		return false, rollbackBatchCommit(rootPath, files, previousStates, hasPreviousHead, err)
	}
	if !hasChanges {
		return false, nil
	}
	if _, err := runGit(ctx, rootPath, "commit", "--quiet", "-m", message); err != nil {
		return false, rollbackBatchCommit(rootPath, files, previousStates, hasPreviousHead, fmt.Errorf("commit completed archive batch: %w", err))
	}
	return true, nil
}

func rollbackBatchCommit(rootPath string, paths []string, previousStates []previousBatchState, hasPreviousHead bool, cause error) error {
	var rollbackErrors []error
	if len(paths) > 0 {
		var err error
		if hasPreviousHead {
			_, err = runGit(context.Background(), rootPath, append([]string{"reset", "--quiet", "HEAD", "--"}, paths...)...)
		} else {
			_, err = runGit(context.Background(), rootPath, append([]string{"rm", "--quiet", "-r", "--cached", "--ignore-unmatch", "--"}, paths...)...)
		}
		if err != nil {
			rollbackErrors = append(rollbackErrors, fmt.Errorf("unstage failed archive batch: %w", err))
		}
	}
	for _, previous := range previousStates {
		if err := restoreStateFile(previous.path, previous.data, previous.existed); err != nil {
			rollbackErrors = append(rollbackErrors, err)
		}
	}
	return errors.Join(append([]error{cause}, rollbackErrors...)...)
}

func gitHead(ctx context.Context, root string) (string, bool, error) {
	head, err := runGit(ctx, root, "rev-parse", "--verify", "HEAD")
	if err == nil {
		return strings.TrimSpace(string(head)), true, nil
	}
	if _, symbolicErr := runGit(ctx, root, "symbolic-ref", "--quiet", "HEAD"); symbolicErr == nil {
		return "", false, nil
	}
	return "", false, err
}

func ensureArchiveRepository(ctx context.Context, root string) error {
	repositoryRoot, err := runGit(ctx, root, "rev-parse", "--show-toplevel")
	if err != nil {
		if _, initErr := runGit(ctx, root, "init", "--quiet"); initErr != nil {
			return fmt.Errorf("initialize archive Git repository: %w", initErr)
		}
		repositoryRoot, err = runGit(ctx, root, "rev-parse", "--show-toplevel")
		if err != nil {
			return fmt.Errorf("verify archive Git repository: %w", err)
		}
	}
	resolvedRepositoryRoot, err := filepath.EvalSymlinks(strings.TrimSpace(string(repositoryRoot)))
	if err != nil {
		return fmt.Errorf("resolve archive Git repository root: %w", err)
	}
	if resolvedRepositoryRoot != root {
		return fmt.Errorf("archive root %q is inside another Git repository rooted at %q", root, resolvedRepositoryRoot)
	}
	return nil
}

func ensureCleanGitIndex(ctx context.Context, root string) error {
	_, err := runGit(ctx, root, "diff", "--cached", "--quiet", "--exit-code")
	if err == nil {
		return nil
	}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) && exitError.ExitCode() == 1 {
		return fmt.Errorf("archive Git index has staged changes; refusing to include unrelated files")
	}
	return fmt.Errorf("check archive Git index: %w", err)
}

func stageGitPaths(ctx context.Context, root string, paths []string, hasHead bool) error {
	indexInfo, parallel, err := parallelBatchIndexInfo(ctx, root, paths, hasHead)
	if err != nil {
		return fmt.Errorf("prepare parallel archive staging: %w", err)
	}
	if parallel {
		if _, err := runGitWithInput(ctx, root, nil, indexInfo, "update-index", "-z", "--index-info"); err != nil {
			return fmt.Errorf("merge parallel archive staging: %w", err)
		}
		return nil
	}
	var pathspecs bytes.Buffer
	for _, path := range paths {
		pathspecs.WriteString(path)
		pathspecs.WriteByte(0)
	}
	if _, err := runGitWithInput(ctx, root, nil, pathspecs.Bytes(),
		"--literal-pathspecs", "add", "--all", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
		return err
	}
	return nil
}

func hasStagedGitChanges(ctx context.Context, root string) (bool, error) {
	_, err := runGit(ctx, root, "diff", "--cached", "--quiet", "--exit-code")
	if err == nil {
		return false, nil
	}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) && exitError.ExitCode() == 1 {
		return true, nil
	}
	return false, fmt.Errorf("verify staged archive changes: %w", err)
}

func relativeGitPaths(root string, paths []string) ([]string, error) {
	relativePaths := make([]string, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		absolutePath := path
		if !filepath.IsAbs(absolutePath) {
			absolutePath = filepath.Join(root, absolutePath)
		}
		absolutePath, err := filepath.Abs(absolutePath)
		if err != nil {
			return nil, fmt.Errorf("resolve archive artifact path: %w", err)
		}
		resolvedPath, err := filepath.EvalSymlinks(absolutePath)
		if os.IsNotExist(err) {
			parent, parentErr := filepath.EvalSymlinks(filepath.Dir(absolutePath))
			if parentErr == nil {
				resolvedPath = filepath.Join(parent, filepath.Base(absolutePath))
				err = nil
			}
		}
		if err != nil {
			return nil, fmt.Errorf("resolve archive artifact %q: %w", path, err)
		}
		relativePath, err := filepath.Rel(root, resolvedPath)
		if err != nil || relativePath == "." || relativePath == ".." ||
			strings.HasPrefix(relativePath, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("archive artifact %q resolves outside the archive root", path)
		}
		relativePath = filepath.ToSlash(relativePath)
		if _, exists := seen[relativePath]; exists {
			continue
		}
		seen[relativePath] = struct{}{}
		relativePaths = append(relativePaths, relativePath)
	}
	return relativePaths, nil
}

func rollbackPageCommit(root string, paths []string, statePath string, previousState []byte, stateExisted, hasHead bool, cause error) error {
	var rollbackErrors []error
	if len(paths) > 0 {
		var err error
		if hasHead {
			_, err = runGit(context.Background(), root, append([]string{"reset", "--quiet", "HEAD", "--"}, paths...)...)
		} else {
			_, err = runGit(context.Background(), root, append([]string{"rm", "--quiet", "-r", "--cached", "--ignore-unmatch", "--"}, paths...)...)
		}
		if err != nil {
			rollbackErrors = append(rollbackErrors, fmt.Errorf("unstage failed page archive: %w", err))
		}
	}
	if err := restoreStateFile(statePath, previousState, stateExisted); err != nil {
		rollbackErrors = append(rollbackErrors, fmt.Errorf("restore previous page state: %w", err))
	}
	return errors.Join(append([]error{cause}, rollbackErrors...)...)
}

func restoreStateFile(path string, previous []byte, existed bool) error {
	if !existed {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".page-state-rollback-")
	if err != nil {
		return err
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	if _, err := file.Write(previous); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(tempPath, path)
}

func runGit(ctx context.Context, root string, args ...string) ([]byte, error) {
	return runGitWithEnv(ctx, root, nil, args...)
}

func runGitWithEnv(ctx context.Context, root string, extraEnv []string, args ...string) ([]byte, error) {
	return runGitWithInput(ctx, root, extraEnv, nil, args...)
}

func runGitWithInput(ctx context.Context, root string, extraEnv []string, input []byte, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "git", args...)
	command.Dir = root
	if input != nil {
		command.Stdin = bytes.NewReader(input)
	}
	if len(extraEnv) > 0 {
		overrides := make(map[string]string, len(extraEnv))
		unset := make(map[string]bool)
		for _, entry := range extraEnv {
			name, value, ok := strings.Cut(entry, "=")
			if name == "" {
				return nil, fmt.Errorf("invalid Git environment override %q", name)
			}
			if ok {
				overrides[name] = value
				delete(unset, name)
			} else {
				delete(overrides, name)
				unset[name] = true
			}
		}
		environment := make([]string, 0, len(os.Environ())+len(overrides))
		for _, entry := range os.Environ() {
			name, _, ok := strings.Cut(entry, "=")
			if !ok || unset[name] {
				continue
			}
			if value, overridden := overrides[name]; overridden {
				environment = append(environment, name+"="+value)
				delete(overrides, name)
			} else {
				environment = append(environment, entry)
			}
		}
		for name, value := range overrides {
			environment = append(environment, name+"="+value)
		}
		command.Env = environment
	}
	output, err := command.CombinedOutput()
	if err != nil {
		details := strings.TrimSpace(string(output))
		if details == "" {
			return nil, fmt.Errorf("%s: %w", strings.Join(args, " "), err)
		}
		return nil, fmt.Errorf("%s: %w: %s", strings.Join(args, " "), err, details)
	}
	return output, nil
}
