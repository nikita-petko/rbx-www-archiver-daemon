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
