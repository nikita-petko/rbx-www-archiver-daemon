package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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

func TestCanonicalSourcePathNormalizesWebpackPaths(t *testing.T) {
	for _, test := range []struct {
		input, want string
	}{
		{"webpack:///./src/app.ts", "src/app.ts"},
		{"webpack:///../../src/app.ts", "src/app.ts"},
		{"Webpack:///src/app.ts", "src/app.ts"},
		{"src/app.ts", "src/app.ts"},
		{"webpack://my-project/./src/app.ts", "my-project/src/app.ts"},
		{"webpack:///./node_modules/.pnpm/@scope+package@1.2.3/node_modules/@scope/package/index.js", "node_modules/.pnpm/@scope+package@1.2.3/node_modules/@scope/package/index.js"},
		{"webpack:///../../../node_modules/@scope/pkg/index.js", "node_modules/@scope/pkg/index.js"},
	} {
		if got := canonicalSourcePath(test.input); got != test.want {
			t.Errorf("canonicalSourcePath(%q) = %q; want %q", test.input, got, test.want)
		}
	}
	if got := canonicalSourcePath("webpack:///./.git/config"); strings.HasPrefix(got, ".git/") {
		t.Errorf("source path could create a Git repository: %q", got)
	}
}

func TestWebpackSourceVariantsDeduplicateAndRetainConflicts(t *testing.T) {
	sources := []RecoveredSource{
		{Path: "webpack:///./node_modules/@scope/pkg/file.js", Content: "same", SourceMapURL: "one"},
		{Path: "webpack:///../node_modules/@scope/pkg/file.js", Content: "same", SourceMapURL: "two"},
		{Path: "node_modules/@scope/pkg/file.js", Content: "different", SourceMapURL: "three"},
	}
	for _, mode := range []SourceLayoutMode{SourceLayoutDefault, SourceLayoutSourcesOnly} {
		t.Run(string(mode), func(t *testing.T) {
			root := t.TempDir()
			tree, err := writeSourcesAt(root, "sources/current", sources, mode)
			if err != nil {
				t.Fatal(err)
			}
			if mode == SourceLayoutDefault {
				data, err := os.ReadFile(filepath.Join(tree, "metadata.json"))
				if err != nil {
					t.Fatal(err)
				}
				var metadata []RecoveredSourceMetadata
				if err := json.Unmarshal(data, &metadata); err != nil {
					t.Fatal(err)
				}
				if len(metadata) != 2 {
					t.Fatalf("source versions = %#v", metadata)
				}
				deduplicated := false
				for _, entry := range metadata {
					if entry.SourcePath != "node_modules/@scope/pkg/file.js" {
						t.Errorf("unexpected canonical path: %#v", entry)
					}
					if len(entry.OriginalPaths) == 2 && len(entry.Provenance) == 2 {
						deduplicated = true
					}
				}
				if !deduplicated {
					t.Fatalf("identical paths did not retain both origins: %#v", metadata)
				}
				return
			}
			matches, err := filepath.Glob(filepath.Join(tree, "node_modules", "@scope", "pkg", "file*.js"))
			if err != nil || len(matches) != 2 {
				t.Fatalf("source versions = %v, %v", matches, err)
			}
			contents := make(map[string]bool)
			for _, name := range matches {
				data, err := os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				contents[string(data)] = true
			}
			if !contents["same"] || !contents["different"] {
				t.Fatalf("source contents = %v", contents)
			}
		})
	}
}

