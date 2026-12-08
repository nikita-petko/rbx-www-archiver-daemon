package archive

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteSourcesDeduplicatesIdenticalContentAndRetainsConflicts(t *testing.T) {
	root := t.TempDir()
	treePath, err := WriteSources(root, "home", "unauthenticated", "run-1", []RecoveredSource{
		{Path: "src/shared.ts", Content: "same", SourceMapURL: "https://www.roblox.com/one.map", BundleURL: "https://www.roblox.com/one.js"},
		{Path: "src/shared.ts", Content: "same", SourceMapURL: "https://www.roblox.com/two.map", BundleURL: "https://www.roblox.com/two.js"},
		{Path: "src/shared.ts", Content: "different", SourceMapURL: "https://www.roblox.com/three.map", BundleURL: "https://www.roblox.com/three.js"},
	})
	if err != nil {
		t.Fatal(err)
	}

	var metadata []RecoveredSourceMetadata
	metadataBytes, err := os.ReadFile(filepath.Join(treePath, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
		t.Fatal(err)
	}
	if len(metadata) != 2 {
		t.Fatalf("recovered source metadata entries = %d; want two content versions", len(metadata))
	}
	for _, entry := range metadata {
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(entry.ArchivePath)))
		if err != nil {
			t.Fatal(err)
		}
		if entry.SourcePath != "src/shared.ts" {
			t.Errorf("source path = %q; want src/shared.ts", entry.SourcePath)
		}
		if len(entry.Provenance) == 0 {
			t.Errorf("source metadata has no provenance: %#v", entry)
		}
		if string(content) == "same" && len(entry.Provenance) != 2 {
			t.Errorf("identical source provenance = %#v; want both maps", entry.Provenance)
		}
		if string(content) != "same" && string(content) != "different" {
			t.Errorf("unexpected archived content %q", content)
		}
	}
}

func TestCombinedSourcesIncludesOtherLatestContributionsAndLegacySnapshots(t *testing.T) {
	root := t.TempDir()
	state := testPageState("run-1")
	state.RegistryKey = "legacy"
	state.ObservedInternalPageName = "Home"
	source := RecoveredSource{Path: "src/legacy.ts", Content: "legacy", SourceMapURL: "https://example.com/a.map", BundleURL: "https://example.com/a.js"}
	tree, err := WriteSources(root, state.RegistryKey, state.AccessProfile, state.LastSuccessfulCrawlID, []RecoveredSource{source})
	if err != nil {
		t.Fatal(err)
	}
	treeRel, err := filepath.Rel(root, tree)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WritePage(root, PageMetadata{
		CrawlID: state.LastSuccessfulCrawlID, RegistryKey: state.RegistryKey,
		AccessProfile: state.AccessProfile, ObservedInternalPageName: "Home",
		IdentityClassification: IdentityControl, SourceTreeStatus: "complete", SourceTreePath: filepath.ToSlash(treeRel),
	}, []byte("<html></html>")); err != nil {
		t.Fatal(err)
	}
	if err := WritePageState(root, state); err != nil {
		t.Fatal(err)
	}
	current := PageMetadata{RegistryKey: "other", AccessProfile: state.AccessProfile}
	combined, err := combinedSources(root, current, []RecoveredSource{{Path: "src/new.ts", Content: "new"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(combined) != 2 || combined[0].RegistryKey != "other" || combined[1].RegistryKey != "legacy" ||
		combined[1].Path != "src/legacy.ts" || combined[1].Content != "legacy" {
		t.Fatalf("combined sources = %#v", combined)
	}
	contribution := sourceContributionPath(root, "legacy", state.AccessProfile)
	if err := os.MkdirAll(filepath.Dir(contribution), 0755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(sourceContribution{
		CrawlID: state.LastSuccessfulCrawlID, RegistryKey: state.RegistryKey,
		AccessProfile: state.AccessProfile, Sources: []RecoveredSource{{Path: "src/replacement.ts", Content: "replacement"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(contribution, data, 0644); err != nil {
		t.Fatal(err)
	}
	combined, err = combinedSources(root, current, nil)
	if err != nil || len(combined) != 1 || combined[0].Path != "src/replacement.ts" {
		t.Fatalf("combined latest contribution = %#v, %v", combined, err)
	}
	combined, err = combinedSources(root, PageMetadata{RegistryKey: "legacy", AccessProfile: state.AccessProfile}, nil)
	if err != nil || len(combined) != 0 {
		t.Fatalf("empty current contribution should replace the old one: %#v, %v", combined, err)
	}
	data, err = json.Marshal(sourceContribution{CrawlID: "different", RegistryKey: state.RegistryKey, AccessProfile: state.AccessProfile})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(contribution, data, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := combinedSources(root, current, nil); err == nil {
		t.Fatal("mismatched contribution was silently used")
	}
}
