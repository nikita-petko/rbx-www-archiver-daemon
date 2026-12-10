package archive

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteBatchPageStateDoesNotChangePersistedData(t *testing.T) {
	root := t.TempDir()
	state := testPageState("batch-run")
	if err := WriteBatchPageState(root, state); err != nil {
		t.Fatal(err)
	}
	persisted, err := ReadPageState(root, state.RegistryKey, state.AccessProfile)
	if err != nil {
		t.Fatal(err)
	}
	if persisted == nil || persisted.LastSuccessfulCrawlID != "batch-run" {
		t.Fatalf("batch state = %#v", persisted)
	}
}

func TestPageStatePersistsAndComparesChangesSeparately(t *testing.T) {
	first := PageMetadata{
		CrawlID:                 "run-1",
		CrawledAt:               time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC),
		RegistryKey:             "home",
		AccessProfile:           "unauthenticated",
		IdentityClassification:  IdentityMisc,
		MiscAssetCaptureEnabled: true,
		MiscAssetCaptureStatus:  "complete",
		BundleCaptureStatus:     "complete",
		Bundles: []BundleMetadata{{
			URL: "https://www.roblox.com/app.js", FetchStatus: "archived", SHA256: "bundle-v1",
		}},
		MiscAssets: []MiscAsset{{
			URL: "https://www.roblox.com/app.js", Kind: "javascript", Status: "archived", SHA256: "asset-v1",
		}},
	}

	signals, state := ComparePage(nil, first, []byte("<html>one</html>"))
	if signals.BaselineAvailable || signals.PageContentChanged != nil || signals.IdentityChanged != nil {
		t.Fatalf("first-run signals = %#v; want no comparison baseline", signals)
	}

	root := t.TempDir()
	if got, err := ReadPageState(root, first.RegistryKey, first.AccessProfile); err != nil || got != nil {
		t.Fatalf("ReadPageState() = %#v, %v; want no existing state", got, err)
	}
	if err := WritePageState(root, state); err != nil {
		t.Fatal(err)
	}
	previous, err := ReadPageState(root, first.RegistryKey, first.AccessProfile)
	if err != nil {
		t.Fatal(err)
	}
	if previous == nil || previous.LastSuccessfulCrawlID != first.CrawlID || previous.AssetSetSHA256 == "" {
		t.Fatalf("persisted page state = %#v", previous)
	}

	second := first
	second.CrawlID = "run-2"
	second.CrawledAt = first.CrawledAt.Add(time.Minute)
	second.MiscAssets = []MiscAsset{{
		URL: "https://www.roblox.com/app.js", Kind: "javascript", Status: "archived", SHA256: "asset-v2",
	}}
	signals, nextState := ComparePage(previous, second, []byte("<html>one</html>"))
	if signals.PreviousCrawlID != first.CrawlID ||
		!isFalse(signals.PageContentChanged) ||
		!isFalse(signals.IdentityChanged) ||
		!isTrue(signals.AssetSetChanged) ||
		!isTrue(signals.Changed) {
		t.Fatalf("asset-only change signals = %#v", signals)
	}

	identityRun := second
	identityRun.CrawlID = "run-identity"
	identityRun.IdentityClassification = IdentityObserved
	identityRun.ObservedInternalPageName = "Home"
	signals, _ = ComparePage(&nextState, identityRun, []byte("<html>one</html>"))
	if !isFalse(signals.PageContentChanged) || !isTrue(signals.IdentityChanged) || !isTrue(signals.Changed) {
		t.Fatalf("identity-only change signals = %#v", signals)
	}

	third := second
	third.CrawlID = "run-3"
	third.CrawledAt = second.CrawledAt.Add(time.Minute)
	third.MiscAssetCaptureStatus = "partial"
	third.MiscAssets = []MiscAsset{{
		URL: "https://www.roblox.com/app.js", Kind: "javascript", Status: "failed",
	}}
	signals, partialState := ComparePage(&nextState, third, []byte("<html>one</html>"))
	if signals.AssetSetChanged != nil {
		t.Fatalf("partial asset capture produced an asset-set comparison: %#v", signals)
	}
	if signals.Changed != nil {
		t.Fatalf("partial asset capture reported an overall change result: %#v", signals)
	}
	if partialState.AssetSetSHA256 != nextState.AssetSetSHA256 || partialState.AssetSetCrawlID != nextState.AssetSetCrawlID {
		t.Fatalf("partial run advanced asset baseline: %#v; previous %#v", partialState, nextState)
	}
}

