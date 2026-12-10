package archive

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLayoutBundlePathOmitsHashInGitMode(t *testing.T) {
	metadata := PageMetadata{
		RegistryKey: "home", AccessProfile: "unauthenticated", CrawlID: "run-1",
	}
	bundle := BundleMetadata{BundleName: "AppBundle", URL: "https://www.roblox.com/app.js"}
	gitPath := layoutBundlePath(LayoutGit, metadata, bundle, false)
	if gitPath != filepath.Join("bundles", "AppBundle", "unauthenticated", "home") {
		t.Fatalf("Git bundle path = %q", gitPath)
	}
	omittedPath := layoutBundlePath(LayoutGit, metadata, bundle, true)
	if omittedPath != filepath.Join("bundles", "AppBundle", "unauthenticated") {
		t.Fatalf("Git bundle path without registry key = %q", omittedPath)
	}
	historicalPath := layoutBundlePath(LayoutHistorical, metadata, bundle, false)
	if !strings.Contains(historicalPath, "AppBundle") || filepath.Base(historicalPath) != "run-1" {
		t.Fatalf("historical bundle path = %q", historicalPath)
	}
	if historicalPath == gitPath {
		t.Fatalf("historical bundle path unexpectedly matches Git path: %q", historicalPath)
	}
	historicalOmittedPath := layoutBundlePath(LayoutHistorical, metadata, bundle, true)
	historicalParts := strings.Split(historicalPath, string(filepath.Separator))
	omittedHistoricalParts := strings.Split(historicalOmittedPath, string(filepath.Separator))
	if len(historicalParts) != 6 || len(omittedHistoricalParts) != 5 ||
		strings.Join(omittedHistoricalParts, string(filepath.Separator)) !=
			filepath.Join("bundles", "AppBundle", "unauthenticated", historicalParts[4], "run-1") {
		t.Fatalf("historical bundle path without registry key = %q", historicalOmittedPath)
	}
}

func TestLayoutPageAndMiscAssetPathsCanOmitRegistryKey(t *testing.T) {
	metadata := PageMetadata{
		RegistryKey: "home", AccessProfile: "unauthenticated", CrawlID: "run-1",
		IdentityClassification: IdentityControl, ObservedInternalPageName: "Home",
	}
	if got, want := layoutPagePath(LayoutGit, metadata, true), filepath.Join("pages", "Home", "unauthenticated"); got != want {
		t.Fatalf("page path without registry key = %q; want %q", got, want)
	}
	if got, want := layoutMiscAssetsPath(LayoutGit, metadata, true), filepath.Join("misc-assets", "home", "unauthenticated"); got != want {
		t.Fatalf("misc asset path without registry key = %q; want %q", got, want)
	}
}

func TestPrepareLayoutRunCanOmitRegistryKeyFromPaths(t *testing.T) {
	root := t.TempDir()
	metadata := PageMetadata{
		CrawlID: "run-1", RegistryKey: "home", AccessProfile: "unauthenticated",
		IdentityClassification: IdentityControl, ObservedInternalPageName: "Home",
	}
	prepared, err := PrepareLayoutRunWithPathOptions(root, LayoutGit, metadata, []byte("<html></html>"), nil, nil, false, SourceLayoutDefault, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := prepared.Finish(false); err != nil {
			t.Fatal(err)
		}
	}()
	if !prepared.State.OmitRegistryKeyFromPaths {
		t.Fatal("prepared page state did not retain the path option")
	}
	wantSuffix := filepath.Join("failures", "artifacts", "run-1", "pages", "Home", "unauthenticated")
	found := false
	for _, path := range prepared.Paths() {
		if strings.HasSuffix(path, wantSuffix) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("prepared paths = %#v; want suffix %q", prepared.Paths(), wantSuffix)
	}
}

