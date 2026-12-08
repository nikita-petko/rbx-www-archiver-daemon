package archive

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateGitHubConfig(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyPath, []byte("test key"), 0600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		config  GitHubConfig
		wantErr bool
	}{
		{
			name: "HTTPS",
			config: GitHubConfig{
				RemoteURL: "https://github.com/owner/repository.git",
				Username:  "user",
				Token:     "token",
			},
		},
		{
			name: "SSH URL",
			config: GitHubConfig{
				RemoteURL:  "ssh://git@github.com/owner/repository.git",
				SSHKeyPath: keyPath,
			},
		},
		{
			name: "SSH SCP syntax",
			config: GitHubConfig{
				RemoteURL:  "git@github.com:owner/repository.git",
				SSHKeyPath: keyPath,
			},
		},
		{
			name: "HTTPS without token",
			config: GitHubConfig{
				RemoteURL: "https://github.com/owner/repository",
				Username:  "user",
			},
			wantErr: true,
		},
		{
			name: "embedded remote credentials",
			config: GitHubConfig{
				RemoteURL: "https://user:token@github.com/owner/repository",
				Username:  "user",
				Token:     "token",
			},
			wantErr: true,
		},
		{
			name: "non-GitHub remote",
			config: GitHubConfig{
				RemoteURL: "https://example.com/owner/repository",
				Username:  "user",
				Token:     "token",
			},
			wantErr: true,
		},
		{
			name: "SSH mixed with HTTPS credentials",
			config: GitHubConfig{
				RemoteURL:  "git@github.com:owner/repository",
				Username:   "user",
				Token:      "token",
				SSHKeyPath: keyPath,
			},
			wantErr: true,
		},
		{
			name: "SSH missing key",
			config: GitHubConfig{
				RemoteURL: "git@github.com:owner/repository",
			},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateGitHubConfig(test.config)
			if (err != nil) != test.wantErr {
				t.Fatalf("ValidateGitHubConfig() error = %v; wantErr %t", err, test.wantErr)
			}
		})
	}
}

func TestPushGitRemoteToLocalBareRepository(t *testing.T) {
	setTestGitIdentity(t)
	root := t.TempDir()
	runGitTest(t, root, "init", "--quiet", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "page.html"), []byte("snapshot"), 0644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "page.html")
	runGitTest(t, root, "commit", "--quiet", "-m", "archive page")

	bareRemote := filepath.Join(t.TempDir(), "remote.git")
	if output, err := exec.Command("git", "init", "--quiet", "--bare", bareRemote).CombinedOutput(); err != nil {
		t.Fatalf("initialize bare remote: %v: %s", err, output)
	}
	if err := pushGitRemote(context.Background(), root, bareRemote, "HEAD:refs/heads/main", nil); err != nil {
		t.Fatal(err)
	}
	remoteHead, err := exec.Command("git", "--git-dir", bareRemote, "rev-parse", "refs/heads/main").CombinedOutput()
	if err != nil {
		t.Fatalf("read bare remote head: %v: %s", err, remoteHead)
	}
	localHead := runGitTest(t, root, "rev-parse", "HEAD")
	if strings.TrimSpace(string(remoteHead)) != strings.TrimSpace(string(localHead)) {
		t.Fatalf("remote head = %q; local head = %q", remoteHead, localHead)
	}
}

func TestWriteGitHubSyncStatusOutsideArchiveCommits(t *testing.T) {
	root := t.TempDir()
	runGitTest(t, root, "init", "--quiet")
	status := GitHubSyncStatus{
		RegistryKey:   "home",
		AccessProfile: "unauthenticated",
		CrawlID:       "crawl-1",
		RemoteURL:     "https://github.com/owner/repository.git",
		CommitSHA:     "abc123",
		Status:        "failed",
		AttemptedAt:   time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		Error:         "push failed",
	}
	if err := WriteGitHubSyncStatus(root, status); err != nil {
		t.Fatal(err)
	}

	gitDirectory := strings.TrimSpace(string(runGitTest(t, root, "rev-parse", "--absolute-git-dir")))
	statusPath := filepath.Join(gitDirectory, "archiver-sync-status", "home", "unauthenticated", "crawl-1.json")
	contents, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), `"status": "failed"`) ||
		strings.Contains(string(contents), "token") {
		t.Fatalf("sync status contents = %s", contents)
	}
	worktreeStatus := runGitTest(t, root, "status", "--porcelain")
	if strings.TrimSpace(string(worktreeStatus)) != "" {
		t.Fatalf("archive worktree status = %q; sync status should remain outside tracked archive files", worktreeStatus)
	}
}