func TestPageStateIncludesSourceMapDigestsInAssetChanges(t *testing.T) {
	first := PageMetadata{
		CrawlID:                "run-1",
		CrawledAt:              time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC),
		RegistryKey:            "home",
		AccessProfile:          "unauthenticated",
		IdentityClassification: IdentityControl,
		BundleCaptureStatus:    "complete",
		Bundles: []BundleMetadata{{
			URL: "https://www.roblox.com/app.js", FetchStatus: "archived", SHA256: "bundle-v1",
			SourceMapStatus: "complete",
			SourceMaps: []SourceMapMetadata{{
				URL: "https://www.roblox.com/app.js.map", FetchStatus: "archived", ParseStatus: "parsed", SHA256: "map-v1",
			}},
		}},
	}
	_, previous := ComparePage(nil, first, []byte("<html></html>"))

	second := first
	second.CrawlID = "run-2"
	second.CrawledAt = first.CrawledAt.Add(time.Minute)
	second.Bundles = append([]BundleMetadata(nil), first.Bundles...)
	second.Bundles[0].SourceMaps = append([]SourceMapMetadata(nil), first.Bundles[0].SourceMaps...)
	second.Bundles[0].SourceMaps[0].SHA256 = "map-v2"
	signals, _ := ComparePage(&previous, second, []byte("<html></html>"))
	if !isTrue(signals.AssetSetChanged) || !isTrue(signals.Changed) {
		t.Fatalf("source-map-only change signals = %#v", signals)
	}
}

func TestPageStateTreatsConfiguredSkippedSourceMapsAsComplete(t *testing.T) {
	first := PageMetadata{
		CrawlID: "run-1", RegistryKey: "home", AccessProfile: "unauthenticated",
		BundleCaptureStatus: "complete",
		Bundles: []BundleMetadata{{
			URL: "https://example.test/app.js", FetchStatus: "archived", SHA256: "bundle-v1",
			SourceMapStatus: "complete",
			SourceMaps: []SourceMapMetadata{{
				URL:         "https://internal-assets.rbxcdn.com/app.js.map",
				FetchStatus: "skipped", ParseStatus: "not_attempted", SkipReason: "configured_host",
			}},
		}},
	}
	_, previous := ComparePage(nil, first, []byte("<html></html>"))
	if previous.AssetSetSHA256 == "" {
		t.Fatal("configured source-map skip prevented the asset-set baseline")
	}
	second := first
	second.CrawlID = "run-2"
	signals, _ := ComparePage(&previous, second, []byte("<html></html>"))
	if !isFalse(signals.AssetSetChanged) || !isFalse(signals.Changed) {
		t.Fatalf("unchanged configured source-map skip signals = %#v", signals)
	}
}

