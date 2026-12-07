package archive

import (
	"testing"
	"time"
)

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

func isTrue(value *bool) bool {
	return value != nil && *value
}

func isFalse(value *bool) bool {
	return value != nil && !*value
}
