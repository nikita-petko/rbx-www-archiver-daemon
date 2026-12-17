package archive

import (
	"context"
	"net/http"
	"net/http/httptest"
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

func TestGitHubPushDisablesCurlTrace(t *testing.T) {
	t.Setenv("GIT_CURL_VERBOSE", "1")
	t.Setenv("GIT_TRACE_CURL", "1")
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	env, cleanup, err := githubPushEnvironment(GitHubConfig{
		RemoteURL: "https://github.com/owner/repository.git",
		Username:  "archive-bot",
		Token:     "test-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	_, err = runGitWithEnv(context.Background(), t.TempDir(), env, "ls-remote", server.URL+"/repo")
	if err == nil {
		t.Fatal("expected the local HTTP server to reject the request")
	}
	if strings.Contains(err.Error(), "== Info:") || strings.Contains(err.Error(), "Send header:") {
		t.Fatal("Git curl tracing was not disabled")
	}
}

func TestGitHubHTTPSAskpass(t *testing.T) {
	config := GitHubConfig{
		RemoteURL: "https://github.com/owner/repository.git",
		Username:  "archive-bot",
		Token:     "test-token",
	}
	env, cleanup, err := githubPushEnvironment(config)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	for _, input := range []string{
		"protocol=https\nhost=github.com\n\n",
		"protocol=https\nhost=github.com\nusername=archive-bot\n\n",
	} {
		output, err := runGitWithInput(context.Background(), t.TempDir(), env, []byte(input), "-c", "credential.helper=", "-c", "credential.interactive=always", "credential", "fill")
		if err != nil {
			t.Fatalf("Git credential fill: %v", err)
		}
		if !strings.Contains(string(output), "username=archive-bot\n") ||
			!strings.Contains(string(output), "password=test-token\n") {
			t.Fatal("Git credential fill did not return the configured credentials")
		}
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "GIT_ASKPASS=") {
			command := exec.Command(strings.TrimPrefix(entry, "GIT_ASKPASS="), "Password for 'https://archive-bot@github.com.evil.example': ")
			command.Env = append(os.Environ(), env...)
			if err := command.Run(); err == nil {
				t.Fatal("askpass accepted a non-GitHub host")
			}
			return
		}
	}
	t.Fatal("GIT_ASKPASS is missing")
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

func TestSyncGitRemoteFastForwardsAndChecksOutRemoteBranch(t *testing.T) {
	setTestGitIdentity(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	if output, err := exec.Command("git", "init", "--quiet", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("initialize bare remote: %v: %s", err, output)
	}
	source := t.TempDir()
	runGitTest(t, source, "init", "--quiet", "-b", "main")
	if err := os.WriteFile(filepath.Join(source, "page.html"), []byte("remote snapshot"), 0644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, source, "add", "page.html")
	runGitTest(t, source, "commit", "--quiet", "-m", "remote archive")
	if err := pushGitRemote(context.Background(), source, remote, "HEAD:refs/heads/main", nil); err != nil {
		t.Fatal(err)
	}

	local := filepath.Join(t.TempDir(), "archive")
	if err := os.MkdirAll(local, 0755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, local, "init", "--quiet")
	if err := syncGitRemote(context.Background(), local, remote, nil); err != nil {
		t.Fatal(err)
	}
	if branch := strings.TrimSpace(string(runGitTest(t, local, "branch", "--show-current"))); branch != "main" {
		t.Fatalf("local branch = %q; want main", branch)
	}
	if contents, err := os.ReadFile(filepath.Join(local, "page.html")); err != nil || string(contents) != "remote snapshot" {
		t.Fatalf("synced page = %q, %v", contents, err)
	}
}

func TestSyncGitRemoteMergesUnrelatedHistories(t *testing.T) {
	setTestGitIdentity(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	if output, err := exec.Command("git", "init", "--quiet", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("initialize bare remote: %v: %s", err, output)
	}
	source := t.TempDir()
	runGitTest(t, source, "init", "--quiet", "-b", "master")
	if err := os.WriteFile(filepath.Join(source, "remote.txt"), []byte("remote"), 0644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, source, "add", "remote.txt")
	runGitTest(t, source, "commit", "--quiet", "-m", "remote archive")
	if err := pushGitRemote(context.Background(), source, remote, "HEAD:refs/heads/master", nil); err != nil {
		t.Fatal(err)
	}

	local := filepath.Join(t.TempDir(), "archive")
	if err := os.MkdirAll(local, 0755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, local, "init", "--quiet", "-b", "master")
	if err := os.WriteFile(filepath.Join(local, "local.txt"), []byte("local"), 0644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, local, "add", "local.txt")
	runGitTest(t, local, "commit", "--quiet", "-m", "local archive")

	if err := syncGitRemote(context.Background(), local, remote, nil); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"local.txt": "local", "remote.txt": "remote"} {
		contents, err := os.ReadFile(filepath.Join(local, name))
		if err != nil || string(contents) != want {
			t.Fatalf("synced %s = %q, %v", name, contents, err)
		}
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
