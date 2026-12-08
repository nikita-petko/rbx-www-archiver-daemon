package archive

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWritePagePreservesRawHTMLAndMetadata(t *testing.T) {
	root := t.TempDir()
	rawHTML := []byte("<html><head></head><body>exact bytes</body></html>")
	metadata := PageMetadata{
		CrawlID:                    "20261207T230000Z",
		CrawledAt:                  time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC),
		RegistryKey:                "home",
		AccessProfile:              "unauthenticated",
		RequestedURL:               "https://www.roblox.com/",
		FinalURL:                   "https://www.roblox.com/",
		ExpectedControlPageName:    "Home",
		ObservedInternalPageName:   "Home",
		IdentityClassification:     IdentityControl,
		ResponseStatus:             200,
		NormalizationPolicyVersion: "raw-v1",
	}

	snapshotPath, err := WritePage(root, metadata, rawHTML)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snapshotPath, filepath.Join("pages", "home", "unauthenticated", "Home", metadata.CrawlID)) {
		t.Fatalf("snapshot path = %q; does not follow registry/profile/page/run layout", snapshotPath)
	}

	gotHTML, err := os.ReadFile(filepath.Join(snapshotPath, "page.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotHTML) != string(rawHTML) {
		t.Fatalf("page.html = %q; want exact raw HTML %q", gotHTML, rawHTML)
	}

	metadataBytes, err := os.ReadFile(filepath.Join(snapshotPath, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got PageMetadata
	if err := json.Unmarshal(metadataBytes, &got); err != nil {
		t.Fatal(err)
	}
	if got.SchemaVersion != pageMetadataSchemaVersion || got.RawHTMLSHA256 == "" ||
		got.CanonicalPageSHA256 != got.RawHTMLSHA256 ||
		got.NormalizationPolicyVersion != pageNormalizationPolicyVersion {
		t.Fatalf("unexpected digest/schema metadata: %#v", got)
	}

	if _, err := WritePage(root, metadata, rawHTML); err == nil {
		t.Fatal("WritePage() allowed a snapshot to be overwritten")
	}
}

func TestWriteMiscPageUsesMiscArchiveDirectory(t *testing.T) {
	root := t.TempDir()
	metadata := PageMetadata{
		CrawlID:                "run-1",
		RegistryKey:            "legacy-home",
		AccessProfile:          "unauthenticated",
		RequestedURL:           "https://www.roblox.com/",
		FinalURL:               "https://www.roblox.com/",
		IdentityClassification: IdentityMisc,
		ResponseStatus:         200,
	}

	path, err := WritePage(root, metadata, []byte("<html></html>"))
	if err != nil {
		t.Fatal(err)
	}
	wantSuffix := filepath.Join("pages", "legacy-home", "unauthenticated", "misc", "run-1")
	if !strings.HasSuffix(path, wantSuffix) {
		t.Fatalf("misc path = %q; want suffix %q", path, wantSuffix)
	}
}

func TestSafeSegmentAvoidsPathTraversalAndSanitizationCollisions(t *testing.T) {
	for _, value := range []string{"../control", "a/b", "a?b", strings.Repeat("x", 100)} {
		got := safeSegment(value)
		if got == "." || got == ".." || strings.ContainsAny(got, `/\`) {
			t.Errorf("safeSegment(%q) = %q; unsafe path segment", value, got)
		}
	}
	if safeSegment("a/b") == safeSegment("a?b") {
		t.Fatal("distinct unsafe names should not collapse to the same segment")
	}
}