func TestWriteBundlesArchivesImmutableVersionWithFallbackName(t *testing.T) {
	root := t.TempDir()
	const (
		registryKey   = "home"
		accessProfile = "unauthenticated"
		crawlID       = "run-1"
	)
	input := []BundleMetadata{{
		URL:             "https://www.roblox.com/assets/app.js",
		ResponseURL:     "https://www.roblox.com/assets/app.js",
		ResponseStatus:  200,
		FetchStatus:     "archived",
		SourceMapStatus: "not_scanned",
		ReferringPages:  []string{"home/unauthenticated"},
		Content:         []byte("window.bundle = true;"),
	}}

	got, err := WriteBundles(root, registryKey, accessProfile, crawlID, input)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 1 || got[0].BundleName == "" || !got[0].BundleNameMissing ||
		got[0].SHA256 == "" || got[0].ContentVersion != got[0].SHA256 || got[0].ArchivePath == "" {
		t.Fatalf("bundle metadata = %#v", got)
	}
	if !strings.HasPrefix(got[0].ArchivePath, filepath.Join("bundles", got[0].BundleName, accessProfile, got[0].ContentVersion)) {
		t.Fatalf("bundle archive path = %q", got[0].ArchivePath)
	}
	bundlePath := filepath.Join(root, filepath.FromSlash(got[0].ArchivePath))
	content, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != string(input[0].Content) {
		t.Fatalf("bundle.js = %q; want %q", content, input[0].Content)
	}

	metadataPath := filepath.Join(filepath.Dir(bundlePath), "metadata.json")
	metadataBytes, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatal(err)
	}
	var persisted BundleMetadata
	if err := json.Unmarshal(metadataBytes, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.BundleName != got[0].BundleName || persisted.SHA256 != got[0].SHA256 {
		t.Fatalf("persisted bundle metadata = %#v", persisted)
	}

	repeated, err := WriteBundles(root, registryKey, accessProfile, crawlID, input)
	if err == nil || repeated[0].FetchStatus != "archive_failed" {
		t.Fatalf("repeated bundle write = %#v, %v; want immutable archive error", repeated, err)
	}
}

func TestWriteBundlesArchivesRawSourceMapsBesideBundle(t *testing.T) {
	root := t.TempDir()
	input := []BundleMetadata{{
		BundleName:      "HomeBundle",
		URL:             "https://www.roblox.com/app.js",
		ResponseURL:     "https://www.roblox.com/app.js",
		FetchStatus:     "archived",
		SourceMapStatus: "complete",
		ReferringPages:  []string{"home/unauthenticated"},
		Content:         []byte("window.bundle = true;"),
		SourceMaps: []SourceMapMetadata{{
			URL:         "https://www.roblox.com/app.js.map",
			ResponseURL: "https://www.roblox.com/app.js.map",
			FetchStatus: "archived",
			ParseStatus: "parsed",
			Content:     []byte(`{"version":3,"sources":[],"mappings":""}`),
		}},
	}}

	got, err := WriteBundles(root, "home", "unauthenticated", "run-1", input)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[0].SourceMaps) != 1 || got[0].SourceMaps[0].SHA256 == "" || got[0].SourceMaps[0].ArchivePath == "" {
		t.Fatalf("source-map metadata = %#v", got[0].SourceMaps)
	}
	bundlePath := filepath.Join(root, filepath.FromSlash(got[0].ArchivePath))
	mapPath := filepath.Join(root, filepath.FromSlash(got[0].SourceMaps[0].ArchivePath))
	if filepath.Dir(mapPath) != filepath.Join(filepath.Dir(bundlePath), "source-maps") {
		t.Fatalf("source map path = %q; want next to bundle observation %q", mapPath, bundlePath)
	}
	mapContent, err := os.ReadFile(mapPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(mapContent) != string(input[0].SourceMaps[0].Content) {
		t.Fatalf("raw source map = %q; want %q", mapContent, input[0].SourceMaps[0].Content)
	}

	metadataBytes, err := os.ReadFile(filepath.Join(filepath.Dir(bundlePath), "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted BundleMetadata
	if err := json.Unmarshal(metadataBytes, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.SourceMaps[0].ArchivePath != got[0].SourceMaps[0].ArchivePath ||
		persisted.SourceMaps[0].SHA256 != got[0].SourceMaps[0].SHA256 {
		t.Fatalf("persisted source-map metadata = %#v", persisted.SourceMaps)
	}
}
