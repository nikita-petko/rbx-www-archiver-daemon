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

func TestCommitPageRunInitializesRepositoryAndCommitsPageState(t *testing.T) {
	setTestGitIdentity(t)
	root := t.TempDir()
	artifactPath := filepath.Join(root, "pages", "home", "run-1", "page.html")
	if err := os.MkdirAll(filepath.Dir(artifactPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifactPath, []byte("<html></html>"), 0644); err != nil {
		t.Fatal(err)
	}
	state := testPageState("run-1")

	if err := CommitPageRun(context.Background(), root, "archive home run-1", []string{artifactPath}, state); err != nil {
		t.Fatal(err)
	}
	status := runGitTest(t, root, "status", "--porcelain")
	if strings.TrimSpace(string(status)) != "" {
		t.Fatalf("Git status after commit = %q; want clean", status)
	}
	message := runGitTest(t, root, "log", "-1", "--format=%s")
	if strings.TrimSpace(string(message)) != "archive home run-1" {
		t.Fatalf("commit message = %q", message)
	}
	persisted, err := ReadPageState(root, state.RegistryKey, state.AccessProfile)
	if err != nil || persisted == nil || persisted.LastSuccessfulCrawlID != state.LastSuccessfulCrawlID {
		t.Fatalf("committed page state = %#v, %v", persisted, err)
	}
}

func TestCommitBatchInitializesRepositoryAndCommitsAllStates(t *testing.T) {
	setTestGitIdentity(t)
	root := t.TempDir()
	firstArtifact := filepath.Join(root, "pages", "home", "unauthenticated", "run-1", "page.html")
	secondArtifact := filepath.Join(root, "pages", "login", "unauthenticated", "run-1", "page.html")
	for _, artifact := range []string{firstArtifact, secondArtifact} {
		if err := os.MkdirAll(filepath.Dir(artifact), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(artifact, []byte("<html></html>"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	first := testPageState("run-1")
	first.RegistryKey = "home"
	second := testPageState("run-1")
	second.RegistryKey = "login"
	if err := WritePageState(root, first); err != nil {
		t.Fatal(err)
	}
	if err := WritePageState(root, second); err != nil {
		t.Fatal(err)
	}
	if err := WritePageState(root, first); err != nil {
		t.Fatal(err)
	}
	if err := WritePageState(root, second); err != nil {
		t.Fatal(err)
	}
	if err := CommitBatch(context.Background(), root, "Archive crawl batch (2 pages)", []BatchPageCommit{
		{Paths: []string{filepath.Dir(firstArtifact)}, State: first, StateExisted: false},
		{Paths: []string{filepath.Dir(secondArtifact)}, State: second, StateExisted: false},
	}); err != nil {
		t.Fatal(err)
	}
	if status := strings.TrimSpace(string(runGitTest(t, root, "status", "--porcelain"))); status != "" {
		t.Fatalf("Git status after batch commit = %q", status)
	}
	if count := strings.TrimSpace(string(runGitTest(t, root, "rev-list", "--count", "HEAD"))); count != "1" {
		t.Fatalf("batch commit count = %q; want 1", count)
	}
	for _, state := range []PageState{first, second} {
		persisted, err := ReadPageState(root, state.RegistryKey, state.AccessProfile)
		if err != nil || persisted == nil {
			t.Fatalf("committed state %s = %#v, %v", state.RegistryKey, persisted, err)
		}
	}
}

func TestCommitBatchRollsBackStatesAndIndexOnCommitFailure(t *testing.T) {
	setTestGitIdentity(t)
	root := t.TempDir()
	runGitTest(t, root, "init", "--quiet")
	firstArtifact := filepath.Join(root, "pages", "home", "unauthenticated", "run-1", "page.html")
	secondArtifact := filepath.Join(root, "pages", "login", "unauthenticated", "run-1", "page.html")
	for _, artifact := range []string{firstArtifact, secondArtifact} {
		if err := os.MkdirAll(filepath.Dir(artifact), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(artifact, []byte("<html></html>"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	hookPath := filepath.Join(root, ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(hookPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	first := testPageState("run-1")
	first.RegistryKey = "home"
	second := testPageState("run-1")
	second.RegistryKey = "login"
	if err := CommitBatch(context.Background(), root, "Archive crawl batch (2 pages)", []BatchPageCommit{
		{Paths: []string{filepath.Dir(firstArtifact)}, State: first},
		{Paths: []string{filepath.Dir(secondArtifact)}, State: second},
	}); err == nil {
		t.Fatal("CommitBatch() error = nil; want pre-commit hook failure")
	}
	status := runGitTest(t, root, "status", "--porcelain")
	if !strings.Contains(string(status), "?? pages/") ||
		strings.Contains(string(status), "state/pages/") {
		t.Fatalf("Git status after failed batch commit = %q; want only uncommitted artifacts", status)
	}
}

func TestCommitPageRunRollsBackStateAndIndexOnCommitFailure(t *testing.T) {
	setTestGitIdentity(t)
	root := t.TempDir()
	firstArtifact := filepath.Join(root, "pages", "home", "run-1", "page.html")
	if err := os.MkdirAll(filepath.Dir(firstArtifact), 0755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(firstArtifact, []byte("first"), 0644); err != nil {
		t.Fatal(err)
	}
	firstState := testPageState("run-1")
	if err := CommitPageRun(context.Background(), root, "archive run-1", []string{firstArtifact}, firstState); err != nil {
		t.Fatal(err)
	}

	hookPath := filepath.Join(root, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	secondArtifact := filepath.Join(root, "pages", "home", "run-2", "page.html")
	if err := os.MkdirAll(filepath.Dir(secondArtifact), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondArtifact, []byte("second"), 0644); err != nil {
		t.Fatal(err)
	}
	secondState := testPageState("run-2")
	if err := CommitPageRun(context.Background(), root, "archive run-2", []string{secondArtifact}, secondState); err == nil {
		t.Fatal("CommitPageRun() error = nil; want pre-commit hook failure")
	}

	persisted, err := ReadPageState(root, firstState.RegistryKey, firstState.AccessProfile)
	if err != nil || persisted == nil || persisted.LastSuccessfulCrawlID != "run-1" {
		t.Fatalf("page state after failed commit = %#v, %v; want prior run-1 state", persisted, err)
	}
	staged := runGitTest(t, root, "diff", "--cached", "--quiet", "--exit-code")
	if len(staged) != 0 {
		t.Fatalf("unexpected staged diff output: %q", staged)
	}
	status := runGitTest(t, root, "status", "--porcelain")
	if !strings.Contains(string(status), "?? pages/home/run-2/") ||
		strings.Contains(string(status), "state/pages/home/unauthenticated.json") {
		t.Fatalf("worktree after failed commit = %q; want only the uncommitted artifact", status)
	}
}

func TestCheckArchivePathsCleanBatchesAndProtectsChanges(t *testing.T) {
	for _, kind := range []string{"clean", "modified", "deleted", "untracked", "ignored"} {
		t.Run(kind, func(t *testing.T) {
			setTestGitIdentity(t)
			root := t.TempDir()
			runGitTest(t, root, "init", "--quiet")
			tracked := filepath.Join(root, "special[1].js")
			if err := os.WriteFile(tracked, []byte("original"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored.js\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGitTest(t, root, "add", "--all")
			runGitTest(t, root, "commit", "--quiet", "-m", "initial")

			var paths []string
			for i := 0; i < 129; i++ {
				paths = append(paths, tracked)
			}
			switch kind {
			case "modified":
				if err := os.WriteFile(tracked, []byte("changed"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "deleted":
				if err := os.Remove(tracked); err != nil {
					t.Fatal(err)
				}
			case "untracked", "ignored":
				extra := filepath.Join(root, kind+".js")
				if err := os.WriteFile(extra, []byte("user data"), 0o644); err != nil {
					t.Fatal(err)
				}
				paths = append(paths, extra)
			}
			err := CheckArchivePathsClean(context.Background(), root, paths)
			if (err == nil) != (kind == "clean") {
				t.Fatalf("CheckArchivePathsClean() error = %v for %s", err, kind)
			}
		})
	}
}

func TestCheckArchivePathsCleanDetectsDeletedDirectoryInLaterBatch(t *testing.T) {
	setTestGitIdentity(t)
	root := t.TempDir()
	runGitTest(t, root, "init", "--quiet")
	dir := filepath.Join(root, "deleted[1]")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "tracked.js")
	if err := os.WriteFile(file, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "--all")
	runGitTest(t, root, "commit", "--quiet", "-m", "initial")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 128)
	for i := range paths {
		paths[i] = filepath.Join(root, "not-tracked")
	}
	paths = append(paths, dir)
	if err := CheckArchivePathsClean(context.Background(), root, paths); err == nil {
		t.Fatal("expected deleted tracked directory to be rejected")
	}
}

func setTestGitIdentity(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_AUTHOR_NAME", "Archive Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "archive-test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Archive Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "archive-test@example.invalid")
}

func testPageState(crawlID string) PageState {
	return PageState{
		RegistryKey:            "home",
		AccessProfile:          "unauthenticated",
		LastSuccessfulCrawlID:  crawlID,
		LastSuccessfulAt:       time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		CanonicalPageSHA256:    "page-digest-" + crawlID,
		IdentityClassification: IdentityControl,
	}
}

func runGitTest(t *testing.T, root string, args ...string) []byte {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", root}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
	return output
}
