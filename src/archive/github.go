package archive

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type GitHubConfig struct {
	RemoteURL  string
	Username   string
	Token      string
	SSHKeyPath string
}

type GitHubSyncStatus struct {
	RegistryKey   string    `json:"registry_key"`
	AccessProfile string    `json:"access_profile"`
	CrawlID       string    `json:"crawl_id"`
	RemoteURL     string    `json:"remote_url"`
	CommitSHA     string    `json:"commit_sha,omitempty"`
	Status        string    `json:"status"`
	AttemptedAt   time.Time `json:"attempted_at"`
	Error         string    `json:"error,omitempty"`
}

var githubSCPRemotePattern = regexp.MustCompile(`^git@github\.com:([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)$`)
var githubRepositoryComponentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func ValidateGitHubConfig(config GitHubConfig) error {
	remoteType, err := githubRemoteType(config.RemoteURL)
	if err != nil {
		return err
	}
	switch remoteType {
	case "https":
		if config.Username == "" || config.Token == "" || config.SSHKeyPath != "" {
			return fmt.Errorf("HTTPS GitHub integration requires a username and GITHUB_TOKEN, and must not configure an SSH key")
		}
		if strings.ContainsAny(config.Username+config.Token, "\r\n") {
			return fmt.Errorf("GitHub HTTPS credentials contain invalid characters")
		}
	case "ssh":
		if config.SSHKeyPath == "" || config.Username != "" || config.Token != "" {
			return fmt.Errorf("SSH GitHub integration requires an SSH key path and must not configure HTTPS credentials")
		}
		keyInfo, err := os.Stat(config.SSHKeyPath)
		if err != nil {
			return fmt.Errorf("read configured GitHub SSH key: %w", err)
		}
		if !keyInfo.Mode().IsRegular() {
			return fmt.Errorf("configured GitHub SSH key is not a regular file")
		}
	default:
		return fmt.Errorf("unsupported GitHub authentication mode")
	}
	return nil
}

func PushGitHub(ctx context.Context, root string, config GitHubConfig) (string, error) {
	if err := ValidateGitHubConfig(config); err != nil {
		return "", err
	}
	commitSHA, hasHead, err := gitHead(ctx, root)
	if err != nil {
		return "", fmt.Errorf("read local archive commit before GitHub sync: %w", err)
	}
	if !hasHead {
		return "", fmt.Errorf("cannot sync archive to GitHub before its first local commit")
	}
	branchOutput, err := runGit(ctx, root, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return commitSHA, fmt.Errorf("GitHub sync requires a checked-out local branch: %w", err)
	}
	branch := strings.TrimSpace(string(branchOutput))
	if branch == "" {
		return commitSHA, fmt.Errorf("GitHub sync requires a non-empty local branch name")
	}
	if _, err := runGit(ctx, root, "check-ref-format", "--branch", branch); err != nil {
		return commitSHA, fmt.Errorf("local archive branch name is invalid")
	}

	extraEnv, cleanup, err := githubPushEnvironment(config)
	if err != nil {
		return commitSHA, err
	}
	defer cleanup()

	refspec := "HEAD:refs/heads/" + branch
	if err := pushGitRemote(ctx, root, config.RemoteURL, refspec, extraEnv); err != nil {
		return commitSHA, redactGitHubPushError(err, config)
	}
	return commitSHA, nil
}

// SyncGitHub synchronizes the local archive repository with its configured
// GitHub repository before a crawl starts.
func SyncGitHub(ctx context.Context, root string, config GitHubConfig) error {
	if err := ValidateGitHubConfig(config); err != nil {
		return err
	}
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolve archive root before GitHub sync: %w", err)
	}
	if err := os.MkdirAll(rootPath, 0755); err != nil {
		return fmt.Errorf("create archive root before GitHub sync: %w", err)
	}
	if err := ensureArchiveRepository(ctx, rootPath); err != nil {
		return fmt.Errorf("prepare archive repository before GitHub sync: %w", err)
	}
	extraEnv, cleanup, err := githubPushEnvironment(config)
	if err != nil {
		return err
	}
	defer cleanup()
	if err := syncGitRemote(ctx, rootPath, config.RemoteURL, extraEnv); err != nil {
		return fmt.Errorf("GitHub sync failed: %s", redactGitHubError(err, config))
	}
	return nil
}

