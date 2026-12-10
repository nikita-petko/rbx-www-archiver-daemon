package archive

import (
	"crypto/sha256"
	"encoding/hex"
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

func TestPageChangeComparisonIgnoresMachineIDButTracksServerRenderedData(t *testing.T) {
	firstHTML := []byte(`<html><head><meta name="machine-id" content="machine-a"></head><!-- MachineID: machine-a --><body data-machine-id="machine-a"><script>window.Roblox = { MachineId: "machine-a" };</script><span class="views">1,234 visits</span></body></html>`)
	secondHTML := []byte(`<html><head><meta name="machine-id" content="machine-b"></head><!-- MachineID: machine-b --><body data-machine-id="machine-b"><script>window.Roblox = { MachineId: "machine-b" };</script><span class="views">1,234 visits</span></body></html>`)
	first := PageMetadata{
		CrawlID:             "run-1",
		RegistryKey:         "home",
		AccessProfile:       "unauthenticated",
		BundleCaptureStatus: "complete",
	}
	_, previous := ComparePage(nil, first, firstHTML)
	second := first
	second.CrawlID = "run-2"
	signals, _ := ComparePage(&previous, second, secondHTML)
	if !isFalse(signals.PageContentChanged) || !isFalse(signals.Changed) {
		t.Fatalf("machine-ID-only change signals = %#v", signals)
	}

	second.CrawlID = "run-3"
	updatedViewsHTML := []byte(`<html><head><meta name="machine-id" content="machine-c"></head><!-- MachineID: machine-c --><body data-machine-id="machine-c"><script>window.Roblox = { MachineId: "machine-c" };</script><span class="views">1,235 visits</span></body></html>`)
	signals, _ = ComparePage(&previous, second, updatedViewsHTML)
	if !isTrue(signals.PageContentChanged) || !isTrue(signals.Changed) {
		t.Fatalf("server-rendered view-count change signals = %#v", signals)
	}
}

func TestPageChangeComparisonIgnoresScriptAndStylesheetOrder(t *testing.T) {
	firstHTML := []byte(`<html><head><link rel="stylesheet" href="/a.css"><link rel="stylesheet" href="/b.css"><style>.a{color:red}</style><style>.b{color:blue}</style><script src="/a.js"></script><script>window.inline = "kept";</script><script src="/b.js"></script></head></html>`)
	reorderedHTML := []byte(`<html><head><link rel="stylesheet" href="/b.css"><link rel="stylesheet" href="/a.css"><style>.b{color:blue}</style><style>.a{color:red}</style><script src="/b.js"></script><script>window.inline = "kept";</script><script src="/a.js"></script></head></html>`)
	first := PageMetadata{
		CrawlID:             "run-1",
		RegistryKey:         "home",
		AccessProfile:       "unauthenticated",
		BundleCaptureStatus: "complete",
	}
	_, previous := ComparePage(nil, first, firstHTML)

	second := first
	second.CrawlID = "run-2"
	signals, _ := ComparePage(&previous, second, reorderedHTML)
	if !isFalse(signals.PageContentChanged) || !isFalse(signals.Changed) {
		t.Fatalf("script/stylesheet order change signals = %#v", signals)
	}

	changedScript := []byte(`<html><head><link rel="stylesheet" href="/b.css"><link rel="stylesheet" href="/a.css"><style>.b{color:blue}</style><style>.a{color:red}</style><script src="/b.js"></script><script>window.inline = "changed";</script><script src="/a.js"></script></head></html>`)
	second.CrawlID = "run-3"
	signals, _ = ComparePage(&previous, second, changedScript)
	if !isTrue(signals.PageContentChanged) || !isTrue(signals.Changed) {
		t.Fatalf("inline script content change signals = %#v", signals)
	}

	changedStylesheet := []byte(`<html><head><link rel="stylesheet" href="/b.css"><link rel="stylesheet" href="/a.css"><style>.b{color:green}</style><style>.a{color:red}</style><script src="/b.js"></script><script>window.inline = "kept";</script><script src="/a.js"></script></head></html>`)
	second.CrawlID = "run-4"
	signals, _ = ComparePage(&previous, second, changedStylesheet)
	if !isTrue(signals.PageContentChanged) || !isTrue(signals.Changed) {
		t.Fatalf("stylesheet content change signals = %#v", signals)
	}
}

func TestBundleLinksOnlyChangeDetectionIgnoresOtherPageChanges(t *testing.T) {
	first := PageMetadata{
		CrawlID:                  "run-1",
		RegistryKey:              "home",
		AccessProfile:            "unauthenticated",
		IdentityClassification:   IdentityControl,
		ObservedInternalPageName: "Home",
		ChangeDetectionMode:      ChangeDetectionModeBundleLinksOnly,
		BundleReferences: []BundleReference{
			{URL: "https://assets.test/a.js", AssetType: "javascript", PolicyStatus: "allowed"},
			{URL: "https://assets.test/a.css", AssetType: "css", PolicyStatus: "allowed"},
			{URL: "https://outside.test/ignored.js", AssetType: "javascript", PolicyStatus: "excluded"},
			{URL: "https://assets.test/image.png", AssetType: "image", PolicyStatus: "allowed"},
		},
	}
	_, previous := ComparePage(nil, first, []byte("<html>first page content</html>"))
	if previous.BundleLinksSHA256 == "" || previous.ChangeDetectionMode != ChangeDetectionModeBundleLinksOnly {
		t.Fatalf("bundle-link baseline = %#v", previous)
	}

	second := first
	second.CrawlID = "run-2"
	second.IdentityClassification = IdentityVariant
	second.ObservedInternalPageName = "HomeRedesign"
	second.BundleReferences = []BundleReference{
		{URL: "https://assets.test/a.css", AssetType: "css", PolicyStatus: "allowed"},
		{URL: "https://outside.test/different.js", AssetType: "javascript", PolicyStatus: "excluded"},
		{URL: "https://assets.test/a.js", AssetType: "javascript", PolicyStatus: "allowed"},
		{URL: "https://assets.test/other-image.png", AssetType: "image", PolicyStatus: "allowed"},
	}
	signals, _ := ComparePage(&previous, second, []byte("<html>changed page content</html>"))
	if !isFalse(signals.BundleLinksChanged) || !isFalse(signals.Changed) ||
		!isTrue(signals.IdentityChanged) || signals.PageContentChanged != nil {
		t.Fatalf("non-link change signals = %#v", signals)
	}

	second.CrawlID = "run-3"
	second.BundleReferences[0].URL = "https://assets.test/updated.css"
	signals, _ = ComparePage(&previous, second, []byte("<html>changed page content</html>"))
	if !isTrue(signals.BundleLinksChanged) || !isTrue(signals.Changed) {
		t.Fatalf("bundle-link change signals = %#v", signals)
	}
}

func TestBundleLinksOnlyChangeDetectionDoesNotSkipIncompleteOrChangedPolicy(t *testing.T) {
	metadata := PageMetadata{
		CrawlID: "run-1", RegistryKey: "home", AccessProfile: "unauthenticated",
		ChangeDetectionMode: ChangeDetectionModeBundleLinksOnly,
		BundleReferences: []BundleReference{{
			URL: "https://assets.test/app.js", AssetType: "javascript", PolicyStatus: "allowed",
		}},
	}
	_, previous := ComparePage(nil, metadata, []byte("<html>first</html>"))

	next := metadata
	next.CrawlID = "run-2"
	next.BundleDiscoveryTruncated = true
	signals, _ := ComparePage(&previous, next, []byte("<html>same links</html>"))
	if signals.BundleLinksChanged != nil || signals.Changed != nil {
		t.Fatalf("truncated discovery produced comparable signals: %#v", signals)
	}

	next.BundleDiscoveryTruncated = false
	next.ChangeDetectionMode = ChangeDetectionModePageContent
	signals, _ = ComparePage(&previous, next, []byte("<html>same page</html>"))
	if signals.Changed != nil {
		t.Fatalf("mode transition should be incomparable: %#v", signals)
	}
}

func TestPageChangeComparisonMarksNormalizationPolicyTransitionUnknown(t *testing.T) {
	firstHTML := []byte(`<html><body data-machine-id="machine-a"><span>1,234 visits</span></body></html>`)
	secondHTML := []byte(`<html><body data-machine-id="machine-b"><span>1,234 visits</span></body></html>`)
	first := PageMetadata{
		CrawlID:             "run-1",
		RegistryKey:         "home",
		AccessProfile:       "unauthenticated",
		BundleCaptureStatus: "complete",
	}
	_, previous := ComparePage(nil, first, firstHTML)
	rawDigest := sha256.Sum256(firstHTML)
	previous.CanonicalPageSHA256 = hex.EncodeToString(rawDigest[:])
	previous.NormalizationPolicyVersion = "raw-v1"

	second := first
	second.CrawlID = "run-2"
	signals, current := ComparePage(&previous, second, secondHTML)
	if signals.PageContentChanged != nil || signals.Changed != nil {
		t.Fatalf("normalization-policy transition was reported as comparable: %#v", signals)
	}
	if current.NormalizationPolicyVersion != pageNormalizationPolicyVersion {
		t.Fatalf("current normalization policy = %q; want %q", current.NormalizationPolicyVersion, pageNormalizationPolicyVersion)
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
		state.NormalizationPolicyVersion != "raw-v1" || len(state.BundleValidators) != 0 {
		t.Fatalf("migrated page state = %#v", state)
	}
}

func isTrue(value *bool) bool {
	return value != nil && *value
}

func isFalse(value *bool) bool {
	return value != nil && !*value
}