func TestPageChangeComparisonIgnoresAssetMetadataOrdering(t *testing.T) {
	first := PageMetadata{
		CrawlID: "one", RegistryKey: "home", AccessProfile: "unauthenticated", BundleCaptureStatus: "complete",
		Bundles: []BundleMetadata{
			{URL: "https://example.test/a.js", SHA256: "a", FetchStatus: "archived", SourceMapStatus: "complete", SourceMaps: []SourceMapMetadata{
				{URL: "https://example.test/a.map", SHA256: "a-map", FetchStatus: "archived", ParseStatus: "parsed"},
				{URL: "https://example.test/b.map", SHA256: "b-map", FetchStatus: "archived", ParseStatus: "parsed"},
			}},
			{URL: "https://example.test/b.js", SHA256: "b", FetchStatus: "archived"},
		},
	}
	_, previous := ComparePage(nil, first, []byte("<html></html>"))
	second := first
	second.CrawlID = "two"
	second.Bundles = []BundleMetadata{first.Bundles[1], first.Bundles[0]}
	second.Bundles[1].SourceMaps = []SourceMapMetadata{first.Bundles[0].SourceMaps[1], first.Bundles[0].SourceMaps[0]}
	signals, _ := ComparePage(&previous, second, []byte("<html></html>"))
	if !isFalse(signals.AssetSetChanged) || !isFalse(signals.Changed) {
		t.Fatalf("reordered metadata reported as a change: %#v", signals)
	}
}

func TestPageStateTracksExcludedScriptReferences(t *testing.T) {
	first := PageMetadata{
		CrawlID:             "run-1",
		CrawledAt:           time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC),
		RegistryKey:         "home",
		AccessProfile:       "unauthenticated",
		BundleCaptureStatus: "complete",
		Bundles:             []BundleMetadata{{URL: "https://outside.test/first.js", FetchStatus: "excluded"}},
	}
	_, previous := ComparePage(nil, first, []byte("<html></html>"))
	if previous.AssetSetSHA256 == "" {
		t.Fatal("excluded references should not prevent a complete asset baseline")
	}
	second := first
	second.CrawlID = "run-2"
	second.Bundles = []BundleMetadata{{URL: "https://outside.test/second.js", FetchStatus: "excluded"}}
	signals, _ := ComparePage(&previous, second, []byte("<html></html>"))
	if !isTrue(signals.AssetSetChanged) {
		t.Fatalf("excluded script change signals = %#v; want asset-set change", signals)
	}
}

func TestPageChangeComparisonPreservesInlineScriptAndWhitespace(t *testing.T) {
	firstHTML := []byte("<html><script>window.value = 1;</script><body> page</body></html>")
	secondHTML := []byte("<html><script>window.value = 2;</script><body>page</body></html>")
	first := PageMetadata{
		CrawlID:             "run-1",
		CrawledAt:           time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC),
		RegistryKey:         "home",
		AccessProfile:       "unauthenticated",
		BundleCaptureStatus: "complete",
	}
	_, previous := ComparePage(nil, first, firstHTML)
	second := first
	second.CrawlID = "run-2"
	second.CrawledAt = first.CrawledAt.Add(time.Minute)
	signals, _ := ComparePage(&previous, second, secondHTML)
	if !isTrue(signals.PageContentChanged) || !isTrue(signals.Changed) {
		t.Fatalf("inline-script change signals = %#v", signals)
	}
}

func TestReadPageStateMigratesVersionTwoWithoutBundleValidators(t *testing.T) {
	root := t.TempDir()
	statePath := pageStatePath(root, "home", "unauthenticated")
	if err := os.MkdirAll(filepath.Dir(statePath), 0755); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{
		"schema_version": 2,
		"registry_key": "home",
		"access_profile": "unauthenticated",
		"last_successful_crawl_id": "run-1",
		"last_successful_at": "2026-12-07T23:00:00Z",
		"canonical_page_sha256": "page-digest",
		"identity_classification": "control",
		"asset_set_sha256": "asset-digest",
		"asset_set_crawl_id": "run-1"
	}`)
	if err := os.WriteFile(statePath, data, 0600); err != nil {
		t.Fatal(err)
	}

	state, err := ReadPageState(root, "home", "unauthenticated")
	if err != nil {
		t.Fatal(err)
	}
	if state.SchemaVersion != pageStateSchemaVersion || state.AssetSetSHA256 != "asset-digest" ||
		len(state.BundleValidators) != 0 {
		t.Fatalf("migrated page state = %#v", state)
	}
}

func isTrue(value *bool) bool {
	return value != nil && *value
}

func isFalse(value *bool) bool {
	return value != nil && !*value
}
