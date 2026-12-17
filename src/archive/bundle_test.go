package archive

import (
	"crypto/sha256"
	"encoding/hex"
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
	bundle := BundleMetadata{
		BundleName: "AppBundle", BundleKey: "AppBundle___1234_m", URL: "https://www.roblox.com/app.js",
		AssetType: "javascript",
	}
	gitPath := layoutBundlePath(LayoutGit, metadata, bundle, false)
	if gitPath != filepath.Join("bundles", "AppBundle___1234_m", "javascript", "unauthenticated", "home") {
		t.Fatalf("Git bundle path = %q", gitPath)
	}
	omittedPath := layoutBundlePath(LayoutGit, metadata, bundle, true)
	if omittedPath != filepath.Join("bundles", "AppBundle___1234_m", "javascript", "unauthenticated") {
		t.Fatalf("Git bundle path without registry key = %q", omittedPath)
	}
	cssBundle := bundle
	cssBundle.AssetType = "css"
	if cssPath := layoutBundlePath(LayoutGit, metadata, cssBundle, true); cssPath == omittedPath {
		t.Fatalf("JavaScript and CSS bundles share archive path %q", cssPath)
	}
	otherVariant := bundle
	otherVariant.BundleKey = "AppBundle___5678_m"
	if otherPath := layoutBundlePath(LayoutGit, metadata, otherVariant, true); otherPath == omittedPath {
		t.Fatalf("different source bundle identifiers share archive path %q", otherPath)
	}
	historicalPath := layoutBundlePath(LayoutHistorical, metadata, bundle, false)
	if !strings.Contains(historicalPath, "AppBundle___1234_m") || filepath.Base(historicalPath) != "run-1" {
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
			filepath.Join("bundles", "AppBundle___1234_m", "unauthenticated", historicalParts[4], "run-1") {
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

func TestGitBundleMetadataPreservesReferringPagesAcrossPageUpdates(t *testing.T) {
	root := t.TempDir()
	bundleURL := "https://www.roblox.com/shared.js"
	for _, page := range []struct {
		key      string
		referrer string
		crawlID  string
	}{
		{key: "landing", referrer: "landing/unauthenticated", crawlID: "run-1"},
		{key: "home", referrer: "home/unauthenticated", crawlID: "run-2"},
	} {
		metadata := PageMetadata{
			CrawlID: page.crawlID, RegistryKey: page.key, AccessProfile: "unauthenticated",
			IdentityClassification: IdentityControl, ObservedInternalPageName: "Home",
			Bundles: []BundleMetadata{{
				BundleName: "Shared", AssetType: "javascript", URL: bundleURL,
				FetchStatus: "archived", SourceMapStatus: "not_found",
				ReferringPages: []string{page.referrer}, Content: []byte("window.shared = true;"),
			}},
		}
		prepared, err := PrepareLayoutRunWithPathOptions(
			root, LayoutGit, metadata, []byte("<html></html>"), nil, nil, true,
			SourceLayoutDefault, true,
		)
		if err != nil {
			t.Fatalf("prepare page %s: %v", page.key, err)
		}
		if err := prepared.Publish(); err != nil {
			t.Fatalf("publish page %s: %v", page.key, err)
		}
		if err := prepared.Finish(true); err != nil {
			t.Fatalf("finish page %s: %v", page.key, err)
		}
	}

	metadataPath := filepath.Join(root, "bundles", "Shared", "javascript", "unauthenticated", "metadata.json")
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatal(err)
	}
	var persisted BundleMetadata
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(persisted.ReferringPages, ","), "landing/unauthenticated,home/unauthenticated"; got != want {
		t.Fatalf("bundle referring pages = %q; want %q", got, want)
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

func TestIncompleteGitLayoutKeepsSameNameBundlesSeparate(t *testing.T) {
	root := t.TempDir()
	metadata := PageMetadata{
		CrawlID: "run-1", RegistryKey: "group-details", AccessProfile: "authenticated",
		IdentityClassification: IdentityControl, ObservedInternalPageName: "GroupDetails",
		Bundles: []BundleMetadata{
			{
				BundleName: "ReactStyleGuide", URL: "https://www.roblox.com/a.js",
				AssetType: "javascript", FetchStatus: "archived", Content: []byte("window.a = true;"),
			},
			{
				BundleName: "ReactStyleGuide", URL: "https://www.roblox.com/b.js",
				AssetType: "javascript", FetchStatus: "archived", Content: []byte("window.b = true;"),
			},
		},
	}

	prepared, err := PrepareLayoutRun(root, LayoutGit, metadata, []byte("<html></html>"), nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepared.Publish(); err != nil {
		t.Fatalf("publish incomplete archive: %v", err)
	}
	if err := prepared.Finish(true); err != nil {
		t.Fatal(err)
	}

	var bundlePaths []string
	bundlePrefix := filepath.Join(root, "failures", "artifacts", "run-1", "bundles")
	for _, path := range prepared.Paths() {
		if !strings.HasPrefix(path, bundlePrefix+string(filepath.Separator)) {
			continue
		}
		bundlePaths = append(bundlePaths, path)
		if _, err := os.Stat(path); err != nil {
			t.Errorf("published bundle %q: %v", path, err)
		}
	}
	if len(bundlePaths) != 2 || bundlePaths[0] == bundlePaths[1] {
		t.Fatalf("incomplete bundle paths = %#v; want two distinct bundle paths", bundlePaths)
	}
}

func TestGitLayoutKeepsSameNameJavaScriptAndCSSBundlesSeparate(t *testing.T) {
	root := t.TempDir()
	oldBundleDir := filepath.Join(root, "bundles", "ReactStyleGuide", "authenticated")
	if err := os.MkdirAll(oldBundleDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldBundleDir, "bundle.css"), []byte("old css"), 0644); err != nil {
		t.Fatal(err)
	}
	previous := &PageState{
		RegistryKey: "home", AccessProfile: "authenticated",
		IdentityClassification: IdentityControl, ObservedInternalPageName: "Home",
		LayoutMode: LayoutGit, OmitRegistryKeyFromPaths: true,
		BundleValidators: []BundleValidatorState{{
			ArchivePath: "bundles/ReactStyleGuide/authenticated/bundle.css",
		}},
	}
	metadata := PageMetadata{
		CrawlID: "run-1", RegistryKey: "home", AccessProfile: "authenticated",
		IdentityClassification: IdentityControl, ObservedInternalPageName: "Home",
		Bundles: []BundleMetadata{
			{
				BundleName: "ReactStyleGuide", URL: "https://www.roblox.com/app.js",
				AssetType: "javascript", FetchStatus: "archived", Content: []byte("window.app = true;"),
			},
			{
				BundleName: "ReactStyleGuide", URL: "https://css.roblox.com/app.css",
				AssetType: "css", FetchStatus: "archived", Content: []byte("body { color: red; }"),
			},
		},
	}
	prepared, err := PrepareLayoutRunWithPathOptions(
		root, LayoutGit, metadata, []byte("<html></html>"), nil, previous, true, SourceLayoutDefault, true,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepared.Publish(); err != nil {
		t.Fatal(err)
	}
	if err := prepared.Finish(true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldBundleDir); !os.IsNotExist(err) {
		t.Fatalf("legacy bundle path remains after migration: %v", err)
	}

	if len(prepared.Metadata.Bundles) != 2 {
		t.Fatalf("published bundle metadata count = %d; want 2", len(prepared.Metadata.Bundles))
	}
	wantContent := map[string]string{
		"javascript": "window.app = true;",
		"css":        "body { color: red; }",
	}
	for _, bundle := range prepared.Metadata.Bundles {
		path := filepath.Join(root, filepath.FromSlash(bundle.ArchivePath))
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s bundle at %q: %v", bundle.AssetType, path, err)
		}
		if string(content) != wantContent[bundle.AssetType] {
			t.Errorf("%s bundle = %q; want %q", bundle.AssetType, content, wantContent[bundle.AssetType])
		}
	}
}

func TestWriteStagedFileReusesMatchingArchiveFile(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target", "bundle.js")
	staged := filepath.Join(root, "staged", "bundle.js")
	content := []byte("window.shared = true;")
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, content, 0644); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(content)
	if err := writeStagedFileReusing(staged, content, target, hex.EncodeToString(digest[:])); err != nil {
		t.Fatal(err)
	}
	targetInfo, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	stagedInfo, err := os.Stat(staged)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(targetInfo, stagedInfo) {
		t.Fatal("matching staged file was copied instead of reusing the existing file")
	}

	changed := []byte("window.shared = false;")
	changedDigest := sha256.Sum256(changed)
	nextStage := filepath.Join(root, "staged-next", "bundle.js")
	if err := writeStagedFileReusing(nextStage, changed, target, hex.EncodeToString(changedDigest[:])); err != nil {
		t.Fatal(err)
	}
	nextInfo, err := os.Stat(nextStage)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(targetInfo, nextInfo) {
		t.Fatal("changed staged file reused the old archive file")
	}
	got, err := os.ReadFile(nextStage)
	if err != nil || string(got) != string(changed) {
		t.Fatalf("changed staged content = %q, %v", got, err)
	}
}

func TestWriteBundlesCanReuseExistingBundleAndSourceMapFiles(t *testing.T) {
	root := t.TempDir()
	bundlePath := filepath.Join(root, "existing", "bundle.js")
	mapPath := filepath.Join(root, "existing", "source.map")
	bundleContent := []byte("window.shared = true;")
	mapContent := []byte(`{"version":3,"sources":[],"mappings":""}`)
	for path, content := range map[string][]byte{bundlePath: bundleContent, mapPath: mapContent} {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0644); err != nil {
			t.Fatal(err)
		}
	}
	bundles, err := writeBundles(root, "page", "unauthenticated", "run", []BundleMetadata{{
		BundleName: "AppBundle", URL: "https://example.test/app.js", FetchStatus: "archived",
		Content: bundleContent, SourceMaps: []SourceMapMetadata{{
			URL: "https://example.test/app.js.map", FetchStatus: "archived", Content: mapContent,
		}},
	}}, func(_ BundleMetadata, sourceMap *SourceMapMetadata) string {
		if sourceMap == nil {
			return bundlePath
		}
		return mapPath
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []struct {
		staged   string
		existing string
	}{
		{filepath.Join(root, filepath.FromSlash(bundles[0].ArchivePath)), bundlePath},
		{filepath.Join(root, filepath.FromSlash(bundles[0].SourceMaps[0].ArchivePath)), mapPath},
	} {
		stagedInfo, err := os.Stat(path.staged)
		if err != nil {
			t.Fatal(err)
		}
		existingInfo, err := os.Stat(path.existing)
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(stagedInfo, existingInfo) {
			t.Fatalf("staged file %q did not reuse %q", path.staged, path.existing)
		}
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
