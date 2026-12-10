package archive

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestGitCommitFilterDefaultsToEverythingExceptState(t *testing.T) {
	filter, err := ParseGitCommitFilter("")
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"bundles/home/bundle.js":                true,
		"pages/Home/page.html":                  true,
		"sources/current/src/app.ts":            true,
		"misc-assets/home/style.css":            true,
		"state/pages/home/unauthenticated.json": false,
	} {
		if got := filter.IncludesPath(path); got != want {
			t.Errorf("IncludesPath(%q) = %t; want %t", path, got, want)
		}
	}
}

func TestGitCommitFilterMatchesCategoriesAndSubcategories(t *testing.T) {
	filter, err := ParseGitCommitFilter("bundle:js,bundle:metadata,page:html")
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"bundles/home/bundle.js":                true,
		"bundles/home/metadata.json":            true,
		"pages/Home/page.html":                  true,
		"misc-pages/home/page.html":             true,
		"bundles/home/bundle.css":               false,
		"bundles/home/source-maps/app.map":      false,
		"pages/Home/metadata.json":              false,
		"sources/current/src/app.ts":            false,
		"state/pages/home/unauthenticated.json": false,
	} {
		if got := filter.IncludesPath(path); got != want {
			t.Errorf("IncludesPath(%q) = %t; want %t", path, got, want)
		}
	}
}

func TestParseGitCommitFilterRejectsUnknownSelectors(t *testing.T) {
	for _, value := range []string{"unknown", "bundle:html", "state:json", "all,bundles", "pages,,sources"} {
		if _, err := ParseGitCommitFilter(value); err == nil {
			t.Errorf("ParseGitCommitFilter(%q) error = nil; want validation error", value)
		}
	}
}

func TestCommitPageRunFiltersFilesAndDoesNotCommitState(t *testing.T) {
	setTestGitIdentity(t)
	root := t.TempDir()
	jsPath := filepath.Join(root, "bundles", "home", "bundle.js")
	cssPath := filepath.Join(root, "bundles", "home", "bundle.css")
	metadataPath := filepath.Join(root, "bundles", "home", "metadata.json")
	for path, content := range map[string]string{
		jsPath:       "js",
		cssPath:      "css",
		metadataPath: "{}",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	state := testPageState("run-1")
	committed, err := CommitPageRunWithFilter(context.Background(), root, "archive selected artifacts",
		[]string{filepath.Dir(jsPath)}, state, "bundle:js")
	if err != nil || !committed {
		t.Fatalf("CommitPageRunWithFilter() = %t, %v; want a commit", committed, err)
	}
	if got := string(runGitTest(t, root, "show", "HEAD:bundles/home/bundle.js")); got != "js" {
		t.Fatalf("committed JavaScript = %q; want js", got)
	}
	for _, path := range []string{"bundles/home/bundle.css", "bundles/home/metadata.json", "state/pages/home/unauthenticated.json"} {
		if err := exec.Command("git", "-C", root, "cat-file", "-e", "HEAD:"+path).Run(); err == nil {
			t.Errorf("%s unexpectedly appears in commit", path)
		}
	}

}

func TestCommitPageRunWithNoMatchingFilesWritesStateWithoutEmptyCommit(t *testing.T) {
	setTestGitIdentity(t)
	root := t.TempDir()
	pagePath := filepath.Join(root, "pages", "home", "page.html")
	if err := os.MkdirAll(filepath.Dir(pagePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pagePath, []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	committed, err := CommitPageRunWithFilter(context.Background(), root, "nothing selected",
		[]string{filepath.Dir(pagePath)}, testPageState("run-1"), "bundle:js")
	if err != nil || committed {
		t.Fatalf("CommitPageRunWithFilter() = %t, %v; want no commit", committed, err)
	}
	if _, err := os.Stat(PageStatePath(root, "home", "unauthenticated")); err != nil {
		t.Fatalf("local page state was not updated: %v", err)
	}
	if _, err := exec.Command("git", "-C", root, "rev-parse", "--verify", "HEAD").Output(); err == nil {
		t.Fatal("filter with no matching artifacts created a commit")
	}
}
