package archive

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCommitPageRunInitializesRepositoryAndLeavesPageStateUncommittedByDefault(t *testing.T) {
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
	if !strings.Contains(string(status), "?? state/") {
		t.Fatalf("Git status after commit = %q; want local untracked page state", status)
	}
	message := runGitTest(t, root, "log", "-1", "--format=%s")
	if strings.TrimSpace(string(message)) != "archive home run-1" {
		t.Fatalf("commit message = %q", message)
	}
	if err := exec.Command("git", "-C", root, "cat-file", "-e", "HEAD:state/pages/home/unauthenticated.json").Run(); err == nil {
		t.Fatal("page state was included in the default commit")
	}
	persisted, err := ReadPageState(root, state.RegistryKey, state.AccessProfile)
	if err != nil || persisted == nil || persisted.LastSuccessfulCrawlID != state.LastSuccessfulCrawlID {
		t.Fatalf("local page state = %#v, %v", persisted, err)
	}
}

func TestCommitPageRunCanIncludeStateByFilter(t *testing.T) {
	setTestGitIdentity(t)
	root := t.TempDir()
	artifactPath := filepath.Join(root, "pages", "home", "run-1", "page.html")
	if err := os.MkdirAll(filepath.Dir(artifactPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifactPath, []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	state := testPageState("run-1")
	committed, err := CommitPageRunWithFilter(context.Background(), root, "archive home run-1", []string{artifactPath}, state, "state,page:html")
	if err != nil || !committed {
		t.Fatalf("CommitPageRunWithFilter() = %t, %v; want committed state", committed, err)
	}
	if status := strings.TrimSpace(string(runGitTest(t, root, "status", "--porcelain"))); status != "" {
		t.Fatalf("Git status after state-filtered commit = %q; want clean", status)
	}
}

func TestCommitBatchInitializesRepositoryAndLeavesStatesUncommittedByDefault(t *testing.T) {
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
	if status := string(runGitTest(t, root, "status", "--porcelain")); !strings.Contains(status, "?? state/") {
		t.Fatalf("Git status after batch commit = %q; want local untracked states", status)
	}
	if count := strings.TrimSpace(string(runGitTest(t, root, "rev-list", "--count", "HEAD"))); count != "1" {
		t.Fatalf("batch commit count = %q; want 1", count)
	}
	for _, state := range []PageState{first, second} {
		persisted, err := ReadPageState(root, state.RegistryKey, state.AccessProfile)
		if err != nil || persisted == nil {
			t.Fatalf("local state %s = %#v, %v", state.RegistryKey, persisted, err)
		}
	}
}

func TestCommitBatchParallelStagesAddsUpdatesAndDeletions(t *testing.T) {
	setTestGitIdentity(t)
	root := t.TempDir()
	assets := filepath.Join(root, "assets", "current")
	if err := os.MkdirAll(assets, 0o755); err != nil {
		t.Fatal(err)
	}
	for index := range 200 {
		path := filepath.Join(assets, fmt.Sprintf("asset-%03d.js", index))
		if err := os.WriteFile(path, []byte(fmt.Sprintf("asset-%03d", index)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	previous := testPageState("run-1")
	previous.RegistryKey = "home"
	if err := WritePageState(root, previous); err != nil {
		t.Fatal(err)
	}
	if err := CommitBatch(context.Background(), root, "initial batch", []BatchPageCommit{{
		Paths: []string{"assets/current"}, State: previous,
	}}); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(assets, "asset-000.js"), []byte("updated"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(assets, "asset-001.js")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "asset-200.js"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	statePath := PageStatePath(root, previous.RegistryKey, previous.AccessProfile)
	previousData, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	next := testPageState("run-2")
	next.RegistryKey = previous.RegistryKey
	if err := WritePageState(root, next); err != nil {
		t.Fatal(err)
	}
	if err := CommitBatch(context.Background(), root, "updated batch", []BatchPageCommit{{
		Paths: []string{"assets/current"}, State: next,
		PreviousState: previousData, StateExisted: true,
	}}); err != nil {
		t.Fatal(err)
	}
	if status := string(runGitTest(t, root, "status", "--porcelain")); !strings.Contains(status, "?? state/") {
		t.Fatalf("Git status after parallel batch commit = %q; want local untracked state", status)
	}
	if output := string(runGitTest(t, root, "show", "HEAD:assets/current/asset-000.js")); output != "updated" {
		t.Fatalf("updated asset content = %q", output)
	}
	if err := exec.Command("git", "-C", root, "cat-file", "-e", "HEAD:assets/current/asset-001.js").Run(); err == nil {
		t.Fatal("deleted asset still exists in the latest commit")
	}
	if output := string(runGitTest(t, root, "show", "HEAD:assets/current/asset-200.js")); output != "new" {
		t.Fatalf("new asset content = %q", output)
	}
	if count := strings.TrimSpace(string(runGitTest(t, root, "rev-list", "--count", "HEAD"))); count != "2" {
		t.Fatalf("commit count = %q; want 2", count)
	}

	hookPath := filepath.Join(root, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	previousData, err = os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "asset-002.js"), []byte("failed commit"), 0o644); err != nil {
		t.Fatal(err)
	}
	failedState := testPageState("run-3")
	failedState.RegistryKey = previous.RegistryKey
	if err := WritePageState(root, failedState); err != nil {
		t.Fatal(err)
	}
	err = CommitBatch(context.Background(), root, "failing batch", []BatchPageCommit{{
		Paths: []string{"assets/current"}, State: failedState,
		PreviousState: previousData, StateExisted: true,
	}})
	if err == nil {
		t.Fatal("parallel batch commit with a failing hook unexpectedly succeeded")
	}
	runGitTest(t, root, "diff", "--cached", "--quiet", "--exit-code")
	status := string(runGitTest(t, root, "status", "--porcelain"))
	if !strings.Contains(status, "?? state/") || !strings.Contains(status, "assets/current/asset-002.js") {
		t.Fatalf("worktree after failed parallel commit = %q; want uncommitted state and asset changes", status)
	}
	persisted, err := ReadPageState(root, previous.RegistryKey, previous.AccessProfile)
	if err != nil || persisted == nil || persisted.LastSuccessfulCrawlID != next.LastSuccessfulCrawlID {
		t.Fatalf("state after failed parallel commit = %#v, %v; want prior run-2 state", persisted, err)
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
		!strings.Contains(string(status), "?? state/") {
		t.Fatalf("worktree after failed commit = %q; want artifact and local state changes", status)
	}
}

func TestCheckArchivePathsCleanProtectsChanges(t *testing.T) {
	for _, kind := range []string{"clean", "stat-only", "modified", "deleted", "untracked", "ignored"} {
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
			case "stat-only":
				touched := time.Now().Add(time.Minute)
				if err := os.Chtimes(tracked, touched, touched); err != nil {
					t.Fatal(err)
				}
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
			if (err == nil) != (kind == "clean" || kind == "stat-only") {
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
	missingPath := filepath.Join(root, strings.Repeat("n", 200), strings.Repeat("t", 200))
	missingRelative, err := filepath.Rel(root, missingPath)
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, gitPathArgumentLimit()/(len(missingRelative)+1)+1)
	for i := range paths {
		paths[i] = missingPath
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
