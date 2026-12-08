package archive

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWritePageRunFailureUsesGitMetadataWhenAvailable(t *testing.T) {
	root := t.TempDir()
	runGitTest(t, root, "init", "--quiet")
	failure := PageRunFailure{
		CrawlID:       "crawl-1",
		RegistryKey:   "home",
		AccessProfile: "unauthenticated",
		RequestedURL:  "https://www.roblox.com/",
		StartedAt:     time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		FailedAt:      time.Date(2026, 12, 8, 0, 0, 1, 0, time.UTC),
		Error:         "page returned HTTP status 503",
	}
	if err := WritePageRunFailure(root, failure); err != nil {
		t.Fatal(err)
	}

	gitDirectory := strings.TrimSpace(string(runGitTest(t, root, "rev-parse", "--absolute-git-dir")))
	failurePath := filepath.Join(gitDirectory, "archiver-run-failures", "home", "unauthenticated", "crawl-1.json")
	content, err := os.ReadFile(failurePath)
	if err != nil {
		t.Fatal(err)
	}
	var persisted PageRunFailure
	if err := json.Unmarshal(content, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Error != failure.Error || persisted.RequestedURL != failure.RequestedURL {
		t.Fatalf("persisted failure = %#v; want %#v", persisted, failure)
	}
	if status := strings.TrimSpace(string(runGitTest(t, root, "status", "--porcelain"))); status != "" {
		t.Fatalf("Git worktree status = %q; failure record should remain in Git metadata", status)
	}
}