func TestSourcesOnlyRetainsDistinctFilesWithoutMetadata(t *testing.T) {
	first, second := "same", "different"
	hash := func(content string) string {
		sum := sha256.Sum256([]byte(content))
		return hex.EncodeToString(sum[:])
	}
	if hash(first) > hash(second) {
		first, second = second, first
	}
	secondHash := hash(second)
	nodeHash := hash("node file")
	sources := []RecoveredSource{
		{Path: "src/shared.ts", Content: first},
		{Path: "src/shared.ts", Content: first},
		{Path: "src/shared.ts", Content: second},
		{Path: "src/shared." + secondHash[:8] + ".ts", Content: "existing name"},
		{Path: "src/node", Content: "node file"},
		{Path: "src/node/child.ts", Content: "child"},
		{Path: "metadata.json", Content: "actual source"},
	}
	want := map[string]string{
		"src/shared.ts":                         first,
		"src/shared." + secondHash[:12] + ".ts": second,
		"src/shared." + secondHash[:8] + ".ts":  "existing name",
		"src/node." + nodeHash[:8]:              "node file",
		"src/node/child.ts":                     "child",
		"metadata.json":                         "actual source",
	}
	readTree := func(sources []RecoveredSource) map[string]string {
		t.Helper()
		tree, err := writeSourcesAt(t.TempDir(), "sources/current", sources, SourceLayoutSourcesOnly)
		if err != nil {
			t.Fatal(err)
		}
		got := make(map[string]string)
		err = filepath.WalkDir(tree, func(file string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				return nil
			}
			relative, err := filepath.Rel(tree, file)
			if err != nil {
				return err
			}
			content, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			got[filepath.ToSlash(relative)] = string(content)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := readTree(sources); !reflect.DeepEqual(got, want) {
		t.Fatalf("sources-only files = %#v; want %#v", got, want)
	}
	slices.Reverse(sources)
	if got := readTree(sources); !reflect.DeepEqual(got, want) {
		t.Fatalf("source ordering changed output: %#v; want %#v", got, want)
	}
}

func TestSourcesOnlyPreservesIncompleteArtifacts(t *testing.T) {
	for _, mode := range []LayoutMode{LayoutHistorical, LayoutGit} {
		t.Run(string(mode), func(t *testing.T) {
			root := t.TempDir()
			metadata := PageMetadata{
				CrawlID: "run", RegistryKey: "page", AccessProfile: "unauthenticated",
				IdentityClassification: IdentityMisc, SourceTreeStatus: "partial",
			}
			prepared, err := PrepareLayoutRunWithSourceLayout(root, mode, metadata, []byte("<html></html>"),
				[]RecoveredSource{{Path: "src/partial.ts", Content: "partial"}}, nil, false, SourceLayoutSourcesOnly)
			if err != nil {
				t.Fatal(err)
			}
			if err := prepared.Publish(); err != nil {
				t.Fatal(err)
			}
			if err := prepared.Finish(true); err != nil {
				t.Fatal(err)
			}
			tree := filepath.Join(root, filepath.FromSlash(prepared.Metadata.SourceTreePath))
			if content, err := os.ReadFile(filepath.Join(tree, "src", "partial.ts")); err != nil || string(content) != "partial" {
				t.Fatalf("partial source = %q, %v", content, err)
			}
			if _, err := os.Stat(filepath.Join(tree, "metadata.json")); !os.IsNotExist(err) {
				t.Fatalf("partial source tree contains metadata: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, "sources")); !os.IsNotExist(err) {
				t.Fatalf("incomplete crawl updated combined source tree: %v", err)
			}
		})
	}
}

func TestGitSourcesOnlyReusesUnchangedCombinedTree(t *testing.T) {
	for _, tt := range []struct {
		name      string
		change    bool
		extra     bool
		wantReuse bool
	}{
		{name: "unchanged", wantReuse: true},
		{name: "changed source", change: true},
		{name: "extra file", extra: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			sourcePath := filepath.Join("sources", "current")
			sources := []RecoveredSource{{Path: "src/a.ts", Content: "source"}}
			existing, err := writeSourcesAt(root, sourcePath, sources, SourceLayoutSourcesOnly)
			if err != nil {
				t.Fatal(err)
			}
			if tt.change {
				sources[0].Content = "changed"
			}
			if tt.extra {
				if err := os.WriteFile(filepath.Join(existing, "extra.ts"), []byte("extra"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			metadata := PageMetadata{
				CrawlID: "run", RegistryKey: "page", AccessProfile: "unauthenticated",
				IdentityClassification: IdentityMisc, SourceTreeStatus: "complete",
			}
			prepared, err := PrepareLayoutRunWithSourceLayout(root, LayoutGit, metadata, []byte("<html></html>"),
				sources, nil, true, SourceLayoutSourcesOnly)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := prepared.Finish(false); err != nil {
					t.Fatal(err)
				}
			}()
			foundMove := false
			for _, target := range prepared.Paths() {
				if target == existing {
					foundMove = true
				}
			}
			if foundMove == tt.wantReuse {
				t.Fatalf("source tree in publication paths = %t; want reuse %t", foundMove, tt.wantReuse)
			}
			if tt.wantReuse {
				if prepared.sourceStaging != existing {
					t.Fatalf("reused source tree = %q; want %q", prepared.sourceStaging, existing)
				}
				foundCheck := false
				for _, path := range prepared.CheckPaths() {
					if path == existing {
						foundCheck = true
					}
				}
				if !foundCheck {
					t.Fatal("reused source tree must still be checked for uncommitted changes")
				}
			}
		})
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
