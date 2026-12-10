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
	gitPath := layoutBundlePath(LayoutGit, metadata, bundle)
	if gitPath != filepath.Join("bundles", "AppBundle", "unauthenticated", "home") {
		t.Fatalf("Git bundle path = %q", gitPath)
	}
	historicalPath := layoutBundlePath(LayoutHistorical, metadata, bundle)
	if !strings.Contains(historicalPath, "AppBundle") || filepath.Base(historicalPath) != "run-1" {
		t.Fatalf("historical bundle path = %q", historicalPath)
	}
	if historicalPath == gitPath {
		t.Fatalf("historical bundle path unexpectedly matches Git path: %q", historicalPath)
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