func syncGitRemote(ctx context.Context, root, remoteURL string, extraEnv []string) error {
	if _, err := runGit(ctx, root, "remote", "get-url", "origin"); err != nil {
		if _, err := runGitWithEnv(ctx, root, extraEnv, "remote", "add", "origin", remoteURL); err != nil {
			return fmt.Errorf("configure GitHub remote: %w", err)
		}
	} else if _, err := runGitWithEnv(ctx, root, extraEnv, "remote", "set-url", "origin", remoteURL); err != nil {
		return fmt.Errorf("update GitHub remote: %w", err)
	}
	if output, err := runGit(ctx, root, "status", "--porcelain", "--untracked-files=no"); err != nil {
		return fmt.Errorf("check archive worktree before GitHub sync: %w", err)
	} else if strings.TrimSpace(string(output)) != "" {
		return fmt.Errorf("archive worktree has tracked changes; refusing to synchronize GitHub")
	}
	if _, err := runGitWithEnv(ctx, root, extraEnv, "-c", "credential.helper=", "fetch", "--prune", "origin"); err != nil {
		return fmt.Errorf("fetch GitHub repository: %w", err)
	}

	branchesOutput, err := runGit(ctx, root, "for-each-ref", "--format=%(refname:strip=3)", "refs/remotes/origin/")
	if err != nil {
		return fmt.Errorf("list fetched GitHub branches: %w", err)
	}
	branches := make(map[string]bool)
	for _, branch := range strings.Split(strings.TrimSpace(string(branchesOutput)), "\n") {
		if branch != "" && branch != "HEAD" {
			branches[branch] = true
		}
	}
	if len(branches) == 0 {
		return nil
	}

	branchOutput, _ := runGit(ctx, root, "symbolic-ref", "--quiet", "--short", "HEAD")
	branch := strings.TrimSpace(string(branchOutput))
	if !branches[branch] {
		headOutput, headErr := runGit(ctx, root, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
		if headErr == nil {
			branch = strings.TrimPrefix(strings.TrimSpace(string(headOutput)), "origin/")
		}
	}
	if !branches[branch] {
		candidates := make([]string, 0, len(branches))
		for candidate := range branches {
			candidates = append(candidates, candidate)
		}
		sort.Strings(candidates)
		branch = candidates[0]
	}
	if branch == "" {
		return fmt.Errorf("GitHub repository has no usable branch")
	}

	current := strings.TrimSpace(string(branchOutput))
	_, hasHead, err := gitHead(ctx, root)
	if err != nil {
		return fmt.Errorf("inspect local archive HEAD before GitHub sync: %w", err)
	}
	if current != branch || !hasHead {
		if _, err := runGit(ctx, root, "checkout", "--quiet", "-B", branch, "--track", "origin/"+branch); err != nil {
			return fmt.Errorf("check out synchronized GitHub branch %q: %w", branch, err)
		}
		return nil
	}
	if _, err := runGit(ctx, root, "merge", "--ff-only", "origin/"+branch); err != nil {
		if !strings.Contains(err.Error(), "refusing to merge unrelated histories") {
			return fmt.Errorf("fast-forward local archive from GitHub branch %q: %w", branch, err)
		}
		if _, mergeErr := runGit(ctx, root, "merge", "--allow-unrelated-histories", "--no-edit", "origin/"+branch); mergeErr != nil {
			_, _ = runGit(ctx, root, "merge", "--abort")
			return fmt.Errorf("merge unrelated local and GitHub histories for branch %q: %w", branch, mergeErr)
		}
	}
	return nil
}

func pushGitRemote(ctx context.Context, root, remoteURL, refspec string, extraEnv []string) error {
	_, err := runGitWithEnv(
		ctx,
		root,
		extraEnv,
		"-c", "credential.helper=",
		"push", "--porcelain", remoteURL, refspec,
	)
	if err != nil {
		return fmt.Errorf("push to Git remote: %w", err)
	}
	return nil
}

func WriteGitHubSyncStatus(root string, status GitHubSyncStatus) error {
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolve archive root for GitHub sync status: %w", err)
	}
	gitDirectory, err := runGit(context.Background(), rootPath, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return fmt.Errorf("resolve archive Git metadata directory: %w", err)
	}
	statusDirectory := filepath.Join(
		strings.TrimSpace(string(gitDirectory)),
		"archiver-sync-status",
		safeSegment(status.RegistryKey),
		safeSegment(status.AccessProfile),
	)
	if err := os.MkdirAll(statusDirectory, 0755); err != nil {
		return fmt.Errorf("create GitHub sync status directory: %w", err)
	}
	encoded, err := json.MarshalIndent(status, "", "  ")
	if err != nil {
		return fmt.Errorf("encode GitHub sync status: %w", err)
	}
	encoded = append(encoded, '\n')
	file, err := os.CreateTemp(statusDirectory, ".sync-status-")
	if err != nil {
		return fmt.Errorf("stage GitHub sync status: %w", err)
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	if _, err := file.Write(encoded); err != nil {
		_ = file.Close()
		return fmt.Errorf("write GitHub sync status: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync GitHub sync status: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close GitHub sync status: %w", err)
	}
	target := filepath.Join(statusDirectory, safeSegment(status.CrawlID)+".json")
	if err := os.Rename(tempPath, target); err != nil {
		return fmt.Errorf("publish GitHub sync status: %w", err)
	}
	return nil
}

func githubRemoteType(remoteURL string) (string, error) {
	if remoteURL == "" || strings.TrimSpace(remoteURL) != remoteURL || strings.ContainsAny(remoteURL, "\r\n") {
		return "", fmt.Errorf("GitHub remote URL is required and must be a single line")
	}
	if githubSCPRemotePattern.MatchString(remoteURL) {
		matches := githubSCPRemotePattern.FindStringSubmatch(remoteURL)
		if validGitHubRepositoryPath(matches[1], matches[2]) {
			return "ssh", nil
		}
		return "", fmt.Errorf("GitHub SSH remote must identify an owner and repository")
	}
	parsed, err := url.Parse(remoteURL)
	if err != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		parsed.Hostname() == "" || !strings.EqualFold(parsed.Hostname(), "github.com") || parsed.Port() != "" {
		return "", fmt.Errorf("GitHub remote must be an HTTPS or SSH URL on github.com without embedded credentials")
	}
	if parsed.Scheme != "https" && parsed.Scheme != "ssh" {
		return "", fmt.Errorf("GitHub remote must use HTTPS or SSH")
	}
	segments := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(segments) != 2 || !validGitHubRepositoryPath(segments[0], segments[1]) {
		return "", fmt.Errorf("GitHub remote URL must identify exactly one owner and repository")
	}
	if parsed.Scheme == "ssh" {
		if parsed.User == nil {
			return "", fmt.Errorf("SSH GitHub remote must use the git user without a password")
		}
		password, hasPassword := parsed.User.Password()
		if parsed.User.Username() != "git" || hasPassword || password != "" {
			return "", fmt.Errorf("SSH GitHub remote must use the git user without a password")
		}
		return "ssh", nil
	}
	if parsed.User != nil {
		return "", fmt.Errorf("HTTPS GitHub remote must not embed credentials")
	}
	return "https", nil
}

func validGitHubRepositoryPath(owner, repository string) bool {
	if strings.HasSuffix(repository, ".git") {
		repository = strings.TrimSuffix(repository, ".git")
	}
	return githubRepositoryComponentPattern.MatchString(owner) &&
		githubRepositoryComponentPattern.MatchString(repository)
}

func githubPushEnvironment(config GitHubConfig) ([]string, func(), error) {
	environment := []string{
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS_REQUIRE=force",
		"GIT_TRACE=0",
		"GIT_TRACE_CURL=0",
		"GIT_TRACE_PACKET=0",
		"GIT_CURL_VERBOSE",
		"LC_ALL=C",
	}
	switch remoteType, _ := githubRemoteType(config.RemoteURL); remoteType {
	case "https":
		askpassPath, cleanup, err := writeGitHelper("archiver-git-askpass-", `#!/bin/sh
case "$1" in
  "Username for 'https://github.com': ") printf '%s\n' "$ARCHIVER_GITHUB_USERNAME" ;;
  "Password for 'https://github.com': ") printf '%s\n' "$ARCHIVER_GITHUB_TOKEN" ;;
  "Password for 'https://${ARCHIVER_GITHUB_USERNAME}@github.com': ") printf '%s\n' "$ARCHIVER_GITHUB_TOKEN" ;;
  *) exit 1 ;;
esac
`)
		if err != nil {
			return nil, func() {}, fmt.Errorf("create temporary GitHub credential helper: %w", err)
		}
		environment = append(environment,
			"GIT_ASKPASS="+askpassPath,
			"ARCHIVER_GITHUB_USERNAME="+config.Username,
			"ARCHIVER_GITHUB_TOKEN="+config.Token,
		)
		return environment, cleanup, nil
	case "ssh":
		keyPath, err := filepath.Abs(config.SSHKeyPath)
		if err != nil {
			return nil, func() {}, fmt.Errorf("resolve configured GitHub SSH key: %w", err)
		}
		keyPath, err = filepath.EvalSymlinks(keyPath)
		if err != nil {
			return nil, func() {}, fmt.Errorf("resolve configured GitHub SSH key symlinks: %w", err)
		}
		sshWrapperPath, cleanup, err := writeGitHelper("archiver-git-ssh-", `#!/bin/sh
exec ssh -i "$ARCHIVER_GITHUB_SSH_KEY" -o IdentitiesOnly=yes -o BatchMode=yes "$@"
`)
		if err != nil {
			return nil, func() {}, fmt.Errorf("create temporary GitHub SSH wrapper: %w", err)
		}
		environment = append(environment,
			"GIT_SSH="+sshWrapperPath,
			"GIT_SSH_VARIANT=ssh",
			"ARCHIVER_GITHUB_SSH_KEY="+keyPath,
		)
		return environment, cleanup, nil
	default:
		return nil, func() {}, fmt.Errorf("unsupported GitHub authentication mode")
	}
}

func writeGitHelper(pattern, contents string) (string, func(), error) {
	file, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", func() {}, err
	}
	path := file.Name()
	cleanup := func() { _ = os.Remove(path) }
	if err := file.Chmod(0700); err != nil {
		_ = file.Close()
		cleanup()
		return "", func() {}, err
	}
	if _, err := file.WriteString(contents); err != nil {
		_ = file.Close()
		cleanup()
		return "", func() {}, err
	}
	if err := file.Close(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return path, cleanup, nil
}

func redactGitHubPushError(err error, config GitHubConfig) error {
	return fmt.Errorf("GitHub push failed: %s", redactGitHubError(err, config))
}

func redactGitHubError(err error, config GitHubConfig) string {
	message := err.Error()
	if config.Token != "" {
		message = strings.ReplaceAll(message, config.Token, "[redacted]")
		encodedCredentials := base64.StdEncoding.EncodeToString([]byte(config.Username + ":" + config.Token))
		message = strings.ReplaceAll(message, encodedCredentials, "[redacted]")
	}
	return message
}
