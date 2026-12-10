package crawler

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/archive"
	crawlerhttp "github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/http"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/registry"
)

type testRoundTripper func(*http.Request) (*http.Response, error)

func (f testRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func testPageDefinitions(pages []registry.Page) []registry.PageDefinition {
	definitions := make([]registry.PageDefinition, 0, len(pages))
	for _, page := range pages {
		definitions = append(definitions, registry.PageDefinition{
			Key: page.Key, URL: page.URL, Profiles: []string{page.AccessProfile},
			ExpectedStatusCode:      page.ExpectedStatusCode,
			ExpectedControlPageName: page.ExpectedControlPageName, Locale: page.Locale,
			Enabled: page.Enabled, ArchiveMiscAssets: page.ArchiveMiscAssets, Note: page.Note,
		})
	}
	return definitions
}

func findBundleByURL(bundles []archive.BundleMetadata, targetURL string) (archive.BundleMetadata, bool) {
	for _, bundle := range bundles {
		if bundle.URL == targetURL {
			return bundle, true
		}
	}
	return archive.BundleMetadata{}, false
}

func testRegistry(t *testing.T, pageURL, profile, expectedName string, archiveMiscAssets bool) (*registry.Registry, registry.Page) {
	t.Helper()
	parsed, err := url.Parse(pageURL)
	if err != nil {
		t.Fatal(err)
	}
	page := registry.Page{
		Key:               "test-page",
		URL:               pageURL,
		AccessProfile:     profile,
		ArchiveMiscAssets: archiveMiscAssets,
	}
	definition := registry.Definition{
		AllowedPageDomains:  []string{parsed.Hostname()},
		AllowedAssetDomains: []string{parsed.Hostname()},
		Pages:               testPageDefinitions([]registry.Page{page}),
	}
	var pageNames registry.PageNameMap
	if expectedName != "" {
		pageNames.Entries = []registry.PageNameEntry{{
			URL:                     pageURL,
			Profiles:                []string{profile},
			ExpectedControlPageName: expectedName,
		}}
	}
	site, err := registry.New(definition, pageNames)
	if err != nil {
		t.Fatal(err)
	}
	return site, page
}

func TestSelectCrawlPages(t *testing.T) {
	site, err := registry.Load("../../config/page-registry.json", "../../config/path-page-names.json")
	if err != nil {
		t.Fatal(err)
	}
	allUnauth, err := site.SelectPages(nil, []string{registry.Unauthenticated})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, keys, profiles, cookie string
		valid                        bool
		wantCount                    int
		wantWarning, wantError       bool
		wantChecks                   int
	}{
		{"default without cookie", "login, landing", "", "", false, 2, false, false, 0},
		{"default with cookie", "login,landing", "", "secret", true, 3, false, false, 1},
		{"default with invalid cookie", "login,landing", "", "secret", false, 2, true, false, 1},
		{"both invalid", "login,home", "authenticated,unauthenticated", "secret", false, 1, true, false, 1},
		{"both missing", "login", "authenticated,unauthenticated", "", false, 1, true, false, 1},
		{"authenticated invalid", "login", "authenticated", "secret", false, 0, false, true, 1},
		{"authenticated missing", "home", "authenticated", "", false, 0, false, true, 1},
		{"authenticated valid", "home,login", "authenticated", "secret", true, 2, false, false, 1},
		{"all unauthenticated", "", "unauthenticated", "", false, len(allUnauth), false, false, 0},
		{"duplicate keys", "login,login", "unauthenticated,unauthenticated", "", false, 1, false, false, 0},
		{"unknown key", "missing", "unauthenticated", "", false, 0, false, true, 0},
		{"wrong profile", "home", "unauthenticated", "", false, 0, false, true, 0},
		{"invalid profile", "login", "unknown", "", false, 0, false, true, 0},
		{"empty list member", "login,", "unauthenticated", "", false, 0, false, true, 0},
		{"no fallback targets", "home", "authenticated,unauthenticated", "", false, 0, false, true, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			checks := 0
			pages, warning, err := selectCrawlPages(context.Background(), site, test.keys, test.profiles, test.cookie, func(_ context.Context, cookie string) error {
				checks++
				if cookie != test.cookie {
					t.Fatal("authentication validator received unexpected cookie")
				}
				if !test.valid {
					return fmt.Errorf("authentication unavailable")
				}
				return nil
			})
			if (err != nil) != test.wantError || len(pages) != test.wantCount ||
				(warning != "") != test.wantWarning || checks != test.wantChecks {
				t.Fatalf("selection: pages=%d warning=%q err=%v checks=%d", len(pages), warning, err, checks)
			}
			if test.wantWarning {
				for _, page := range pages {
					if page.AccessProfile != registry.Unauthenticated {
						t.Fatalf("authenticated page included after failed validation: %#v", page)
					}
				}
			}
		})
	}
}

func TestValidateAuthentication(t *testing.T) {
	for _, test := range []struct {
		name, cookie, body string
		status             int
		wantError          bool
		wantRequests       int
	}{
		{"valid", "secret", `{"id":123,"name":"test"}`, http.StatusOK, false, 1},
		{"missing", "", "", 0, true, 0},
		{"invalid characters", "secret\r\nbad", "", 0, true, 0},
		{"unauthorized", "secret", `{}`, http.StatusUnauthorized, true, 1},
		{"invalid response", "secret", `{"id":0}`, http.StatusOK, true, 1},
		{"redirect rejected", "secret", "", http.StatusFound, true, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			previous := crawlerhttp.Client().HTTPClient.Transport
			requests := 0
			crawlerhttp.Client().HTTPClient.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
				requests++
				if request.URL.String() != authenticatedUserURL || request.Header.Get("Cookie") != ".ROBLOSECURITY="+test.cookie {
					t.Error("authentication request used an unexpected endpoint or cookie")
				}
				return &http.Response{
					StatusCode: test.status, Request: request,
					Header: http.Header{"Location": []string{"https://example.invalid/"}},
					Body:   io.NopCloser(strings.NewReader(test.body)),
				}, nil
			})
			defer func() { crawlerhttp.Client().HTTPClient.Transport = previous }()
			err := ValidateAuthentication(context.Background(), test.cookie)
			if (err != nil) != test.wantError || requests != test.wantRequests {
				t.Fatalf("validation error=%v requests=%d", err, requests)
			}
			if err != nil && test.cookie != "" && strings.Contains(err.Error(), test.cookie) {
				t.Fatal("validation error exposed the cookie")
			}
		})
	}
}

func TestVerbosePageRunLogging(t *testing.T) {
	command := exec.Command(os.Args[0], "-test.run=^TestVerbosePageRunLoggingHelper$", "-logtostderr=true", "-v=52")
	command.Env = append(os.Environ(), "ARCHIVER_VERBOSE_PAGE_TEST=1")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("verbose page-run helper: %v: %s", err, output)
	}
	logs := string(output)
	for _, expected := range []string{"Crawl batch started", "Page run started", "Page response", "Page parsed", "Asset result", "Source map result", "Capture finished", "Page run failed"} {
		if !strings.Contains(logs, expected) {
			t.Errorf("missing %q in logs: %s", expected, logs)
		}
	}
	if strings.Contains(logs, "query-secret") {
		t.Error("verbose page-run logs exposed a URL query")
	}
}

func TestCrawlSummaryLogging(t *testing.T) {
	const script = "//# sourceMappingURL=/app.js.map?token=query-secret\n"
	const sourceMap = `{"version":3,"sources":["app.js"],"sourcesContent":["hello"]}`
	for _, test := range []struct {
		name                string
		want                []string
		responses, failures int
	}{
		{"success", []string{
			"Result:       success", "2 selected | 2 started | 2 succeeded | 0 failed | 0 canceled | 0 not started",
			`Page response: "test-page" (profile="unauthenticated"; HTTP 200)`,
			`Page response: "second" (profile="unauthenticated"; HTTP 200)`,
			"Snapshots:    2 published | 0 incomplete", "Changes:      2 initial",
			"Bundles:      2 references | 2 observed | 2 available",
			"Source maps:  2 observed | 2 parsed | 0 skipped | 0 unparsed | 2 source observations",
			fmt.Sprintf("Asset I/O:    2 fetches | %d B read", len(script)+len(sourceMap)),
			"batch cache hits", "batch in-flight joins",
			fmt.Sprintf("Page budgets: 4 requests | %d B accounted", 2*(len(script)+len(sourceMap))),
			fmt.Sprintf("bundles %d B | maps %d B | sources 10 B", 2*len(script), 2*len(sourceMap)),
			"Source trees: 2 built | 0 reused (complete captures prepared)",
			"Timing:", "publication wait", "Git checks", "source comparison", "commit/state", "sum of page durations",
		}, 2, 0},
		{"failure", []string{"Result:       failed", "2 selected | 2 started | 0 succeeded | 2 failed | 0 canceled | 0 not started", `Page response: "test-page" (profile="unauthenticated"; HTTP 200)`, `Page response: "second" (profile="unauthenticated"; HTTP 403)`, "1 2xx | 0 3xx | 1 4xx", "Snapshots:    1 published | 1 incomplete", "Source maps:  1 observed | 0 parsed | 0 skipped | 1 unparsed"}, 2, 0},
		{"canceled", []string{"Result:       canceled", "2 selected | 1 started | 0 succeeded | 0 failed | 1 canceled | 1 not started", `Page request failed: "test-page" (profile="unauthenticated"; no HTTP response)`}, 0, 1},
		{"single", []string{"Result:       success", "1 selected | 1 started | 1 succeeded | 0 failed | 0 canceled | 0 not started", "Asset I/O:    2 fetches"}, 1, 0},
		{"failure-record", []string{
			"Result:       failed", "1 selected | 1 started | 0 succeeded | 1 failed",
			`Page response: "test-page" (profile="unauthenticated"; HTTP 403)`, "1 failure record write failures",
		}, 1, 0},
		{"invalid-layout", []string{"Result:       failed | layout: invalid", "1 selected | 1 started | 0 succeeded | 1 failed", "Asset I/O:    0 fetches"}, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			command := exec.Command(os.Args[0], "-test.run=^TestCrawlSummaryLoggingHelper$", "-logtostderr=true")
			command.Env = append(os.Environ(), "ARCHIVER_SUMMARY_TEST="+test.name)
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("summary helper: %v: %s", err, output)
			}
			logs := string(output)
			if strings.Count(logs, "Crawl summary\n") != 1 {
				t.Errorf("expected exactly one summary: %s", logs)
			}
			if strings.Count(logs, "Page response:") != test.responses || strings.Count(logs, "Page request failed:") != test.failures {
				t.Errorf("unexpected page response logs: %s", logs)
			}
			for _, expected := range test.want {
				if !strings.Contains(logs, expected) {
					t.Errorf("missing %q in logs: %s", expected, logs)
				}
			}
			if strings.Contains(logs, "query-secret") {
				t.Errorf("summary exposed a URL query: %s", logs)
			}
			if strings.Contains(logs, "\x1b") {
				t.Errorf("progress escaped into redirected logs: %q", logs)
			}
		})
	}
}

func TestSharedBundleContentCacheReadsArchiveOnce(t *testing.T) {
	root := t.TempDir()
	bundlePath := filepath.Join(root, "bundles", "app", "page", "run", "bundle.js")
	content := []byte("window.cached = true;")
	if err := os.MkdirAll(filepath.Dir(bundlePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundlePath, content, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	state := archive.BundleValidatorState{
		SHA256:      hex.EncodeToString(sum[:]),
		ArchivePath: "bundles/app/page/run/bundle.js",
	}
	shared := newSharedAssetFetches()
	for i := 0; i < 10; i++ {
		got, err := shared.readBundle(root, state, int64(len(content)+1))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(content) {
			t.Fatalf("cached bundle = %q", got)
		}
	}
	if shared.bundleBytes != int64(len(content)) {
		t.Fatalf("cached bundle bytes = %d; want %d", shared.bundleBytes, len(content))
	}
	if shared.cacheHits != 9 {
		t.Fatalf("cache hits = %d; want 9", shared.cacheHits)
	}
}

func TestSharedAssetCacheRetainsMemoryWithinBudgetAcrossPages(t *testing.T) {
	memory := &assetMemoryBudget{maxBytes: 10, changed: make(chan struct{})}
	shared := newSharedAssetFetches()
	shared.memory = memory
	memory.evict = shared.evictCached
	firstPage := &assetCaptureBudget{memory: memory}
	if !memory.reserve(context.Background(), 5, 0, firstPage) {
		t.Fatal("initial asset reservation failed")
	}
	key := assetFlightKey{url: "https://cdn.example/shared.js", responseLimit: 10}
	calls := 0
	fetch := func() assetFlightResult {
		calls++
		return assetFlightResult{
			resource:  fetchedResource{Status: "archived", Content: []byte("data")},
			bytesRead: 4,
		}
	}
	result := shared.fetchWithBudget(context.Background(), key, firstPage, fetch)
	if result.fromCache || calls != 1 {
		t.Fatalf("initial fetch result = %#v; calls = %d", result, calls)
	}
	firstPage.memoryBytes = int64(len(result.resource.Content))
	memory.commit(5, firstPage.memoryBytes)
	shared.releasePageMemory(firstPage, firstPage.memoryBytes)
	if memory.used != 4 || memory.cacheBytes != 4 {
		t.Fatalf("cached memory accounting = used %d, cache %d; want 4, 4", memory.used, memory.cacheBytes)
	}

	secondPage := &assetCaptureBudget{memory: memory}
	if !memory.reserve(context.Background(), 5, 0, secondPage) {
		t.Fatal("second-page reservation failed")
	}
	result = shared.fetchWithBudget(context.Background(), key, secondPage, fetch)
	if !result.fromCache || calls != 1 {
		t.Fatalf("cache result = %#v; fetch calls = %d", result, calls)
	}
	memory.commit(5, 0)
	if secondPage.memoryBytes != 4 || memory.used != 4 || memory.cacheBytes != 0 {
		t.Fatalf("claimed cache accounting = page %d, used %d, cache %d", secondPage.memoryBytes, memory.used, memory.cacheBytes)
	}
	shared.releasePageMemory(secondPage, secondPage.memoryBytes)
	if memory.used != 4 || memory.cacheBytes != 4 {
		t.Fatalf("released cache accounting = used %d, cache %d; want 4, 4", memory.used, memory.cacheBytes)
	}

	memory.maxBytes = 4
	thirdPage := &assetCaptureBudget{memory: memory}
	if !memory.reserve(context.Background(), 1, 0, thirdPage) {
		t.Fatal("reservation did not evict cached content to fit")
	}
	if memory.used != 0 || memory.cacheBytes != 0 || len(shared.cached) != 0 {
		t.Fatalf("eviction left cached memory: used %d, cache %d, entries %d", memory.used, memory.cacheBytes, len(shared.cached))
	}
	memory.commit(1, 1)
	memory.release(1, thirdPage)
}

func TestRunPagesReusesSharedAssetsWithCommittedMemoryLimit(t *testing.T) {
	var bundleRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/":
			_, _ = io.WriteString(w, `<html><head><meta name="page-meta" data-internal-page-name="Home"><script src="/shared.js"></script></head></html>`)
		case "/shared.js":
			bundleRequests.Add(1)
			_, _ = io.WriteString(w, "window.shared = true;")
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()
	site, first := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	first.Key = "home"
	second := first
	second.Key = "login"
	options := RunOptions{
		BatchMode:    true,
		LayoutMode:   archive.LayoutGit,
		SourceLayout: archive.SourceLayoutSourcesOnly,
		Limits: CrawlLimits{
			MaxAssetsPerRun: 10, MaxBundleReferencesPerPage: 10,
			MaxAssetResponseBytes: 32 << 20, MaxAssetRunBytes: 1 << 20,
			MaxAssetConcurrency: 2, MaxCommittedMemoryBytes: 1 << 20,
		},
	}
	if err := RunPagesWithOptions(context.Background(), site, []registry.Page{first, second}, t.TempDir(), options, 2); err != nil {
		t.Fatal(err)
	}
	if requests := bundleRequests.Load(); requests != 1 {
		t.Fatalf("shared bundle requests = %d; want one with memory-bounded caching", requests)
	}
}

func TestFormatSummaryBytes(t *testing.T) {
	for _, test := range []struct {
		bytes int64
		want  string
	}{
		{0, "0 B"},
		{1023, "1023 B"},
		{1024, "1.0 KiB (1024 B)"},
		{1536, "1.5 KiB (1536 B)"},
		{1 << 20, "1.0 MiB (1048576 B)"},
		{1 << 40, "1.0 TiB (1099511627776 B)"},
	} {
		if got := formatBytes(test.bytes); got != test.want {
			t.Errorf("formatBytes(%d) = %q, want %q", test.bytes, got, test.want)
		}
	}
}

func TestProgressLineUsesPageCompletionAndDynamicCounts(t *testing.T) {
	line := progressLine(200, 50, 4, 2, 1, 1, 5, 9, 2, 4, 2, 1, 7, 2, 3, 4, 100, "H1.0G B2.0M/4.0M", 5*time.Second)
	for _, expected := range []string{"[#####-----] ~50%", "pages 2/4 active 1 fail 1", "bundles 5/9 maps 2/4", "wait 2 publish 1", "fetch 7 active 2 cache 3+4", "100 B", "mem H1.0G B2.0M/4.0M", "5s"} {
		if !strings.Contains(line, expected) {
			t.Errorf("progress %q missing %q", line, expected)
		}
	}
	if got := progressLine(20, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, "H1.0G B0B", 0); len(got) > 19 {
		t.Errorf("progress overflows terminal: %q", got)
	}
	compact := progressLine(80, 50, 54, 2, 1, 8, 400, 2000, 100, 500, 7, 1, 7, 2, 3, 4, 100, "H1.0G B2.0M/4.0M", 5*time.Second)
	if !strings.Contains(compact, "w7 p1") || !strings.Contains(compact, "B400/2000 M100/500") {
		t.Errorf("compact progress missing work or publication status: %q", compact)
	}
	if !strings.Contains(compact, "H1.0G B2.0M/4.0M") {
		t.Errorf("compact progress missing memory: %q", compact)
	}
}

func TestProgressMemoryShowsHeapAndAssetBufferBudget(t *testing.T) {
	shared := newSharedAssetFetches()
	shared.memory = &assetMemoryBudget{
		maxBytes: 4 << 20,
		used:     2 << 20,
		reserved: 1 << 20,
	}
	memory := formatProgressMemory(shared)
	if !strings.HasPrefix(memory, "H") || !strings.Contains(memory, "B2.0M+1.0M/4.0M") {
		t.Fatalf("progress memory = %q; want heap and asset buffer usage/cap", memory)
	}
}

func TestPageProgressEstimatesDiscoveredWork(t *testing.T) {
	var p pageProgress
	p.bundles.Store(2)
	p.stage.Store(1)
	if got := p.percent(); got != 10 {
		t.Fatalf("initial bundle progress = %d", got)
	}
	p.bundleDone.Store(1)
	if got := p.percent(); got != 32 {
		t.Fatalf("bundle progress = %d", got)
	}
	p.bundles.Store(4)
	if got := p.percent(); got != 21 {
		t.Fatalf("bundle progress after discovery = %d", got)
	}
	p.maps.Store(2)
	p.mapDone.Store(1)
	p.stage.Store(2)
	if got := p.percent(); got != 67 {
		t.Fatalf("map progress = %d", got)
	}
	p.stage.Store(3)
	if got := p.percent(); got != 80 {
		t.Fatalf("publication progress = %d", got)
	}
	p.stage.Store(4)
	if got := p.percent(); got != 100 {
		t.Fatalf("completed progress = %d", got)
	}
}

func TestProgressTracksBundleAndMapWork(t *testing.T) {
	mapStarted := make(chan struct{})
	releaseMap := make(chan struct{})
	var release sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = io.WriteString(w, `<html><head><meta name="page-meta" data-internal-page-name="Home"><script src="/app.js"></script></head></html>`)
		case "/app.js":
			_, _ = io.WriteString(w, `//# sourceMappingURL=/app.js.map`)
		case "/app.js.map":
			close(mapStarted)
			<-releaseMap
			_, _ = io.WriteString(w, `{"version":3,"sources":["app.js"],"sourcesContent":["hello"]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer release.Do(func() { close(releaseMap) })
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	shared := newSharedAssetFetches()
	progress := &crawlProgress{shared: shared}
	work := &pageProgress{}
	shared.progress = progress
	root := t.TempDir()
	unlock, err := lockArchiveGitRun(root)
	if err != nil {
		t.Fatal(err)
	}
	var releaseLock sync.Once
	defer releaseLock.Do(unlock)
	var stats pageRunStats
	done := make(chan error, 1)
	go func() {
		done <- runPageWithOptions(context.Background(), site, page, root, RunOptions{}, shared, &stats, work, nil)
	}()
	select {
	case <-mapStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("source-map request did not start")
	}
	if progress.bundles.Load() != 1 || progress.bundleDone.Load() != 1 || progress.maps.Load() != 1 || progress.mapDone.Load() != 0 {
		t.Errorf("during map fetch: bundles %d/%d maps %d/%d", progress.bundleDone.Load(), progress.bundles.Load(), progress.mapDone.Load(), progress.maps.Load())
	}
	if got := work.percent(); got != 55 {
		t.Errorf("progress during map fetch = %d; want 55", got)
	}
	release.Do(func() { close(releaseMap) })
	deadline := time.After(5 * time.Second)
	for progress.waiting.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("page did not wait for publication lock")
		case <-time.After(time.Millisecond):
		}
	}
	if progress.publishing.Load() != 0 {
		t.Fatal("page reported active publication while waiting for the lock")
	}
	releaseLock.Do(unlock)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if progress.mapDone.Load() != 1 || progress.waiting.Load() != 0 || progress.publishing.Load() != 0 {
		t.Errorf("after page: map done %d waiting %d publishing %d", progress.mapDone.Load(), progress.waiting.Load(), progress.publishing.Load())
	}
	if stats.publicationWaitTime <= 0 || stats.prepareTime <= 0 || stats.publishTime <= 0 || stats.cleanupTime <= 0 {
		t.Errorf("publication timings were not recorded: %#v", stats)
	}
}

func TestCrawlSummaryLoggingHelper(t *testing.T) {
	mode := os.Getenv("ARCHIVER_SUMMARY_TEST")
	if mode == "" {
		t.Skip("subprocess helper")
	}
	requestStarted := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/one", "/two":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><meta name="page-meta" data-internal-page-name="Home"><script src="/app.js?token=query-secret"></script></head></html>`))
		case "/bad":
			w.WriteHeader(http.StatusForbidden)
		case "/wait":
			close(requestStarted)
			<-request.Context().Done()
		case "/app.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte("//# sourceMappingURL=/app.js.map?token=query-secret\n"))
		case "/app.js.map":
			if os.Getenv("ARCHIVER_PROGRESS_PTY_TEST") != "" {
				time.Sleep(2 * time.Second)
			}
			if mode == "failure" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":3,"sources":["app.js"],"sourcesContent":["hello"]}`))
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()
	firstPath, secondPath := "/one", "/two"
	if mode == "failure" || mode == "failure-record" {
		secondPath = "/bad"
		if mode == "failure-record" {
			firstPath = "/bad"
		}
	} else if mode == "canceled" {
		firstPath = "/wait"
	}
	site, first := testRegistry(t, server.URL+firstPath+"?token=query-secret", registry.Unauthenticated, "Home", false)
	second := first
	second.Key = "second"
	second.URL = server.URL + secondPath + "?token=query-secret"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if mode == "canceled" {
		go func() {
			<-requestStarted
			cancel()
		}()
	}
	concurrency := 2
	if mode == "canceled" {
		concurrency = 1
	}
	var err error
	root := t.TempDir()
	options := RunOptions{Progress: true}
	if mode == "failure-record" {
		root = filepath.Join(root, "not-a-directory")
		if err := os.WriteFile(root, []byte("file"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "invalid-layout" {
		options.LayoutMode = archive.LayoutMode("query-secret")
	}
	if mode == "single" || mode == "failure-record" || mode == "invalid-layout" {
		err = RunPageWithOptions(ctx, site, first, root, options)
	} else {
		err = RunPagesWithOptions(ctx, site, []registry.Page{first, second}, root, options, concurrency)
	}
	if (err != nil) != (mode == "failure" || mode == "canceled" || mode == "failure-record" || mode == "invalid-layout") {
		t.Fatalf("unexpected run error: %v", err)
	}
}

func TestGitLayoutWithoutGitWarning(t *testing.T) {
	command := exec.Command(os.Args[0], "-test.run=^TestGitLayoutWarningHelper$", "-logtostderr=true")
	command.Env = append(os.Environ(), "ARCHIVER_GIT_LAYOUT_WARNING_TEST=1")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("warning helper: %v: %s", err, output)
	}
	if !strings.Contains(string(output), "permanently overwrite") {
		t.Fatalf("missing overwrite warning: %s", output)
	}
}

func TestGitLayoutWarningHelper(t *testing.T) {
	if os.Getenv("ARCHIVER_GIT_LAYOUT_WARNING_TEST") != "1" {
		t.Skip("subprocess helper")
	}
	warnGitLayoutWithoutGit(RunOptions{LayoutMode: archive.LayoutGit})
}

func TestVerbosePageRunLoggingHelper(t *testing.T) {
	if os.Getenv("ARCHIVER_VERBOSE_PAGE_TEST") != "1" {
		t.Skip("subprocess helper")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><page-meta data-internal-page-name="Home"></page-meta><script src="/app.js?token=query-secret"></script></head></html>`))
		case "/app.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte("//# sourceMappingURL=/app.js.map?token=query-secret\n"))
		case "/app.js.map":
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL+"?token=query-secret", registry.Unauthenticated, "Home", false)
	if err := RunPagesWithOptions(context.Background(), site, []registry.Page{page}, t.TempDir(), RunOptions{}, 1); err == nil {
		t.Fatal("expected source-map denial to fail the page run")
	}
}

func readSnapshotMetadata(t *testing.T, root string) (string, archive.PageMetadata) {
	t.Helper()
	var metadataPath string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && entry.Name() == "metadata.json" {
			relative, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			relative = filepath.ToSlash(relative)
			if !strings.HasPrefix(relative, "pages/") && !strings.HasPrefix(relative, "misc-pages/") {
				return nil
			}
			metadataPath = path
			return nil
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if metadataPath == "" {
		t.Fatal("metadata.json not found")
	}
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatal(err)
	}
	var metadata archive.PageMetadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(metadataPath), metadata
}

func readSnapshotMetadataForCrawl(t *testing.T, root, crawlID string) archive.PageMetadata {
	t.Helper()
	var metadata archive.PageMetadata
	found := false
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || entry.Name() != "metadata.json" {
			return nil
		}
		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		relative = filepath.ToSlash(relative)
		if !strings.HasPrefix(relative, "pages/") && !strings.HasPrefix(relative, "misc-pages/") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var candidate archive.PageMetadata
		if err := json.Unmarshal(data, &candidate); err != nil {
			return err
		}
		if candidate.CrawlID == crawlID {
			metadata = candidate
			found = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("metadata for crawl %q not found", crawlID)
	}
	return metadata
}

func TestRunPageArchivesControlAndVariantIdentities(t *testing.T) {
	for _, test := range []struct {
		name        string
		observed    string
		wantClass   string
		wantMatched bool
		meta        string
	}{
		{"legacy control", "Home", archive.IdentityControl, true, `<page-meta data-internal-page-name="%s"></page-meta>`},
		{"legacy variant", "HomeExperiment", archive.IdentityVariant, false, `<page-meta data-internal-page-name="%s"></page-meta>`},
		{"meta control", "Home", archive.IdentityControl, true, `<meta name="page-meta" data-internal-page-name="%s" />`},
		{"meta variant", "HomeExperiment", archive.IdentityVariant, false, `<meta name="page-meta" data-internal-page-name="%s" />`},
	} {
		t.Run(test.name, func(t *testing.T) {
			rawHTML := []byte("<html><head>" + fmt.Sprintf(test.meta, test.observed) + "</head><body>page</body></html>")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write(rawHTML)
			}))
			defer server.Close()

			site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
			archiveRoot := t.TempDir()
			if err := RunPage(context.Background(), site, page, archiveRoot); err != nil {
				t.Fatal(err)
			}

			snapshotPath, metadata := readSnapshotMetadata(t, archiveRoot)
			if !strings.Contains(snapshotPath, filepath.Join("pages", test.observed, page.AccessProfile, page.Key)) {
				t.Fatalf("snapshot path = %q; does not include observed identity", snapshotPath)
			}
			archivedHTML, err := os.ReadFile(filepath.Join(snapshotPath, "page.html"))
			if err != nil {
				t.Fatal(err)
			}
			if string(archivedHTML) != string(rawHTML) {
				t.Fatal("archived HTML differs from the fetched response")
			}
			if metadata.IdentityClassification != test.wantClass || metadata.ObservedInternalPageName != test.observed {
				t.Fatalf("identity metadata = %#v; want class %q and name %q", metadata, test.wantClass, test.observed)
			}
			if metadata.IdentityMatchedExpected == nil || *metadata.IdentityMatchedExpected != test.wantMatched {
				t.Fatalf("identity match = %v; want %t", metadata.IdentityMatchedExpected, test.wantMatched)
			}
			if metadata.RequestedURL != server.URL || metadata.FinalURL != server.URL {
				t.Fatalf("requested/final URLs = %q/%q; want %q", metadata.RequestedURL, metadata.FinalURL, server.URL)
			}
		})
	}
}

func TestExtractPageNameMetaForms(t *testing.T) {
	tests := []struct {
		name      string
		html      string
		wantName  string
		wantError string
	}{
		{"production", `<head><meta name="page-meta" data-internal-page-name="Landing" /></head>`, "Landing", ""},
		{"name with spaces", `<head><meta name="page-meta" data-internal-page-name="Abuse Report Platform"></head>`, "Abuse Report Platform", ""},
		{"case and order", `<HEAD><META DATA-INTERNAL-PAGE-NAME=" Variant " NAME="PAGE-META"></HEAD>`, "Variant", ""},
		{"unrelated meta", `<head><meta name="description" data-internal-page-name="Wrong"><meta name="page-meta" data-internal-page-name="Home"></head>`, "Home", ""},
		{"outside head", `<head></head><body><meta name="page-meta" data-internal-page-name="Wrong"></body>`, "", "page-meta element was not found in HTML head"},
		{"missing name", `<head><meta name="page-meta"></head>`, "", "page-meta is missing a non-empty data-internal-page-name"},
		{"empty name", `<head><meta name="page-meta" data-internal-page-name="  "></head>`, "", "page-meta is missing a non-empty data-internal-page-name"},
		{"duplicates", `<head><meta name="page-meta" data-internal-page-name="Home"><meta name="page-meta" data-internal-page-name="Other"></head>`, "", "multiple page-meta elements in HTML head"},
		{"mixed duplicates", `<head><page-meta data-internal-page-name="Home"></page-meta><meta name="page-meta" data-internal-page-name="Other"></head>`, "", "multiple page-meta elements in HTML head"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			name, diagnostic := extractPageName([]byte(test.html))
			if name != test.wantName || diagnostic != test.wantError {
				t.Fatalf("extractPageName() = %q, %q; want %q, %q", name, diagnostic, test.wantName, test.wantError)
			}
		})
	}
}

func TestRunPageCommitsCompleteArchiveWhenGitIntegrationEnabled(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "Archive Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "archive-test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Archive Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "archive-test@example.invalid")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><page-meta data-internal-page-name="Home"></page-meta><script src="/app.js"></script></head><body>page</body></html>`))
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte("window.bundle = 'committed';"))
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	archiveRoot := t.TempDir()
	if err := RunPageWithOptions(context.Background(), site, page, archiveRoot, RunOptions{
		GitIntegrationEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	state, err := archive.ReadPageState(archiveRoot, page.Key, page.AccessProfile)
	if err != nil || state == nil {
		t.Fatalf("committed page state = %#v, %v", state, err)
	}
	committedMetadata := gitTestOutput(t, archiveRoot, "show", "HEAD:pages/Home/unauthenticated/test-page/"+state.LastSuccessfulCrawlID+"/metadata.json")
	if !strings.Contains(string(committedMetadata), `"identity_classification": "control"`) {
		t.Fatalf("committed page metadata = %s", committedMetadata)
	}
	pageMetadata := readSnapshotMetadataForCrawl(t, archiveRoot, state.LastSuccessfulCrawlID)
	if len(pageMetadata.Bundles) != 1 {
		t.Fatalf("committed bundle metadata = %#v", pageMetadata.Bundles)
	}
	committedBundle := gitTestOutput(t, archiveRoot, "show", "HEAD:"+filepath.ToSlash(pageMetadata.Bundles[0].ArchivePath))
	if string(committedBundle) != "window.bundle = 'committed';" {
		t.Fatalf("committed bundle = %q", committedBundle)
	}
	status := gitTestOutput(t, archiveRoot, "status", "--porcelain")
	if !strings.Contains(string(status), "?? state/") {
		t.Fatalf("archive Git status = %q; want local untracked page state", status)
	}
}

func TestBatchGitAllowsSharedPathsWhenRegistryKeyIsOmitted(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "Archive Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "archive-test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Archive Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "archive-test@example.invalid")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/one", "/two":
			name := "First"
			if r.URL.Path == "/two" {
				name = "Second"
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<html><head><meta name="page-meta" data-internal-page-name="%s"><script src="/app.js"></script></head></html>`, name)
		case "/app.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte("window.shared = true;"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	site, first := testRegistry(t, server.URL+"/one", registry.Unauthenticated, "First", false)
	second := first
	second.Key = "second"
	second.URL = server.URL + "/two"
	root := t.TempDir()
	options := RunOptions{
		GitIntegrationEnabled:    true,
		LayoutMode:               archive.LayoutGit,
		OmitRegistryKeyFromPaths: true,
	}
	if err := RunPagesWithOptions(context.Background(), site, []registry.Page{first, second}, root, options, 2); err != nil {
		t.Fatal(err)
	}

	for _, page := range []registry.Page{first, second} {
		state, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
		if err != nil || state == nil || !state.OmitRegistryKeyFromPaths {
			t.Fatalf("page state for %s = %#v, %v", page.Key, state, err)
		}
		if len(state.BundleValidators) != 1 || strings.Contains(state.BundleValidators[0].ArchivePath, page.Key) {
			t.Fatalf("bundle path for %s = %#v", page.Key, state.BundleValidators)
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(state.BundleValidators[0].ArchivePath))); err != nil {
			t.Fatalf("shared bundle for %s: %v", page.Key, err)
		}
	}
	if commits := strings.TrimSpace(string(gitTestOutput(t, root, "rev-list", "--count", "HEAD"))); commits != "1" {
		t.Fatalf("Git commit count = %s; want one batch commit", commits)
	}
	if status := string(gitTestOutput(t, root, "status", "--porcelain")); !strings.Contains(status, "?? state/") {
		t.Fatalf("archive Git status = %q; want local untracked states", status)
	}
}

func TestFinishBatchCommitAttributesBatchTimeOnce(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "Archive Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "archive-test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Archive Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "archive-test@example.invalid")

	root := t.TempDir()
	pages := []registry.Page{
		{Key: "first", AccessProfile: registry.Unauthenticated},
		{Key: "second", AccessProfile: registry.Unauthenticated},
	}
	entries := make([]batchCommitEntry, len(pages))
	for i, page := range pages {
		path := filepath.Join(root, "pages", page.Key, "page.html")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(page.Key), 0644); err != nil {
			t.Fatal(err)
		}
		state := archive.PageState{
			RegistryKey: page.Key, AccessProfile: page.AccessProfile,
			LastSuccessfulCrawlID: "run", CanonicalPageSHA256: page.Key,
		}
		if err := archive.WriteBatchPageState(root, state); err != nil {
			t.Fatal(err)
		}
		entries[i] = batchCommitEntry{page: page, paths: []string{path}, state: state}
	}
	stats := make([]pageRunStats, len(pages))
	if err := finishBatchCommit(context.Background(), root, RunOptions{GitIntegrationEnabled: true}, pages, stats, entries); err != nil {
		t.Fatal(err)
	}
	if stats[0].commitStateTime <= 0 || stats[1].commitStateTime != 0 ||
		!stats[0].gitCommit || stats[1].gitCommit {
		t.Fatalf("batch commit stats = %#v; want duration and commit assigned once", stats)
	}
}

func TestRunPageCurrentViewTracksUpdatesAndRollsBackFailures(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "Archive Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "archive-test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Archive Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "archive-test@example.invalid")
	var version atomic.Int32
	version.Store(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := version.Load()
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<html><head><meta name="page-meta" data-internal-page-name="Home"><script src="/app.js"></script></head><body>version %d</body></html>`, current)
		case "/app.js":
			if current == 3 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = fmt.Fprintf(w, "window.version = %d;\n//# sourceMappingURL=app.js.map\n", current)
		case "/app.js.map":
			if current == 1 {
				_, _ = w.Write([]byte(`{"version":3,"sources":["src/app.ts","src/removed.ts"],"sourcesContent":["first","removed"],"mappings":""}`))
			} else if current == 4 {
				_, _ = w.Write([]byte(`{"version":3,"sources":["src/app.ts"],"sourcesContent":["fourth"],"mappings":""}`))
			} else {
				_, _ = w.Write([]byte(`{"version":3,"sources":["src/app.ts"],"sourcesContent":["second"],"mappings":""}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	root := t.TempDir()
	options := RunOptions{GitIntegrationEnabled: true, LayoutMode: archive.LayoutGit}
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
		t.Fatal(err)
	}
	version.Store(2)
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
		t.Fatal(err)
	}
	current := "pages/Home/unauthenticated/test-page/"
	sourceRoot := "sources/current/"
	for _, test := range []struct{ file, first, second string }{
		{"files/src/app.ts", "first", "second"},
	} {
		old := gitTestOutput(t, root, "show", "HEAD~1:"+sourceRoot+test.file)
		now := gitTestOutput(t, root, "show", "HEAD:"+sourceRoot+test.file)
		if string(old) != test.first || string(now) != test.second {
			t.Fatalf("%s history = %q, %q", test.file, old, now)
		}
	}
	diff := string(gitTestOutput(t, root, "diff", "--name-status", "HEAD~1", "HEAD"))
	if !strings.Contains(diff, "M\t"+current+"page.html") ||
		!strings.Contains(diff, "M\t"+sourceRoot+"files/src/app.ts") ||
		!strings.Contains(diff, "D\t"+sourceRoot+"files/src/removed.ts") ||
		!strings.Contains(diff, "M\tbundles/") ||
		!strings.Contains(diff, "/bundle.js") {
		t.Fatalf("stable current diff = %s", diff)
	}
	before, err := os.ReadFile(filepath.Join(root, current, "page.html"))
	if err != nil {
		t.Fatal(err)
	}
	version.Store(3)
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err == nil {
		t.Fatal("incomplete capture succeeded")
	}
	after, err := os.ReadFile(filepath.Join(root, current, "page.html"))
	if err != nil || string(after) != string(before) {
		t.Fatalf("current page changed after incomplete capture: %q, %v", after, err)
	}
	version.Store(4)
	hook := filepath.Join(root, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err == nil {
		t.Fatal("commit hook failure succeeded")
	}
	after, err = os.ReadFile(filepath.Join(root, current, "page.html"))
	if err != nil || string(after) != string(before) {
		t.Fatalf("current page changed after commit failure: %q, %v", after, err)
	}
	sourceAfter, err := os.ReadFile(filepath.Join(root, sourceRoot, "files", "src", "app.ts"))
	if err != nil || string(sourceAfter) != "second" {
		t.Fatalf("combined sources changed after commit failure: %q, %v", sourceAfter, err)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	currentPage := filepath.Join(root, current, "page.html")
	if err := os.WriteFile(currentPage, []byte("manual edit"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("manual edit protection error = %v", err)
	}
	after, err = os.ReadFile(currentPage)
	if err != nil || string(after) != "manual edit" {
		t.Fatalf("manual edit was overwritten: %q, %v", after, err)
	}
}

func TestGitSkipsUnchangedRunsAndCommitsRealChanges(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "Archive Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "archive-test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Archive Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "archive-test@example.invalid")
	for _, mode := range []archive.LayoutMode{archive.LayoutHistorical, archive.LayoutGit} {
		t.Run(string(mode), func(t *testing.T) {
			var phase atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				current := phase.Load()
				switch r.URL.Path {
				case "/":
					w.Header().Set("Content-Type", "text/html")
					body := "original"
					if current >= 4 {
						body = "updated"
					}
					_, _ = fmt.Fprintf(w, `<html><head><meta name="page-meta" data-internal-page-name="Home"><script src="/app.js"></script></head><body>%s</body></html>`, body)
				case "/app.js":
					etag, content := `"one"`, "//# sourceMappingURL=app.js.map"
					if current >= 3 {
						etag, content = `"two"`, "window.updated = true;\n//# sourceMappingURL=app.js.map"
					}
					w.Header().Set("ETag", etag)
					if r.Header.Get("If-None-Match") == etag {
						w.WriteHeader(http.StatusNotModified)
						return
					}
					_, _ = w.Write([]byte(content))
				case "/app.js.map":
					if current >= 2 {
						_, _ = w.Write([]byte(`{"version":3,"sources":["b.ts","a.ts"],"sourcesContent":["b","a"]}`))
					} else {
						_, _ = w.Write([]byte(`{"version":3,"sources":["a.ts","b.ts"],"sourcesContent":["a","b"]}`))
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
			root := t.TempDir()
			options := RunOptions{GitIntegrationEnabled: true, LayoutMode: mode}
			run := func() {
				t.Helper()
				if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
					t.Fatal(err)
				}
				status := strings.TrimSpace(string(gitTestOutput(t, root, "status", "--porcelain", "--untracked-files=all")))
				for _, line := range strings.Split(status, "\n") {
					if line != "" && !strings.Contains(line, "state/") {
						t.Fatalf("archive worktree has dirty non-state paths: %s", status)
					}
				}
			}
			head := func() string {
				return strings.TrimSpace(string(gitTestOutput(t, root, "rev-parse", "HEAD")))
			}
			run()
			firstState, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
			if err != nil || firstState == nil {
				t.Fatalf("read first state: %#v, %v", firstState, err)
			}
			contributionPath := filepath.Join(root, "state", "source-contributions", "test-page", "unauthenticated.json")
			data, err := os.ReadFile(contributionPath)
			if err != nil {
				t.Fatal(err)
			}
			var contribution map[string]json.RawMessage
			if err := json.Unmarshal(data, &contribution); err != nil {
				t.Fatal(err)
			}
			var sourceEntries []archive.RecoveredSource
			if err := json.Unmarshal(contribution["sources"], &sourceEntries); err != nil || len(sourceEntries) != 2 {
				t.Fatalf("source contribution = %#v, %v", sourceEntries, err)
			}
			sourceEntries[0], sourceEntries[1] = sourceEntries[1], sourceEntries[0]
			contribution["sources"], err = json.Marshal(sourceEntries)
			if err != nil {
				t.Fatal(err)
			}
			data, err = json.Marshal(contribution)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(contributionPath, data, 0644); err != nil {
				t.Fatal(err)
			}
			tree := "current"
			if mode == archive.LayoutHistorical {
				tree = firstState.LastSuccessfulCrawlID
			}
			indexPath := filepath.Join(root, "sources", tree, "metadata.json")
			data, err = os.ReadFile(indexPath)
			if err != nil {
				t.Fatal(err)
			}
			var index []archive.RecoveredSourceMetadata
			if err := json.Unmarshal(data, &index); err != nil || len(index) != 2 {
				t.Fatalf("source index = %#v, %v", index, err)
			}
			index[0], index[1] = index[1], index[0]
			data, err = json.Marshal(index)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(indexPath, data, 0644); err != nil {
				t.Fatal(err)
			}
			gitTestOutput(t, root, "add", contributionPath, indexPath)
			gitTestOutput(t, root, "commit", "--quiet", "-m", "Reorder metadata")
			firstHead := head()
			phase.Store(1)
			run()
			unchangedState, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
			if err != nil || unchangedState == nil || head() != firstHead || unchangedState.LastSuccessfulCrawlID != firstState.LastSuccessfulCrawlID {
				t.Fatalf("unchanged run modified commit or state: %#v, %v", unchangedState, err)
			}
			oldSource := filepath.Join(root, "sources", tree, "files", "a.ts")
			if err := os.Rename(oldSource, filepath.Join(filepath.Dir(oldSource), "old-a.ts")); err != nil {
				t.Fatal(err)
			}
			gitTestOutput(t, root, "add", "-A", "--", filepath.Join(root, "sources", tree))
			gitTestOutput(t, root, "commit", "--quiet", "-m", "Change recovered source path")
			changedTreeHead := head()
			run()
			if head() != changedTreeHead {
				t.Fatal("unchanged page modified the archive after a recovered-source edit")
			}
			options.SourceLayout = archive.SourceLayoutSourcesOnly
			run()
			layoutHead := head()
			if layoutHead == changedTreeHead {
				t.Fatal("source layout change did not create a commit")
			}
			run()
			if head() != layoutHead {
				t.Fatal("unchanged sources-only run created a commit")
			}
			statePath := filepath.Join(root, "state", "pages", "test-page", "unauthenticated.json")
			data, err = os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			var legacyState map[string]json.RawMessage
			if err := json.Unmarshal(data, &legacyState); err != nil {
				t.Fatal(err)
			}
			delete(legacyState, "source_layout")
			data, err = json.Marshal(legacyState)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(statePath, data, 0644); err != nil {
				t.Fatal(err)
			}
			gitTestOutput(t, root, "add", statePath)
			gitTestOutput(t, root, "commit", "--quiet", "-m", "Use legacy source state")
			legacyHead := head()
			run()
			if head() != legacyHead {
				t.Fatal("unchanged legacy source layout created a commit")
			}
			legacyState["source_layout"], err = json.Marshal(archive.SourceLayoutSourcesOnly)
			if err != nil {
				t.Fatal(err)
			}
			data, err = json.Marshal(legacyState)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(statePath, data, 0644); err != nil {
				t.Fatal(err)
			}
			for _, next := range []int32{2, 3} {
				previous := head()
				phase.Store(next)
				run()
				if head() != previous {
					t.Fatalf("asset-only change at phase %d should be skipped with unchanged page HTML", next)
				}
			}
			for _, next := range []int32{4} {
				previous := head()
				phase.Store(next)
				run()
				if head() == previous {
					t.Fatalf("page content change at phase %d did not create a commit", next)
				}
				previous = head()
				run()
				if head() != previous {
					t.Fatalf("unchanged run at phase %d created a commit", next)
				}
			}
			stateFile, err := os.OpenFile(statePath, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := stateFile.WriteString(" "); err != nil {
				t.Fatal(err)
			}
			if err := stateFile.Close(); err != nil {
				t.Fatal(err)
			}
			previous := head()
			if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
				t.Fatalf("unchanged run with locally updated state failed: %v", err)
			}
			if head() != previous {
				t.Fatal("unchanged run with locally updated state created a commit")
			}
		})
	}
}

func TestGitRetriesFailedSyncOnUnchangedRun(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "Archive Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "archive-test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Archive Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "archive-test@example.invalid")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><meta name="page-meta" data-internal-page-name="Home"></head></html>`))
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	root, remote := t.TempDir(), filepath.Join(t.TempDir(), "remote.git")
	if output, err := exec.Command("git", "init", "--bare", "--quiet", remote).CombinedOutput(); err != nil {
		t.Fatalf("initialize test remote: %v: %s", err, output)
	}
	gitTestOutput(t, root, "init", "--quiet")
	remoteURL := "https://github.com/example/archive.git"
	localURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(remote)}).String()
	gitTestOutput(t, root, "config", "url."+localURL+".insteadOf", remoteURL)
	hook := filepath.Join(remote, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	options := RunOptions{
		GitIntegrationEnabled: true, GitHubIntegrationEnabled: true, LayoutMode: archive.LayoutGit,
		GitHubConfig: archive.GitHubConfig{RemoteURL: remoteURL, Username: "test", Token: "test-token"},
	}
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(string(gitTestOutput(t, root, "rev-parse", "HEAD")))
	state, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
	if err != nil || state == nil {
		t.Fatalf("read page state: %#v, %v", state, err)
	}
	statusPath := filepath.Join(root, ".git", "archiver-sync-status", page.Key, page.AccessProfile, state.LastSuccessfulCrawlID+".json")
	readStatus := func(path string) archive.GitHubSyncStatus {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var status archive.GitHubSyncStatus
		if err := json.Unmarshal(data, &status); err != nil {
			t.Fatal(err)
		}
		return status
	}
	if status := readStatus(statusPath); status.Status != "failed" {
		t.Fatalf("initial sync status = %#v", status)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
		t.Fatal(err)
	}
	if nextHead := strings.TrimSpace(string(gitTestOutput(t, root, "rev-parse", "HEAD"))); nextHead != head {
		t.Fatal("sync retry created a redundant commit")
	}
	statusFiles, err := filepath.Glob(filepath.Join(filepath.Dir(statusPath), "*.json"))
	if err != nil || len(statusFiles) != 2 {
		t.Fatalf("sync attempt records = %v, %v", statusFiles, err)
	}
	var retried bool
	for _, file := range statusFiles {
		status := readStatus(file)
		if status.Status == "succeeded" && status.CommitSHA == head && status.CrawlID != state.LastSuccessfulCrawlID {
			retried = true
		}
	}
	if !retried || readStatus(statusPath).Status != "failed" {
		t.Fatal("sync retry did not retain both failed and successful attempt records")
	}
	branch := strings.TrimSpace(string(gitTestOutput(t, root, "branch", "--show-current")))
	output, err := exec.Command("git", "--git-dir", remote, "rev-parse", "refs/heads/"+branch).CombinedOutput()
	if err != nil {
		t.Fatalf("read remote head: %v: %s", err, output)
	}
	if remoteHead := strings.TrimSpace(string(output)); remoteHead != head {
		t.Fatalf("remote head = %s; want %s", remoteHead, head)
	}
}

func TestRunPageCurrentViewWithoutGit(t *testing.T) {
	var version atomic.Int32
	version.Store(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, `<html><head><meta name="page-meta" data-internal-page-name="Home"></head><body>%d</body></html>`, version.Load())
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	root := t.TempDir()
	options := RunOptions{LayoutMode: archive.LayoutGit}
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
		t.Fatal(err)
	}
	version.Store(2)
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(filepath.Join(root, "pages", "Home", page.AccessProfile, page.Key, "page.html"))
	if err != nil || !strings.Contains(string(current), "<body>2</body>") {
		t.Fatalf("current HTML = %q, %v", current, err)
	}
}

func TestGitLayoutRemovesObsoletePageAndAssets(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "Archive Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "archive-test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Archive Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "archive-test@example.invalid")
	var version atomic.Int32
	version.Store(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			if version.Load() == 1 {
				_, _ = w.Write([]byte(`<html><head><script src="/app.js"></script></head><body><img src="/image.png"></body></html>`))
			} else {
				_, _ = w.Write([]byte(`<html><head><meta name="page-meta" data-internal-page-name="Home"></head></html>`))
			}
			return
		}
		_, _ = w.Write([]byte("content"))
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", true)
	root := t.TempDir()
	options := RunOptions{GitIntegrationEnabled: true, LayoutMode: archive.LayoutGit}
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
		t.Fatal(err)
	}
	version.Store(2)
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
		t.Fatal(err)
	}
	diff := string(gitTestOutput(t, root, "diff", "--name-status", "HEAD~1", "HEAD"))
	for _, path := range []string{"misc-pages/test_page/unauthenticated/test-page/page.html", "misc-assets/test_page/unauthenticated/test-page/", "bundles/"} {
		if !strings.Contains(diff, "D\t"+path) {
			t.Errorf("missing deletion for %s in diff:\n%s", path, diff)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "pages", "Home", "unauthenticated", "test-page", "page.html")); err != nil {
		t.Fatalf("new page missing: %v", err)
	}
}

func TestRunPageSkipsConfiguredSourceMapHost(t *testing.T) {
	var mapRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><page-meta data-internal-page-name="Home"></page-meta><script src="/app.js"></script></head></html>`))
		case "/app.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte("//# sourceMappingURL=/app.js.map\n"))
		case "/app.js.map":
			mapRequests.Add(1)
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	page := registry.Page{
		Key: "test-page", URL: server.URL, AccessProfile: registry.Unauthenticated,
		ExpectedControlPageName: "Home",
	}
	site, err := registry.New(registry.Definition{
		AllowedPageDomains:  []string{parsed.Hostname()},
		AllowedAssetDomains: []string{parsed.Hostname()},
		SkipSourceMapHosts:  []string{parsed.Hostname()},
		Pages:               testPageDefinitions([]registry.Page{page}),
	}, registry.PageNameMap{})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := RunPageWithOptions(context.Background(), site, page, root, RunOptions{
		LayoutMode:   archive.LayoutGit,
		SourceLayout: archive.SourceLayoutSourcesOnly,
	}); err != nil {
		t.Fatalf("run with a configured source-map skip failed: %v", err)
	}
	if mapRequests.Load() != 0 {
		t.Fatalf("source-map request count = %d; want none", mapRequests.Load())
	}
	metadataPath := filepath.Join(root, "pages", "Home", page.AccessProfile, page.Key, "metadata.json")
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatal(err)
	}
	var metadata archive.PageMetadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.SourceTreeStatus != "empty" || len(metadata.Bundles) != 1 || len(metadata.Bundles[0].SourceMaps) != 1 {
		t.Fatalf("page capture metadata = %#v", metadata)
	}
	sourceMap := metadata.Bundles[0].SourceMaps[0]
	if sourceMap.FetchStatus != "skipped" || sourceMap.SkipReason != "configured_host" ||
		!strings.Contains(sourceMap.Error, "skip_source_map_hosts") {
		t.Fatalf("source-map skip metadata = %#v", sourceMap)
	}
	state, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
	if err != nil || state == nil {
		t.Fatalf("page state after skipped source map = %#v, %v", state, err)
	}
}

func TestGitLayoutSkipsBundleWhenPageIsUnchanged(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><meta name="page-meta" data-internal-page-name="Home"><script src="/app.js"></script></head></html>`))
			return
		}
		requests.Add(1)
		w.Header().Set("ETag", `"version-1"`)
		if r.Header.Get("If-None-Match") == `"version-1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte("window.saved = true;"))
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	root := t.TempDir()
	options := RunOptions{LayoutMode: archive.LayoutGit}
	for range 2 {
		if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
			t.Fatal(err)
		}
	}
	state, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
	if err != nil || state == nil || len(state.BundleValidators) != 1 || requests.Load() != 1 {
		t.Fatalf("conditional state=%#v requests=%d error=%v", state, requests.Load(), err)
	}
	content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(state.BundleValidators[0].ArchivePath)))
	if err != nil || string(content) != "window.saved = true;" {
		t.Fatalf("cached bundle content=%q error=%v", content, err)
	}
}

func TestRunPagesBuildsBatchSourcesOnlyTreeOnce(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "Archive Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "archive-test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Archive Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "archive-test@example.invalid")
	var version atomic.Int32
	version.Store(1)
	var bundleRequestsA, bundleRequestsB atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a", "/b":
			w.Header().Set("Content-Type", "text/html")
			pageVersion := 1
			if r.URL.Path == "/a" {
				pageVersion = int(version.Load())
			}
			_, _ = fmt.Fprintf(w, `<html><head><meta name="page-meta" data-internal-page-name="Shared"><script src="%s.js"></script></head><body data-version="%d"></body></html>`, r.URL.Path, pageVersion)
		case "/a.js":
			bundleRequestsA.Add(1)
			_, _ = w.Write([]byte("//# sourceMappingURL=/a.map"))
		case "/b.js":
			bundleRequestsB.Add(1)
			_, _ = w.Write([]byte("//# sourceMappingURL=/b.map"))
		case "/a.map":
			if version.Load() == 1 {
				_, _ = w.Write([]byte(`{"version":3,"sources":["src/a.ts"],"sourcesContent":["a1"],"mappings":""}`))
			} else {
				_, _ = w.Write([]byte(`{"version":3,"sources":["src/a2.ts"],"sourcesContent":["a2"],"mappings":""}`))
			}
		case "/b.map":
			_, _ = w.Write([]byte(`{"version":3,"sources":["src/b.ts"],"sourcesContent":["b"],"mappings":""}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	pages := []registry.Page{
		{Key: "a", URL: server.URL + "/a", AccessProfile: registry.Unauthenticated},
		{Key: "b", URL: server.URL + "/b", AccessProfile: registry.Unauthenticated},
	}
	site, err := registry.New(registry.Definition{
		AllowedPageDomains:  []string{serverURL.Hostname()},
		AllowedAssetDomains: []string{serverURL.Hostname()},
		Pages:               testPageDefinitions(pages),
	}, registry.PageNameMap{})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	options := RunOptions{
		BatchMode: true, LayoutMode: archive.LayoutGit, SourceLayout: archive.SourceLayoutSourcesOnly,
		GitIntegrationEnabled: true,
		Limits:                CrawlLimits{MaxCommittedMemoryBytes: 12 << 20},
	}
	if err := RunPagesWithOptions(context.Background(), site, pages, root, options, 2); err != nil {
		t.Fatal(err)
	}
	if bundleRequestsA.Load() != 1 || bundleRequestsB.Load() != 1 {
		t.Fatalf("initial batch bundle requests: a=%d b=%d; want one each",
			bundleRequestsA.Load(), bundleRequestsB.Load())
	}
	version.Store(2)
	if err := RunPagesWithOptions(context.Background(), site, pages, root, options, 2); err != nil {
		t.Fatal(err)
	}
	if bundleRequestsA.Load() != 2 || bundleRequestsB.Load() != 1 {
		t.Fatalf("batch bundle requests after unchanged page: a=%d b=%d; want a=2 b=1",
			bundleRequestsA.Load(), bundleRequestsB.Load())
	}
	if commits := strings.TrimSpace(string(gitTestOutput(t, root, "rev-list", "--count", "HEAD"))); commits != "2" {
		t.Fatalf("batch commit count = %q; want one commit per batch", commits)
	}
	for _, path := range []string{"src/a2.ts", "src/b.ts"} {
		if _, err := os.Stat(filepath.Join(root, "sources", "current", filepath.FromSlash(path))); err != nil {
			t.Errorf("combined source %s is missing: %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "sources", "current", "src", "a.ts")); !os.IsNotExist(err) {
		t.Errorf("superseded source remains in combined tree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "sources", "current", "metadata.json")); !os.IsNotExist(err) {
		t.Errorf("sources-only tree unexpectedly has metadata: %v", err)
	}
	for _, page := range pages {
		state, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
		if err != nil || state == nil {
			t.Fatalf("state for %s = %#v, %v", page.Key, state, err)
		}
		metadata := readSnapshotMetadataForCrawl(t, root, state.LastSuccessfulCrawlID)
		if metadata.SourceTreePath != "sources/current" {
			t.Errorf("page %s source tree path = %q; want sources/current", page.Key, metadata.SourceTreePath)
		}
	}
}

func TestCombinedSourcesAcrossPageUpdates(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "Archive Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "archive-test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Archive Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "archive-test@example.invalid")
	for _, test := range []struct {
		mode       archive.LayoutMode
		sourceMode archive.SourceLayoutMode
	}{
		{archive.LayoutHistorical, archive.SourceLayoutDefault},
		{archive.LayoutGit, archive.SourceLayoutDefault},
		{archive.LayoutHistorical, archive.SourceLayoutSourcesOnly},
		{archive.LayoutGit, archive.SourceLayoutSourcesOnly},
	} {
		t.Run(string(test.mode)+"/"+string(test.sourceMode), func(t *testing.T) {
			mode := test.mode
			var version atomic.Int32
			var pageVersion atomic.Int32
			version.Store(1)
			pageVersion.Store(1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/a", "/b":
					w.Header().Set("Content-Type", "text/html")
					responseVersion := int(pageVersion.Load())
					if r.URL.Path == "/b" {
						responseVersion = 1
					}
					_, _ = fmt.Fprintf(w, `<html><head><meta name="page-meta" data-internal-page-name="Shared"><script src="%s.js"></script></head><body data-version="%d"></body></html>`, r.URL.Path, responseVersion)
				case "/a.js", "/b.js":
					_, _ = fmt.Fprintf(w, "//# sourceMappingURL=%s.map", r.URL.Path)
				case "/a.js.map":
					if version.Load() == 1 {
						_, _ = w.Write([]byte(`{"version":3,"sources":["webpack:///./src/shared.ts","src/a.ts"],"sourcesContent":["shared","a"],"mappings":""}`))
					} else {
						_, _ = w.Write([]byte(`{"version":3,"sources":["webpack:///./src/shared.ts"],"sourcesContent":["changed"],"mappings":""}`))
					}
				case "/b.js.map":
					_, _ = w.Write([]byte(`{"version":3,"sources":["webpack:///../../src/shared.ts","src/b.ts"],"sourcesContent":["shared","b"],"mappings":""}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			u, _ := url.Parse(server.URL)
			pages := []registry.Page{
				{Key: "a", URL: server.URL + "/a", AccessProfile: registry.Unauthenticated},
				{Key: "b", URL: server.URL + "/b", AccessProfile: registry.Unauthenticated},
			}
			site, err := registry.New(registry.Definition{AllowedPageDomains: []string{u.Hostname()}, AllowedAssetDomains: []string{u.Hostname()}, Pages: testPageDefinitions(pages)}, registry.PageNameMap{})
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			options := RunOptions{LayoutMode: mode, SourceLayout: test.sourceMode, GitIntegrationEnabled: true}
			if mode == archive.LayoutGit && test.sourceMode == archive.SourceLayoutSourcesOnly {
				options.SourceLayout = archive.SourceLayoutDefault
			}
			if err := RunPagesWithOptions(context.Background(), site, pages, root, options, 2); err != nil {
				t.Fatal(err)
			}
			stateA, err := archive.ReadPageState(root, "a", registry.Unauthenticated)
			if err != nil {
				t.Fatal(err)
			}
			stateB, err := archive.ReadPageState(root, "b", registry.Unauthenticated)
			if err != nil {
				t.Fatal(err)
			}
			version.Store(2)
			pageVersion.Store(2)
			options.SourceLayout = test.sourceMode
			if err := RunPageWithOptions(context.Background(), site, pages[0], root, options); err != nil {
				t.Fatal(err)
			}
			state, err := archive.ReadPageState(root, "a", registry.Unauthenticated)
			if err != nil {
				t.Fatal(err)
			}
			metadata := readSnapshotMetadataForCrawl(t, root, state.LastSuccessfulCrawlID)
			sourceRoot := filepath.Join(root, filepath.FromSlash(metadata.SourceTreePath))
			if test.sourceMode == archive.SourceLayoutSourcesOnly {
				if _, err := os.Stat(filepath.Join(sourceRoot, "metadata.json")); !os.IsNotExist(err) {
					t.Fatalf("sources-only tree contains metadata: %v", err)
				}
				matches, err := filepath.Glob(filepath.Join(sourceRoot, "src", "shared*.ts"))
				if err != nil || len(matches) != 2 {
					t.Fatalf("source versions = %v, %v", matches, err)
				}
				contents := make(map[string]bool)
				for _, match := range matches {
					data, err := os.ReadFile(match)
					if err != nil {
						t.Fatal(err)
					}
					contents[string(data)] = true
				}
				if !contents["shared"] || !contents["changed"] {
					t.Fatalf("source contents = %v", contents)
				}
				if data, err := os.ReadFile(filepath.Join(sourceRoot, "src", "b.ts")); err != nil || string(data) != "b" {
					t.Fatalf("other page source = %q, %v", data, err)
				}
				if _, err := os.Stat(filepath.Join(sourceRoot, "src", "a.ts")); !os.IsNotExist(err) {
					t.Fatalf("obsolete source still exists: %v", err)
				}
			} else {
				index, err := os.ReadFile(filepath.Join(sourceRoot, "metadata.json"))
				if err != nil {
					t.Fatal(err)
				}
				var entries []archive.RecoveredSourceMetadata
				if err := json.Unmarshal(index, &entries); err != nil {
					t.Fatal(err)
				}
				counts := make(map[string]int)
				for _, entry := range entries {
					counts[entry.SourcePath]++
					if len(entry.Provenance) == 0 || entry.Provenance[0].RegistryKey == "" {
						t.Errorf("missing page provenance: %#v", entry)
					}
				}
				if counts["src/shared.ts"] != 2 || counts["src/b.ts"] != 1 || counts["src/a.ts"] != 0 {
					t.Fatalf("combined source paths = %#v", counts)
				}
			}
			if mode == archive.LayoutHistorical {
				foundPrevious := false
				for _, crawlID := range []string{stateA.LastSuccessfulCrawlID, stateB.LastSuccessfulCrawlID} {
					base := filepath.Join(root, "sources", crawlID)
					if test.sourceMode == archive.SourceLayoutDefault {
						base = filepath.Join(base, "files")
					}
					base = filepath.Join(base, "src")
					a, aErr := os.ReadFile(filepath.Join(base, "a.ts"))
					b, bErr := os.ReadFile(filepath.Join(base, "b.ts"))
					foundPrevious = foundPrevious || (aErr == nil && bErr == nil && string(a) == "a" && string(b) == "b")
				}
				if !foundPrevious {
					t.Fatal("previous combined source tree was not preserved")
				}
			}
			for _, key := range []string{"a", "b"} {
				statePath := filepath.Join(root, "state", "pages", key, registry.Unauthenticated+".json")
				file, err := os.OpenFile(statePath, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := file.WriteString(" "); err != nil {
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			}
			gitTestOutput(t, root, "add", "state/pages")
			gitTestOutput(t, root, "commit", "--quiet", "-m", "Reformat multiple page states")
			beforeUnchanged := string(gitTestOutput(t, root, "rev-parse", "HEAD"))
			if err := RunPageWithOptions(context.Background(), site, pages[1], root, options); err != nil {
				t.Fatal(err)
			}
			if after := string(gitTestOutput(t, root, "rev-parse", "HEAD")); after != beforeUnchanged {
				t.Fatal("unchanged page created a commit after another page updated the combined tree")
			}
			if mode == archive.LayoutGit && test.sourceMode == archive.SourceLayoutSourcesOnly {
				options.SourceLayout = archive.SourceLayoutDefault
				if err := RunPageWithOptions(context.Background(), site, pages[0], root, options); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(sourceRoot, "metadata.json")); err != nil {
					t.Fatalf("switching back to default did not restore metadata: %v", err)
				}
				if _, err := os.Stat(filepath.Join(sourceRoot, "src")); !os.IsNotExist(err) {
					t.Fatalf("sources-only files remain after switching layouts: %v", err)
				}
			}
		})
	}
}

func TestRunPageValidatesGitHubConfigurationBeforeFetching(t *testing.T) {
	requests := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests <- struct{}{}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html></html>"))
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	err := RunPageWithOptions(context.Background(), site, page, t.TempDir(), RunOptions{
		GitHubIntegrationEnabled: true,
		GitHubConfig: archive.GitHubConfig{
			RemoteURL: "https://github.com/owner/repository.git",
		},
	})
	if err == nil || !strings.Contains(err.Error(), "requires local Git integration") {
		t.Fatalf("RunPageWithOptions() error = %v; want local Git integration requirement", err)
	}
	select {
	case <-requests:
		t.Fatal("page was fetched despite invalid GitHub configuration")
	default:
	}
}

func TestRunPageRejectsInvalidSourceLayoutBeforeFetching(t *testing.T) {
	requests := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	if err := RunPageWithOptions(context.Background(), site, page, t.TempDir(), RunOptions{
		SourceLayout: "invalid",
	}); err == nil || !strings.Contains(err.Error(), "invalid source layout") {
		t.Fatalf("invalid source layout error = %v", err)
	}
	select {
	case <-requests:
		t.Fatal("invalid source layout triggered a page request")
	default:
	}
}

func TestRunPagesWithOptionsRespectsConcurrencyLimit(t *testing.T) {
	const pageCount = 4
	t.Setenv("GIT_AUTHOR_NAME", "Archive Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "archive-test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Archive Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "archive-test@example.invalid")

	var active atomic.Int32
	var peak atomic.Int32
	entered := make(chan struct{}, pageCount)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		current := active.Add(1)
		for {
			observed := peak.Load()
			if current <= observed || peak.CompareAndSwap(observed, current) {
				break
			}
		}
		entered <- struct{}{}
		<-release
		active.Add(-1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><page-meta data-internal-page-name="Home"></page-meta></head></html>`))
	}))
	defer server.Close()

	pages := make([]registry.Page, pageCount)
	pageNames := registry.PageNameMap{}
	for index := range pages {
		page := registry.Page{
			Key:           fmt.Sprintf("page-%d", index),
			URL:           fmt.Sprintf("%s/%d", server.URL, index),
			AccessProfile: registry.Unauthenticated,
		}
		pages[index] = page
		pageNames.Entries = append(pageNames.Entries, registry.PageNameEntry{
			URL:                     page.URL,
			Profiles:                []string{page.AccessProfile},
			ExpectedControlPageName: "Home",
		})
	}
	parsedServerURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	site, err := registry.New(registry.Definition{
		AllowedPageDomains:  []string{parsedServerURL.Hostname()},
		AllowedAssetDomains: []string{parsedServerURL.Hostname()},
		Pages:               testPageDefinitions(pages),
	}, pageNames)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	archiveRoot := t.TempDir()
	go func() {
		done <- RunPagesWithOptions(context.Background(), site, site.EnabledPages(), archiveRoot, RunOptions{
			GitIntegrationEnabled: true,
		}, 2)
	}()
	for range 2 {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatal("two page requests did not start concurrently")
		}
	}
	select {
	case <-entered:
		close(release)
		t.Fatal("more than two page requests started before a worker was released")
	default:
	}
	close(release)
	for range pageCount - 2 {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("remaining page requests did not start after workers were released")
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := peak.Load(); got != 2 {
		t.Fatalf("peak concurrent page requests = %d; want 2", got)
	}
	if status := string(gitTestOutput(t, archiveRoot, "status", "--porcelain")); !strings.Contains(status, "?? state/") {
		t.Fatalf("Git worktree after concurrent commits = %q; want local untracked states", status)
	}
	if commits := strings.TrimSpace(string(gitTestOutput(t, archiveRoot, "rev-list", "--count", "HEAD"))); commits != "1" {
		t.Fatalf("concurrent batch commit count = %q; want 1", commits)
	}
}

func TestRunPagesBatchModeFetchesPagesBeforeBundleDependencyWaves(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	pageRequests := map[string]bool{}
	allPagesFetchedBeforeAssets := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.Path)
		switch r.URL.Path {
		case "/one", "/two":
			pageRequests[r.URL.Path] = true
		default:
			if !pageRequests["/one"] || !pageRequests["/two"] {
				allPagesFetchedBeforeAssets = false
			}
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/one":
			_, _ = w.Write([]byte(`<script src="/one.js"></script>`))
		case "/two":
			_, _ = w.Write([]byte(`<link rel="stylesheet" href="/two.css">`))
		case "/one.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(`import('/one-dep.js');`))
		case "/two.css":
			w.Header().Set("Content-Type", "text/css")
			_, _ = w.Write([]byte(`@import "/two-dep.css";`))
		default:
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(`export {};`))
		}
	}))
	defer server.Close()

	pages := []registry.Page{
		{Key: "one", URL: server.URL + "/one", AccessProfile: registry.Unauthenticated},
		{Key: "two", URL: server.URL + "/two", AccessProfile: registry.Unauthenticated},
	}
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	site, err := registry.New(registry.Definition{
		AllowedPageDomains:  []string{serverURL.Hostname()},
		AllowedAssetDomains: []string{serverURL.Hostname()},
		Pages:               testPageDefinitions(pages),
	}, registry.PageNameMap{})
	if err != nil {
		t.Fatal(err)
	}

	if err := RunPagesWithOptions(context.Background(), site, pages, t.TempDir(), RunOptions{
		BatchMode: true,
		Limits:    CrawlLimits{MaxAssetConcurrency: 1},
	}, 2); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !allPagesFetchedBeforeAssets {
		t.Fatalf("asset fetch began before both pages were fetched: %v", requests)
	}
	positions := make(map[string]int, len(requests))
	for index, request := range requests {
		positions[request] = index
	}
	for _, path := range []string{"/one.js", "/two.css", "/one-dep.js", "/two-dep.css"} {
		if _, exists := positions[path]; !exists {
			t.Errorf("missing request %s in %v", path, requests)
		}
	}
	lastRoot := max(positions["/one.js"], positions["/two.css"])
	firstDependency := min(positions["/one-dep.js"], positions["/two-dep.css"])
	if firstDependency < lastRoot {
		t.Fatalf("recursive dependencies were fetched before all roots: %v", requests)
	}
}

func TestRunPagesSharesAssetsWithinSecurityBoundaries(t *testing.T) {
	t.Setenv("ROBLOX_AUTH_COOKIE", "secret-cookie")
	pages := []registry.Page{
		{Key: "a", URL: "https://www.roblox.com/a", AccessProfile: registry.Unauthenticated, Locale: "en"},
		{Key: "b", URL: "https://www.roblox.com/b", AccessProfile: registry.Unauthenticated, Locale: "en"},
		{Key: "c", URL: "https://www.roblox.com/c", AccessProfile: registry.Unauthenticated, Locale: "fr"},
		{Key: "d", URL: "https://www.roblox.com/d", AccessProfile: registry.Authenticated, Locale: "en"},
	}
	site, err := registry.New(registry.Definition{
		AllowedPageDomains:  []string{"www.roblox.com"},
		AllowedAssetDomains: []string{"js.rbxcdn.com"},
		Pages:               testPageDefinitions(pages),
	}, registry.PageNameMap{})
	if err != nil {
		t.Fatal(err)
	}
	var bundleRequests, mapRequests atomic.Int32
	previous := crawlerhttp.Client().HTTPClient.Transport
	crawlerhttp.Client().HTTPClient.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		var body, contentType string
		switch request.URL.Host {
		case "www.roblox.com":
			body = `<html><head><meta name="page-meta" data-internal-page-name="Home"><script src="https://js.rbxcdn.com/app.js"></script></head></html>`
			contentType = "text/html"
		case "js.rbxcdn.com":
			if request.Header.Get("Cookie") != "" {
				t.Error("authentication cookie sent to asset CDN")
			}
			if request.URL.Path == "/app.js" {
				bundleRequests.Add(1)
				body = "//# sourceMappingURL=app.js.map"
				contentType = "application/javascript"
			} else {
				mapRequests.Add(1)
				body = `{"version":3,"sources":["src/test.ts"],"sourcesContent":["content"],"mappings":""}`
				contentType = "application/json"
			}
		default:
			t.Errorf("unexpected request host %q", request.URL.Host)
		}
		return &http.Response{
			StatusCode: http.StatusOK, Request: request,
			Header: http.Header{"Content-Type": []string{contentType}},
			Body:   io.NopCloser(strings.NewReader(body)),
		}, nil
	})
	defer func() { crawlerhttp.Client().HTTPClient.Transport = previous }()
	root := t.TempDir()
	for batch := int32(1); batch <= 2; batch++ {
		if err := RunPagesWithOptions(context.Background(), site, pages, root, RunOptions{}, 4); err != nil {
			t.Fatal(err)
		}
		if bundleRequests.Load() != 3 || mapRequests.Load() != 3 {
			t.Fatalf("batch %d: bundle requests=%d map requests=%d; want 3 each", batch, bundleRequests.Load(), mapRequests.Load())
		}
		for _, page := range pages {
			state, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
			if err != nil || state == nil {
				t.Fatalf("state for %s/%s = %#v, %v", page.Key, page.AccessProfile, state, err)
			}
			metadata := readSnapshotMetadataForCrawl(t, root, state.LastSuccessfulCrawlID)
			if len(metadata.Bundles) != 1 || metadata.SourceTreeStatus != "complete" {
				t.Fatalf("page %s capture = %#v", page.Key, metadata)
			}
		}
	}
}

func TestSharedAssetFetchRespectsValidatorsAndDoesNotCacheFailures(t *testing.T) {
	shared := newSharedAssetFetches()
	var calls int
	fetch := func(status string) func() assetFlightResult {
		return func() assetFlightResult {
			calls++
			return assetFlightResult{resource: fetchedResource{Status: status}}
		}
	}
	headers := make(http.Header)
	headers.Set("If-None-Match", `"first"`)
	first := sharedAssetKey("https://cdn.example/a.js", registry.Unauthenticated, "", headers, 100)
	headers.Set("If-None-Match", `"second"`)
	second := sharedAssetKey("https://cdn.example/a.js", registry.Unauthenticated, "", headers, 100)
	if result := shared.fetch(context.Background(), first, fetch("not_modified")); result.resource.Status != "not_modified" {
		t.Fatal("first conditional request did not succeed")
	}
	shared.fetch(context.Background(), first, fetch("failed"))
	shared.fetch(context.Background(), second, fetch("failed"))
	shared.fetch(context.Background(), second, fetch("archived"))
	if calls != 3 {
		t.Fatalf("fetch calls = %d; want separate validators, a cache hit, and a retry after failure", calls)
	}
}

func TestRunPageRecordsHTTPFailureWithoutAdvancingState(t *testing.T) {
	var requestCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount.Add(1)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	archiveRoot := t.TempDir()
	err := RunPage(context.Background(), site, page, archiveRoot)
	if err == nil || !strings.Contains(err.Error(), "returned HTTP status 401") {
		t.Fatalf("RunPage() error = %v; want HTTP 401 failure", err)
	}
	if got := requestCount.Load(); got != 1 {
		t.Fatalf("page request count = %d; authorization failure should not retry", got)
	}

	state, err := archive.ReadPageState(archiveRoot, page.Key, page.AccessProfile)
	if err != nil || state != nil {
		t.Fatalf("page state after failed run = %#v, %v; want no successful state", state, err)
	}
	failurePaths, err := filepath.Glob(filepath.Join(
		archiveRoot, "failures", page.Key, page.AccessProfile, "*.json",
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(failurePaths) != 1 {
		t.Fatalf("failure manifests = %v; want exactly one", failurePaths)
	}
	contents, err := os.ReadFile(failurePaths[0])
	if err != nil {
		t.Fatal(err)
	}
	var failure archive.PageRunFailure
	if err := json.Unmarshal(contents, &failure); err != nil {
		t.Fatal(err)
	}
	if failure.RegistryKey != page.Key || failure.AccessProfile != page.AccessProfile ||
		failure.RequestedURL != server.URL || !strings.Contains(failure.Error, "returned HTTP status 401") {
		t.Fatalf("failure manifest = %#v", failure)
	}
}

func TestRunPageHonorsExpectedHTTPStatus(t *testing.T) {
	for _, test := range []struct {
		name           string
		expectedStatus int
		actualStatus   int
		wantErr        bool
	}{
		{"configured server error", http.StatusInternalServerError, http.StatusInternalServerError, false},
		{"unexpected success", http.StatusInternalServerError, http.StatusOK, true},
		{"default success", 0, http.StatusOK, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requestCount atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requestCount.Add(1)
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(test.actualStatus)
				_, _ = w.Write([]byte("<html><body>response</body></html>"))
			}))
			defer server.Close()
			page := registry.Page{
				Key: "test-page", URL: server.URL, AccessProfile: registry.Unauthenticated,
				ExpectedStatusCode: test.expectedStatus,
			}
			serverURL, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			site, err := registry.New(registry.Definition{
				AllowedPageDomains:  []string{serverURL.Hostname()},
				AllowedAssetDomains: []string{serverURL.Hostname()},
				Pages:               testPageDefinitions([]registry.Page{page}),
			}, registry.PageNameMap{})
			if err != nil {
				t.Fatal(err)
			}
			archiveRoot := t.TempDir()
			err = RunPage(context.Background(), site, site.EnabledPages()[0], archiveRoot)
			if (err != nil) != test.wantErr {
				t.Fatalf("RunPage() error = %v; wantErr %t", err, test.wantErr)
			}
			if got := requestCount.Load(); got != 1 {
				t.Fatalf("page request count = %d; expected response should not be retried", got)
			}
			if test.wantErr {
				if !strings.Contains(err.Error(), "expected 500") {
					t.Fatalf("RunPage() error = %v; want expected-status mismatch", err)
				}
				return
			}
			_, metadata := readSnapshotMetadata(t, archiveRoot)
			if metadata.ResponseStatus != test.actualStatus {
				t.Fatalf("metadata response status = %d; want %d", metadata.ResponseStatus, test.actualStatus)
			}
		})
	}
}

func TestRunPageArchivesMissingIdentityAsMisc(t *testing.T) {
	rawHTML := []byte("<html><head><title>Legacy</title></head><body>legacy page</body></html>")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(rawHTML)
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err != nil {
		t.Fatal(err)
	}

	snapshotPath, metadata := readSnapshotMetadata(t, archiveRoot)
	if !strings.Contains(snapshotPath, filepath.Join("misc-pages", "test_page", page.AccessProfile, page.Key)) {
		t.Fatalf("misc snapshot path = %q", snapshotPath)
	}
	if metadata.IdentityClassification != archive.IdentityMisc || metadata.ObservedInternalPageName != "" {
		t.Fatalf("misc identity metadata = %#v", metadata)
	}
	if metadata.IdentityDiagnostic == "" {
		t.Fatal("misc snapshot should retain the missing-identity diagnostic")
	}
}

func gitTestOutput(t *testing.T, root string, args ...string) []byte {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", root}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
	return output
}

func TestRunPageFetchesWildcardAssetThroughRedirect(t *testing.T) {
	var requests atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte("window.bundle = true;"))
	}))
	defer destination.Close()
	destinationURL := strings.Replace(destination.URL, "127.0.0.1", "localhost", 1) + "/bundle.js"
	pageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bundle.js" {
			http.Redirect(w, r, destinationURL, http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><script src="/bundle.js"></script></head></html>`))
	}))
	defer pageServer.Close()
	page := registry.Page{Key: "test-page", URL: pageServer.URL, AccessProfile: registry.Unauthenticated}
	site, err := registry.New(registry.Definition{
		AllowedPageDomains:  []string{"127.0.0.1"},
		AllowedAssetDomains: []string{"*"},
		Pages:               testPageDefinitions([]registry.Page{page}),
	}, registry.PageNameMap{})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := RunPage(context.Background(), site, page, root); err != nil {
		t.Fatal(err)
	}
	_, metadata := readSnapshotMetadata(t, root)
	if requests.Load() != 1 || len(metadata.Bundles) != 1 || metadata.Bundles[0].FetchStatus != "archived" ||
		metadata.Bundles[0].ResponseURL != destinationURL {
		t.Fatalf("wildcard redirect requests=%d bundles=%#v", requests.Load(), metadata.Bundles)
	}
}

func TestRunPageFetchesAndArchivesOnlyAllowlistedBundles(t *testing.T) {
	bundleRequests := make(chan struct{}, 1)
	offsiteRequests := make(chan struct{}, 1)
	var offsiteURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			bundleRequests <- struct{}{}
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte("window.bundle = true;"))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<html><head>
			<script src="/app.js" data-bundlename="HomeBundle" data-bundle-source="home"></script>
			<script src="/app.js" data-bundlename="NavigationBundle" data-bundle-source="navigation"></script>
			<script src="%s"></script>
		</head></html>`, offsiteURL)
	}))
	defer server.Close()

	offsite := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		offsiteRequests <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer offsite.Close()
	offsiteAddress, err := url.Parse(offsite.URL)
	if err != nil {
		t.Fatal(err)
	}
	offsiteURL = "http://localhost:" + offsiteAddress.Port() + "/external.js"

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err != nil {
		t.Fatalf("RunPage() should succeed while excluding disallowed hosts: %v", err)
	}

	_, metadata := readSnapshotMetadata(t, archiveRoot)
	if metadata.BundleDiscoveryStatus != "complete" || len(metadata.BundleReferences) != 2 {
		t.Fatalf("bundle discovery metadata = %#v", metadata)
	}
	if metadata.BundleCaptureStatus != "complete" || len(metadata.Bundles) != 2 {
		t.Fatalf("bundle capture metadata = %#v", metadata)
	}
	if metadata.BundleReferences[0].PolicyStatus != "allowed" ||
		strings.Join(metadata.BundleReferences[0].Names, ",") != "HomeBundle,NavigationBundle" ||
		strings.Join(metadata.BundleReferences[0].Sources, ",") != "home,navigation" {
		t.Fatalf("merged bundle reference = %#v", metadata.BundleReferences[0])
	}
	if metadata.BundleReferences[1].PolicyStatus != "excluded" {
		t.Fatalf("offsite bundle policy status = %#v; want excluded", metadata.BundleReferences[1])
	}
	select {
	case <-bundleRequests:
	case <-time.After(time.Second):
		t.Fatal("allowed bundle was not fetched")
	}
	select {
	case <-bundleRequests:
		t.Fatal("duplicate bundle URL was fetched more than once")
	default:
	}
	select {
	case <-offsiteRequests:
		t.Fatal("disallowed bundle host received a request")
	default:
	}
	allowedBundle, ok := findBundleByURL(metadata.Bundles, server.URL+"/app.js")
	if !ok || allowedBundle.FetchStatus != "archived" || allowedBundle.ArchivePath == "" {
		t.Fatalf("allowed bundle result = %#v, found=%t", allowedBundle, ok)
	}
	if _, err := os.Stat(filepath.Join(archiveRoot, filepath.FromSlash(allowedBundle.ArchivePath))); err != nil {
		t.Fatalf("archived bundle is missing: %v", err)
	}
	offsiteBundle, ok := findBundleByURL(metadata.Bundles, offsiteURL)
	if !ok || offsiteBundle.FetchStatus != "excluded" {
		t.Fatalf("offsite bundle result = %#v; want excluded", offsiteBundle)
	}
	state, err := archive.ReadPageState(archiveRoot, page.Key, page.AccessProfile)
	if err != nil || state == nil {
		t.Fatalf("page state = %#v, %v; want successful state despite excluded script", state, err)
	}
}

func TestRunPageCapturesCSSImportsAndSourceMaps(t *testing.T) {
	requests := make(map[string]int)
	var requestMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestMu.Lock()
		requests[r.URL.Path]++
		requestMu.Unlock()
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><link rel="stylesheet" href="/site.css"></head></html>`))
		case "/site.css":
			w.Header().Set("Content-Type", "text/css")
			_, _ = w.Write([]byte(`@import "./nested.css"; /*# sourceMappingURL=site.css.map */ body { color: red; }`))
		case "/nested.css":
			w.Header().Set("Content-Type", "text/css")
			_, _ = w.Write([]byte(`body { background: white; }`))
		case "/site.css.map":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":3,"sources":["src/site.css"],"sourcesContent":["body { color: red; }"],"mappings":""}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	archiveRoot := t.TempDir()
	if err := RunPageWithOptions(context.Background(), site, page, archiveRoot, RunOptions{
		DownloadRobloxSources: true,
	}); err != nil {
		t.Fatalf("RunPage() error = %v", err)
	}

	_, metadata := readSnapshotMetadata(t, archiveRoot)
	if metadata.BundleCaptureStatus != "complete" || len(metadata.Bundles) != 2 {
		t.Fatalf("bundle capture metadata = %#v", metadata.Bundles)
	}
	if len(metadata.BundleReferences) != 1 || metadata.BundleReferences[0].AssetType != "css" {
		t.Fatalf("stylesheet reference metadata = %#v", metadata.BundleReferences)
	}
	for _, wantURL := range []string{"/site.css", "/nested.css"} {
		bundle, ok := findBundleByURL(metadata.Bundles, server.URL+wantURL)
		if !ok {
			t.Fatalf("CSS bundle %q is missing from %#v", wantURL, metadata.Bundles)
		}
		if bundle.AssetType != "css" || bundle.FetchStatus != "archived" ||
			!strings.HasSuffix(bundle.ArchivePath, "bundle.css") ||
			bundle.URL != server.URL+wantURL {
			t.Fatalf("CSS bundle %q = %#v", wantURL, bundle)
		}
		if _, err := os.Stat(filepath.Join(archiveRoot, filepath.FromSlash(bundle.ArchivePath))); err != nil {
			t.Fatalf("CSS bundle file missing: %v", err)
		}
	}
	siteCSS, ok := findBundleByURL(metadata.Bundles, server.URL+"/site.css")
	if !ok || len(siteCSS.SourceMaps) != 1 ||
		siteCSS.SourceMaps[0].FetchStatus != "archived" ||
		siteCSS.SourceMaps[0].ParseStatus != "parsed" {
		t.Fatalf("CSS source map metadata = %#v", siteCSS.SourceMaps)
	}
	requestMu.Lock()
	defer requestMu.Unlock()
	if requests["/site.css"] != 1 || requests["/nested.css"] != 1 || requests["/site.css.map"] != 1 {
		t.Fatalf("CSS requests = %#v; want one fetch per stylesheet and source map", requests)
	}
}

func TestRunPageDownloadsRobloxBundleSources(t *testing.T) {
	requests := make(map[string]int)
	var requestMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestMu.Lock()
		requests[r.URL.Path]++
		requestMu.Unlock()
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><script src="/bundle.js" data-bundlename="MarkupName"></script></head></html>`))
		case "/bundle.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(`;// bundle: pageEnd___6794ac29c438811f1d8dcb8b52bffe01_m
;// files: ~/Generated/js/translations.js, /root.js, utilities/dialog.js, missing.js, ~/Generated/js/translations.js
var Roblox = Roblox || {};
`))
		case "/Generated/js/translations.js":
			_, _ = w.Write([]byte("window.translation = true;"))
		case "/root.js":
			_, _ = w.Write([]byte("window.rootSource = true;"))
		case "/js/utilities/dialog.js":
			_, _ = w.Write([]byte("window.dialog = true;"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	archiveRoot := t.TempDir()
	if err := RunPageWithOptions(context.Background(), site, page, archiveRoot, RunOptions{
		DownloadRobloxSources: true,
	}); err != nil {
		t.Fatalf("RunPage() error = %v", err)
	}

	_, metadata := readSnapshotMetadata(t, archiveRoot)
	if len(metadata.Bundles) != 1 || metadata.Bundles[0].BundleName != "pageEnd" ||
		metadata.Bundles[0].BundleKey != "pageEnd___6794ac29c438811f1d8dcb8b52bffe01_m" ||
		!strings.HasPrefix(metadata.Bundles[0].ArchivePath, filepath.Join("bundles", metadata.Bundles[0].BundleKey)) {
		t.Fatalf("bundle archive key = %#v; want detected source identifier", metadata.Bundles)
	}
	if metadata.SourceTreeStatus != "complete" {
		t.Fatalf("source tree status = %q; want complete", metadata.SourceTreeStatus)
	}
	sourceTree := filepath.Join(archiveRoot, filepath.FromSlash(metadata.SourceTreePath), "files")
	for sourcePath, want := range map[string]string{
		"Generated/js/translations.js": "window.translation = true;",
		"root.js":                      "window.rootSource = true;",
		"js/utilities/dialog.js":       "window.dialog = true;",
	} {
		content, err := os.ReadFile(filepath.Join(sourceTree, filepath.FromSlash(sourcePath)))
		if err != nil || string(content) != want {
			t.Errorf("source %q = %q, %v; want %q", sourcePath, content, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(sourceTree, "js", "missing.js")); !os.IsNotExist(err) {
		t.Errorf("404 source should be skipped; stat error = %v", err)
	}

	requestMu.Lock()
	defer requestMu.Unlock()
	for sourceURL, count := range map[string]int{
		"/Generated/js/translations.js": 1,
		"/root.js":                      1,
		"/js/utilities/dialog.js":       1,
		"/js/missing.js":                1,
	} {
		if requests[sourceURL] != count {
			t.Errorf("request count for %q = %d; want %d", sourceURL, requests[sourceURL], count)
		}
	}
}

func TestRunPageDoesNotDownloadRobloxSourcesByDefault(t *testing.T) {
	var sourceRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`<html><head><script src="/bundle.js"></script></head></html>`))
		case "/bundle.js":
			_, _ = w.Write([]byte(`;// bundle: pageEnd___6794ac29c438811f1d8dcb8b52bffe01_m
;// files: source.js
var Roblox = Roblox || {};
`))
		case "/js/source.js":
			sourceRequests.Add(1)
			_, _ = w.Write([]byte("window.source = true;"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err != nil {
		t.Fatalf("RunPage() error = %v", err)
	}
	if got := sourceRequests.Load(); got != 0 {
		t.Fatalf("source requests = %d; want zero by default", got)
	}
	_, metadata := readSnapshotMetadata(t, archiveRoot)
	if len(metadata.Bundles) != 1 || metadata.Bundles[0].BundleName != "pageEnd" ||
		metadata.Bundles[0].BundleKey != "pageEnd___6794ac29c438811f1d8dcb8b52bffe01_m" {
		t.Fatalf("bundle name without source downloads = %#v; want detected name pageEnd", metadata.Bundles)
	}
}

func TestRobloxSourceFileReferenceRejectsUnsafePaths(t *testing.T) {
	pageURL, err := url.Parse("https://www.roblox.com/request-error")
	if err != nil {
		t.Fatal(err)
	}
	for _, rawPath := range []string{
		"../../outside.js",
		"~/../../outside.js",
		"/../outside.js",
		"//other.example/source.js",
		"source.js?query=1",
		`source\windows.js`,
	} {
		if _, _, err := robloxSourceFileReference(pageURL, rawPath); err == nil {
			t.Errorf("robloxSourceFileReference(%q) error = nil; want unsafe path rejected", rawPath)
		}
	}
}

func TestRunPageHonorsConfiguredCrawlLimits(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><script src="/a.js"></script><script src="/b.js"></script><script src="/c.js"></script></head></html>`))
		case strings.HasSuffix(request.URL.Path, ".js"):
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprintf(w, "//# sourceMappingURL=%s.map\n", request.URL.Path)
		case strings.HasSuffix(request.URL.Path, ".js.map"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":3,"sources":["src/test.ts"],"sourcesContent":["test"],"mappings":""}`))
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)

	for _, test := range []struct {
		name        string
		limits      CrawlLimits
		wantErr     bool
		wantBundles int
	}{
		{"discovery limited", CrawlLimits{MaxBundleReferencesPerPage: 2, MaxAssetsPerRun: 6}, true, 2},
		{"requests limited", CrawlLimits{MaxBundleReferencesPerPage: 3, MaxAssetsPerRun: 5}, true, 3},
		{"response size limited", CrawlLimits{MaxBundleReferencesPerPage: 3, MaxAssetsPerRun: 6, MaxAssetResponseBytes: 5}, true, 3},
		{"run size limited", CrawlLimits{MaxBundleReferencesPerPage: 3, MaxAssetsPerRun: 6, MaxAssetRunBytes: 5}, true, 3},
		{"zero limits are unlimited", CrawlLimits{ZeroMeansUnlimited: true}, false, 3},
		{"sufficient bounds", CrawlLimits{MaxBundleReferencesPerPage: 3, MaxAssetsPerRun: 6, MaxAssetResponseBytes: 1024, MaxAssetRunBytes: 1024}, false, 3},
		{"committed memory cap", CrawlLimits{MaxBundleReferencesPerPage: 3, MaxAssetsPerRun: 6, MaxAssetRunBytes: 1024, MaxCommittedMemoryBytes: 4 << 20}, false, 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			err := RunPageWithOptions(context.Background(), site, page, root, RunOptions{Limits: test.limits})
			if (err != nil) != test.wantErr {
				t.Fatalf("RunPageWithOptions() error = %v; wantErr %t", err, test.wantErr)
			}
			_, metadata := readSnapshotMetadata(t, root)
			if len(metadata.Bundles) != test.wantBundles {
				t.Fatalf("bundle observations = %d; want %d", len(metadata.Bundles), test.wantBundles)
			}
			state, stateErr := archive.ReadPageState(root, page.Key, page.AccessProfile)
			if stateErr != nil || (state == nil) != test.wantErr {
				t.Fatalf("page state = %#v, %v; want success=%t", state, stateErr, !test.wantErr)
			}
		})
	}
	if err := RunPageWithOptions(context.Background(), site, page, t.TempDir(), RunOptions{
		Limits: CrawlLimits{MaxAssetsPerRun: -1},
	}); err == nil {
		t.Fatal("negative limits should be rejected")
	}
	if err := RunPageWithOptions(context.Background(), site, page, t.TempDir(), RunOptions{
		Limits: CrawlLimits{MaxAssetConcurrency: -1},
	}); err == nil {
		t.Fatal("negative asset concurrency should be rejected")
	}
	if err := RunPageWithOptions(context.Background(), site, page, t.TempDir(), RunOptions{
		Limits: CrawlLimits{MaxCommittedMemoryBytes: -1},
	}); err == nil {
		t.Fatal("negative committed-memory limit should be rejected")
	}
}

func TestZeroAssetLimitsRemainUnlimitedDuringFetch(t *testing.T) {
	const assetBody = "unbounded asset response"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(assetBody))
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	limits, err := (CrawlLimits{MaxAssetConcurrency: 1, ZeroMeansUnlimited: true}).resolved()
	if err != nil {
		t.Fatal(err)
	}
	if limits.MaxAssetsPerRun != 0 || limits.MaxBundleReferencesPerPage != 0 ||
		limits.MaxAssetResponseBytes != 0 || limits.MaxAssetRunBytes != 0 {
		t.Fatalf("zero crawl limits resolved to %#v; want unlimited limits preserved", limits)
	}
	if countLimitReached(0, 1000) || byteLimitReached(0, 1<<40) {
		t.Fatal("zero limits should not be reached")
	}
	if content, err := readWithLimit(strings.NewReader(assetBody), 0); err != nil || string(content) != assetBody {
		t.Fatalf("readWithLimit(..., 0) = %q, %v; want full response", content, err)
	}

	pageURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	budget := newAssetCaptureBudget(limits)
	budget.requests = maxAssetsPerRun
	budget.totalBytes = maxAssetRunBytes
	resource := fetchAsset(context.Background(), site, page, pageURL, nil, server.URL+"/asset", budget, nil)
	if resource.Status != "archived" || string(resource.Content) != assetBody {
		t.Fatalf("fetchAsset() = %#v; want full unlimited response", resource)
	}
	if requests.Load() != 1 || budget.requests != maxAssetsPerRun+1 ||
		budget.totalBytes != maxAssetRunBytes+int64(len(assetBody)) {
		t.Fatalf("asset budget requests=%d, bytes=%d; want request and byte limits exceeded", budget.requests, budget.totalBytes)
	}
}

func TestRunPageRecursivelyArchivesBundlesSourceMapsAndRecoveredSources(t *testing.T) {
	requests := make(map[string]int)
	var requestMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestMu.Lock()
		requests[r.URL.Path]++
		requestMu.Unlock()
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><script src="/entry.js"></script></head></html>`))
		case "/entry.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte("import('./chunk.js');\n//# sourceMappingURL=entry.js.map\n"))
		case "/chunk.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte("import('/entry.js');\n//# sourceMappingURL=chunk.js.map\n"))
		case "/entry.js.map":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":3,"sources":["src/shared.ts"],"sourcesContent":["entry source"],"mappings":""}`))
		case "/chunk.js.map":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":3,"sources":["src/shared.ts","src/chunk.ts"],"sourcesContent":["chunk source","chunk-only source"],"mappings":""}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err != nil {
		t.Fatal(err)
	}

	_, metadata := readSnapshotMetadata(t, archiveRoot)
	if metadata.BundleCaptureStatus != "complete" || len(metadata.Bundles) != 2 {
		t.Fatalf("recursive bundle metadata = %#v", metadata.Bundles)
	}
	if metadata.SourceTreeStatus != "complete" || metadata.SourceTreePath == "" {
		t.Fatalf("source-tree metadata = %#v", metadata)
	}
	if metadata.Bundles[0].SourceMapStatus != "complete" || metadata.Bundles[1].SourceMapStatus != "complete" {
		t.Fatalf("source-map statuses = %q, %q", metadata.Bundles[0].SourceMapStatus, metadata.Bundles[1].SourceMapStatus)
	}
	for _, path := range []string{"/entry.js", "/chunk.js", "/entry.js.map", "/chunk.js.map"} {
		requestMu.Lock()
		count := requests[path]
		requestMu.Unlock()
		if count != 1 {
			t.Errorf("request count for %s = %d; want one", path, count)
		}
	}

	for _, archivedBundle := range metadata.Bundles {
		if len(archivedBundle.SourceMaps) != 1 || archivedBundle.SourceMaps[0].ArchivePath == "" {
			t.Errorf("source map was not archived with bundle %q: %#v", archivedBundle.URL, archivedBundle.SourceMaps)
			continue
		}
		if _, err := os.Stat(filepath.Join(archiveRoot, filepath.FromSlash(archivedBundle.SourceMaps[0].ArchivePath))); err != nil {
			t.Errorf("raw source map for %q is missing: %v", archivedBundle.URL, err)
		}
	}

	sourceTree := filepath.Join(archiveRoot, filepath.FromSlash(metadata.SourceTreePath))
	var recovered []archive.RecoveredSourceMetadata
	sourceMetadata, err := os.ReadFile(filepath.Join(sourceTree, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(sourceMetadata, &recovered); err != nil {
		t.Fatal(err)
	}
	if len(recovered) != 3 {
		t.Fatalf("recovered source versions = %d; want two shared.ts versions and chunk.ts", len(recovered))
	}
	sharedVersions := 0
	for _, source := range recovered {
		if source.SourcePath == "src/shared.ts" {
			sharedVersions++
		}
	}
	if sharedVersions != 2 {
		t.Fatalf("shared source versions = %d; want conflicting contents retained", sharedVersions)
	}
}

func TestRunPageArchivesInlineSourceMaps(t *testing.T) {
	const sourceMap = `{"version":3,"sources":["src/style.scss"],"sourcesContent":["inline source"],"mappings":""}`
	base64Map := "data:application/json;base64," + base64.StdEncoding.EncodeToString([]byte(sourceMap))
	escapedMap := "data:application/json;charset=utf-8," + url.PathEscape(sourceMap)
	for _, tt := range []struct {
		name, bundle string
	}{
		{"base64", "//# sourceMappingURL=" + base64Map},
		{"percent encoded", "//# sourceMappingURL=" + escapedMap},
		{"embedded css", `var css = "style\n/*# sourceMappingURL=` + base64Map + ` */";`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				switch r.URL.Path {
				case "/":
					w.Header().Set("Content-Type", "text/html")
					_, _ = w.Write([]byte(`<html><head><script src="/entry.js"></script></head></html>`))
				case "/entry.js":
					w.Header().Set("Content-Type", "application/javascript")
					_, _ = w.Write([]byte(tt.bundle))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			site, page := testRegistry(t, server.URL, registry.Unauthenticated, "", false)
			root := t.TempDir()
			if err := RunPage(context.Background(), site, page, root); err != nil {
				t.Fatal(err)
			}
			if requests.Load() != 2 {
				t.Fatalf("HTTP requests = %d; inline maps must not be fetched", requests.Load())
			}
			_, metadata := readSnapshotMetadata(t, root)
			if metadata.SourceTreeStatus != "complete" || len(metadata.Bundles) != 1 || len(metadata.Bundles[0].SourceMaps) != 1 {
				t.Fatalf("inline source-map capture = %#v", metadata.Bundles)
			}
			archived := metadata.Bundles[0].SourceMaps[0]
			if !strings.HasPrefix(archived.URL, "inline:sha256:") || archived.FetchStatus != "archived" ||
				archived.ParseStatus != "parsed" || archived.SourceCount != 1 || archived.ResponseStatus != 0 {
				t.Fatalf("inline source-map metadata = %#v", archived)
			}
			content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(archived.ArchivePath)))
			if err != nil || string(content) != sourceMap {
				t.Fatalf("archived source map = %q, %v", content, err)
			}
			tree := filepath.Join(root, filepath.FromSlash(metadata.SourceTreePath))
			source, err := os.ReadFile(filepath.Join(tree, "files", "src", "style.scss"))
			if err != nil || string(source) != "inline source" {
				t.Fatalf("recovered inline source = %q, %v", source, err)
			}
		})
	}
}

func TestDecodeInlineSourceMapRejectsInvalidOrOversizedData(t *testing.T) {
	for _, tt := range []struct {
		data, wantError string
		limit           int64
	}{
		{"data:application/json;base64,%%", "inline source-map data URL is invalid", 100},
		{"data:application/json;base64,!!", "inline source-map data URL is invalid", 100},
		{"data:application/json;base64,e30=", "inline source map exceeded the configured size limit", 1},
	} {
		result := decodeInlineSourceMap(tt.data, tt.limit)
		if result.Status != "failed" || result.Error != tt.wantError {
			t.Errorf("decodeInlineSourceMap(%q) = %#v; want failure %q", tt.data, result, tt.wantError)
		}
	}
}

func TestRunPageRejectsInvalidInlineSourceMap(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><script src="/entry.js"></script></head></html>`))
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte("//# sourceMappingURL=data:application/json;base64,!!"))
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "", false)
	root := t.TempDir()
	if err := RunPage(context.Background(), site, page, root); err == nil {
		t.Fatal("invalid inline source map should make the run incomplete")
	}
	_, metadata := readSnapshotMetadata(t, root)
	if len(metadata.Bundles) != 1 || len(metadata.Bundles[0].SourceMaps) != 1 ||
		metadata.Bundles[0].SourceMaps[0].Error != "inline source-map data URL is invalid" {
		t.Fatalf("invalid inline source-map metadata = %#v", metadata.Bundles)
	}
	if state, err := archive.ReadPageState(root, page.Key, page.AccessProfile); err != nil || state != nil {
		t.Fatalf("invalid inline source map advanced state: %#v, %v", state, err)
	}
}

func TestRunPageDoesNotFetchBundleModuleMetadata(t *testing.T) {
	var unwanted atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><script src="/entry.js"></script></head></html>`))
		case "/entry.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(`var modules={"./internal.js":1}; var debug={fileName:"/src/component.js"};
				var names=["/init.js","/main.min.js"]; filename.indexOf("/captcha.js");
				var endpoint=host+"/index.js"; var internal=r("../../node_modules/tslib/tslib.es6.mjs");
				loadScript("roblox", origin+"/js/roblox.js", callback); import("./chunk.js");`))
		case "/chunk.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(`window.loaded=true;`))
		default:
			unwanted.Add(1)
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "", false)
	root := t.TempDir()
	if err := RunPage(context.Background(), site, page, root); err != nil {
		t.Fatal(err)
	}
	if got := unwanted.Load(); got != 0 {
		t.Fatalf("metadata-only filenames received %d requests", got)
	}
	_, metadata := readSnapshotMetadata(t, root)
	if metadata.BundleCaptureStatus != "complete" || len(metadata.Bundles) != 2 {
		t.Fatalf("bundle capture = %#v", metadata.Bundles)
	}
}

func TestRunPageStillFailsWhenActualNestedBundleIsDenied(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><script src="/entry.js"></script></head></html>`))
		case "/entry.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(`import("./denied.js");`))
		case "/denied.js":
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "", false)
	root := t.TempDir()
	if err := RunPage(context.Background(), site, page, root); err == nil {
		t.Fatal("a denied nested bundle should make the run incomplete")
	}
	_, metadata := readSnapshotMetadata(t, root)
	deniedBundle, ok := findBundleByURL(metadata.Bundles, server.URL+"/denied.js")
	if len(metadata.Bundles) != 2 || !ok || deniedBundle.FetchStatus != "failed" ||
		deniedBundle.ResponseStatus != http.StatusForbidden {
		t.Fatalf("denied nested bundle metadata = %#v", metadata.Bundles)
	}
	state, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
	if err != nil || state != nil {
		t.Fatalf("page state after denied bundle = %#v, %v; want no successful state", state, err)
	}
}

func TestRunPageUsesApprovedSourceMapHostMapping(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusForbidden} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Setenv("ROBLOX_AUTH_COOKIE", "test-cookie")
			const originalURL = "https://sourcemaps.rbxcdn.com/maps/a%2Fb.js.map?version=a%2Fb"
			const retrievalURL = "https://js.rbxcdn.com/maps/a%2Fb.js.map?version=a%2Fb"
			page := registry.Page{Key: "test-page", URL: "https://www.roblox.com/", AccessProfile: registry.Authenticated}
			site, err := registry.New(registry.Definition{
				AllowedPageDomains:  []string{"www.roblox.com"},
				AllowedAssetDomains: []string{"www.roblox.com", "js.rbxcdn.com", "sourcemaps.rbxcdn.com"},
				SourceMapHostMappings: []registry.SourceMapHostMapping{
					{From: "sourcemaps.rbxcdn.com", To: "js.rbxcdn.com"},
				},
				Pages: testPageDefinitions([]registry.Page{page}),
			}, registry.PageNameMap{})
			if err != nil {
				t.Fatal(err)
			}

			var mapRequests int
			transport := crawlerhttp.Client().HTTPClient.Transport
			crawlerhttp.Client().HTTPClient.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
				var body, contentType string
				responseStatus := http.StatusOK
				switch request.URL.String() {
				case "https://www.roblox.com/":
					body = `<html><head><page-meta data-internal-page-name="Home"></page-meta><script src="https://js.rbxcdn.com/app.js"></script></head></html>`
					contentType = "text/html"
				case "https://js.rbxcdn.com/app.js":
					body = "//# sourceMappingURL=" + originalURL + "\n//# sourceMappingURL=" + retrievalURL + "\n"
					contentType = "application/javascript"
				case retrievalURL:
					mapRequests++
					responseStatus = status
					body = `{"version":3,"sources":["src/main.ts"],"sourcesContent":["content"],"mappings":""}`
					contentType = "application/json"
				default:
					t.Errorf("unexpected request %q", request.URL.String())
					responseStatus = http.StatusNotFound
				}
				if request.URL.Host == "js.rbxcdn.com" && request.Header.Get("Cookie") != "" {
					t.Error("authentication cookie was sent to the CDN")
				}
				return &http.Response{
					StatusCode: responseStatus,
					Header:     http.Header{"Content-Type": []string{contentType}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    request,
				}, nil
			})
			t.Cleanup(func() { crawlerhttp.Client().HTTPClient.Transport = transport })

			archiveRoot := t.TempDir()
			runErr := RunPage(context.Background(), site, page, archiveRoot)
			if (runErr != nil) != (status != http.StatusOK) {
				t.Fatalf("RunPage() error = %v; status = %d", runErr, status)
			}
			if mapRequests != 1 {
				t.Fatalf("mapped and direct references made %d source-map requests; want one", mapRequests)
			}
			_, metadata := readSnapshotMetadata(t, archiveRoot)
			if len(metadata.Bundles) != 1 || len(metadata.Bundles[0].SourceMaps) != 2 {
				t.Fatalf("source-map metadata = %#v", metadata.Bundles)
			}
			mapped := metadata.Bundles[0].SourceMaps[0]
			direct := metadata.Bundles[0].SourceMaps[1]
			if mapped.URL != originalURL || mapped.RetrievalURL != retrievalURL || direct.URL != retrievalURL || direct.RetrievalURL != "" {
				t.Fatalf("source-map URLs = %#v, %#v", mapped, direct)
			}
			if status == http.StatusOK {
				if mapped.FetchStatus != "archived" || mapped.ArchivePath == "" || metadata.SourceTreeStatus != "complete" {
					t.Fatalf("mapped source-map capture = %#v; source tree = %q", mapped, metadata.SourceTreeStatus)
				}
			} else if mapped.FetchStatus != "failed" || mapped.ResponseStatus != status || metadata.SourceTreeStatus != "partial" {
				t.Fatalf("denied source-map capture = %#v; source tree = %q", mapped, metadata.SourceTreeStatus)
			}
		})
	}
}

func TestRunPageBoundsRecursiveBundleDepth(t *testing.T) {
	var bundleRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><page-meta data-internal-page-name="Home"></page-meta><script src="/entry.js"></script></head></html>`))
			return
		}
		bundleRequests.Add(1)
		w.Header().Set("Content-Type", "application/javascript")
		if r.URL.Path == "/entry.js" {
			_, _ = w.Write([]byte("import('/bundle-1.js');"))
			return
		}
		var index int
		if _, err := fmt.Sscanf(r.URL.Path, "/bundle-%d.js", &index); err != nil {
			http.NotFound(w, r)
			return
		}
		if index <= maxBundleRecursionDepth {
			fmt.Fprintf(w, "import('/bundle-%d.js');", index+1)
		}
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err == nil ||
		!strings.Contains(err.Error(), "incomplete bundle or source-map capture") {
		t.Fatalf("RunPage() error = %v; want bounded partial-capture result", err)
	}

	_, metadata := readSnapshotMetadata(t, archiveRoot)
	if len(metadata.Bundles) != maxBundleRecursionDepth+2 {
		t.Fatalf("bundle observations = %d; want %d including the depth-limited reference", len(metadata.Bundles), maxBundleRecursionDepth+2)
	}
	var depthLimitedBundle *archive.BundleMetadata
	for index := range metadata.Bundles {
		if metadata.Bundles[index].FetchStatus == "skipped" &&
			strings.Contains(metadata.Bundles[index].FetchError, "maximum recursive bundle depth") {
			depthLimitedBundle = &metadata.Bundles[index]
			break
		}
	}
	if depthLimitedBundle == nil {
		t.Fatalf("depth-limited bundle metadata = %#v", metadata.Bundles)
	}
	if got := bundleRequests.Load(); got != maxBundleRecursionDepth+1 {
		t.Fatalf("bundle requests = %d; want %d", got, maxBundleRecursionDepth+1)
	}
	state, err := archive.ReadPageState(archiveRoot, page.Key, page.AccessProfile)
	if err != nil || state != nil {
		t.Fatalf("page state after depth-limited capture = %#v, %v; want no successful state", state, err)
	}
}

func TestRunPageUsesBundleValidatorAndArchives304BodyFromPriorObservation(t *testing.T) {
	requestCount := 0
	var pageVersion atomic.Int32
	pageVersion.Store(1)
	var requestMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<html><head><script src="/app.js"></script></head><body>%d</body></html>`, pageVersion.Load())
			return
		}
		requestMu.Lock()
		requestCount++
		currentRequest := requestCount
		requestMu.Unlock()
		if currentRequest == 1 {
			if got := r.Header.Get("If-None-Match"); got != "" {
				t.Errorf("first request If-None-Match = %q; want empty", got)
			}
			w.Header().Set("Content-Type", "application/javascript")
			w.Header().Set("ETag", `"bundle-v1"`)
			_, _ = w.Write([]byte("window.bundle = 'stable';"))
			return
		}
		if got := r.Header.Get("If-None-Match"); got != `"bundle-v1"` {
			t.Errorf("second request If-None-Match = %q; want stored ETag", got)
		}
		w.Header().Set("ETag", `"bundle-v1"`)
		w.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err != nil {
		t.Fatal(err)
	}
	firstState, err := archive.ReadPageState(archiveRoot, page.Key, page.AccessProfile)
	if err != nil || firstState == nil || len(firstState.BundleValidators) != 1 {
		t.Fatalf("first-run bundle validators = %#v, %v", firstState, err)
	}
	if firstState.BundleValidators[0].ETag != `"bundle-v1"` || firstState.BundleValidators[0].ArchivePath == "" {
		t.Fatalf("persisted bundle validator = %#v", firstState.BundleValidators[0])
	}

	pageVersion.Store(2)
	if err := RunPage(context.Background(), site, page, archiveRoot); err != nil {
		t.Fatal(err)
	}
	secondState, err := archive.ReadPageState(archiveRoot, page.Key, page.AccessProfile)
	if err != nil || secondState == nil {
		t.Fatalf("second-run page state = %#v, %v", secondState, err)
	}
	requestMu.Lock()
	gotRequestCount := requestCount
	requestMu.Unlock()
	if gotRequestCount != 2 {
		t.Fatalf("bundle request count = %d; want two", gotRequestCount)
	}
	metadata := readSnapshotMetadataForCrawl(t, archiveRoot, secondState.LastSuccessfulCrawlID)
	if metadata.BundleCaptureStatus != "complete" || len(metadata.Bundles) != 1 {
		t.Fatalf("304 bundle capture metadata = %#v", metadata.Bundles)
	}
	bundleMetadata := metadata.Bundles[0]
	if bundleMetadata.FetchStatus != "not_modified" || bundleMetadata.ResponseStatus != http.StatusNotModified ||
		bundleMetadata.SHA256 != firstState.BundleValidators[0].SHA256 {
		t.Fatalf("304 bundle metadata = %#v", bundleMetadata)
	}
	body, err := os.ReadFile(filepath.Join(archiveRoot, filepath.FromSlash(bundleMetadata.ArchivePath)))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "window.bundle = 'stable';" {
		t.Fatalf("reused bundle body = %q", body)
	}
	if !isFalseChange(metadata.ChangeSignals.AssetSetChanged) || !isTrueChange(metadata.ChangeSignals.PageContentChanged) ||
		!isTrueChange(metadata.ChangeSignals.Changed) {
		t.Fatalf("page change with unchanged 304 bundle signals = %#v", metadata.ChangeSignals)
	}
	if secondState.BundleValidators[0].ArchivePath != bundleMetadata.ArchivePath {
		t.Fatalf("page state validator points at %q; want latest observation %q", secondState.BundleValidators[0].ArchivePath, bundleMetadata.ArchivePath)
	}
}

func TestRunPageRetriesUnconditionallyWhen304ArchiveContentIsMissing(t *testing.T) {
	var requestCount atomic.Int32
	var pageVersion atomic.Int32
	pageVersion.Store(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<html><head><script src="/app.js"></script></head><body>%d</body></html>`, pageVersion.Load())
			return
		}
		switch requestCount.Add(1) {
		case 1:
			w.Header().Set("Content-Type", "application/javascript")
			w.Header().Set("ETag", `"bundle-v1"`)
			_, _ = w.Write([]byte("window.bundle = 'stable';"))
		case 2:
			if got := r.Header.Get("If-None-Match"); got != `"bundle-v1"` {
				t.Errorf("conditional retry If-None-Match = %q; want stored ETag", got)
			}
			w.Header().Set("ETag", `"bundle-v1"`)
			w.WriteHeader(http.StatusNotModified)
		default:
			if got := r.Header.Get("If-None-Match"); got != "" {
				t.Errorf("unconditional retry If-None-Match = %q; want empty", got)
			}
			w.Header().Set("Content-Type", "application/javascript")
			w.Header().Set("ETag", `"bundle-v1"`)
			_, _ = w.Write([]byte("window.bundle = 'recovered';"))
		}
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	root := t.TempDir()
	if err := RunPage(context.Background(), site, page, root); err != nil {
		t.Fatal(err)
	}
	first, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
	if err != nil || first == nil || len(first.BundleValidators) != 1 {
		t.Fatalf("first page state = %#v, %v", first, err)
	}
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(first.BundleValidators[0].ArchivePath))); err != nil {
		t.Fatal(err)
	}

	pageVersion.Store(2)
	if err := RunPage(context.Background(), site, page, root); err != nil {
		t.Fatal(err)
	}
	if got := requestCount.Load(); got != 3 {
		t.Fatalf("bundle request count = %d; want 3", got)
	}
	second, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
	if err != nil || second == nil {
		t.Fatalf("second page state = %#v, %v", second, err)
	}
	metadata := readSnapshotMetadataForCrawl(t, root, second.LastSuccessfulCrawlID)
	if metadata.BundleCaptureStatus != "complete" || len(metadata.Bundles) != 1 ||
		metadata.Bundles[0].FetchStatus != "archived" || metadata.Bundles[0].ResponseStatus != http.StatusOK {
		t.Fatalf("recovered bundle metadata = %#v", metadata.Bundles)
	}
	body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(metadata.Bundles[0].ArchivePath)))
	if err != nil || string(body) != "window.bundle = 'recovered';" {
		t.Fatalf("recovered bundle body = %q, %v", body, err)
	}
}

func TestRunPageValidatesWeakAndStrongBundleETags(t *testing.T) {
	tests := []struct {
		name        string
		stored      string
		response    string
		wantSuccess bool
		corruptBody bool
	}{
		{"weak to strong", `W/"bundle-v1"`, `"bundle-v1"`, true, false},
		{"strong to weak", `"bundle-v1"`, `W/"bundle-v1"`, true, false},
		{"weak to weak", `W/"bundle-v1"`, `W/"bundle-v1"`, true, false},
		{"no response etag", `W/"bundle-v1"`, "", true, false},
		{"different opaque tags", `W/"bundle-v1"`, `"bundle-v2"`, false, false},
		{"malformed response etag", `W/"bundle-v1"`, `W/W/"bundle-v1"`, false, false},
		{"corrupt archived body", `W/"bundle-v1"`, `"bundle-v1"`, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requestCount atomic.Int32
			var pageVersion atomic.Int32
			pageVersion.Store(1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/" {
					w.Header().Set("Content-Type", "text/html")
					_, _ = fmt.Fprintf(w, `<html><head><script src="/app.js"></script></head><body>%d</body></html>`, pageVersion.Load())
					return
				}
				currentRequest := requestCount.Add(1)
				if currentRequest == 1 {
					w.Header().Set("Content-Type", "application/javascript")
					w.Header().Set("ETag", tt.stored)
					_, _ = w.Write([]byte("window.bundle = 'stable';"))
					return
				}
				if currentRequest == 2 {
					if got := r.Header.Get("If-None-Match"); got != tt.stored {
						t.Errorf("If-None-Match = %q; want %q", got, tt.stored)
					}
				} else if got := r.Header.Get("If-None-Match"); got != "" {
					t.Errorf("unconditional retry If-None-Match = %q; want empty", got)
				}
				if tt.response != "" {
					w.Header().Set("ETag", tt.response)
				}
				w.WriteHeader(http.StatusNotModified)
			}))
			defer server.Close()

			site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
			root := t.TempDir()
			if err := RunPage(context.Background(), site, page, root); err != nil {
				t.Fatal(err)
			}
			first, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
			if err != nil || first == nil || len(first.BundleValidators) != 1 {
				t.Fatalf("first page state = %#v, %v", first, err)
			}
			if tt.corruptBody {
				path := filepath.Join(root, filepath.FromSlash(first.BundleValidators[0].ArchivePath))
				if err := os.WriteFile(path, []byte("corrupt"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			pageVersion.Store(2)
			runErr := RunPage(context.Background(), site, page, root)
			if (runErr == nil) != tt.wantSuccess {
				t.Fatalf("second run error = %v; want success %t", runErr, tt.wantSuccess)
			}
			second, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
			if err != nil || second == nil {
				t.Fatalf("second page state = %#v, %v", second, err)
			}
			if !tt.wantSuccess {
				if second.LastSuccessfulCrawlID != first.LastSuccessfulCrawlID {
					t.Fatal("invalid 304 advanced the last-success state")
				}
				return
			}
			metadata := readSnapshotMetadataForCrawl(t, root, second.LastSuccessfulCrawlID)
			if metadata.BundleCaptureStatus != "complete" || len(metadata.Bundles) != 1 ||
				metadata.Bundles[0].FetchStatus != "not_modified" ||
				metadata.Bundles[0].SHA256 != first.BundleValidators[0].SHA256 {
				t.Fatalf("304 bundle metadata = %#v", metadata.Bundles)
			}
			body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(metadata.Bundles[0].ArchivePath)))
			if err != nil || string(body) != "window.bundle = 'stable';" {
				t.Fatalf("reused bundle body = %q, %v", body, err)
			}
		})
	}
}

func TestWeakETagsMatch(t *testing.T) {
	tests := []struct {
		first, second string
		want          bool
	}{
		{`""`, `W/""`, true},
		{`"tag"`, `W/"tag"`, true},
		{`W/"tag"`, `"tag"`, true},
		{`W/"tag"`, `W/"tag"`, true},
		{`"tag"`, `"Tag"`, false},
		{`W/tag`, `tag`, false},
		{`W/"bad tag"`, `"bad tag"`, false},
		{`W/"a"b"`, `"a"b"`, false},
		{`w/"tag"`, `"tag"`, false},
	}
	for _, tt := range tests {
		if got := weakETagsMatch(tt.first, tt.second); got != tt.want {
			t.Errorf("weakETagsMatch(%q, %q) = %t; want %t", tt.first, tt.second, got, tt.want)
		}
	}
}

func TestRunPageRecordsDisallowedSourceMapWithoutRequestingIt(t *testing.T) {
	disallowedRequests := make(chan struct{}, 1)
	disallowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		disallowedRequests <- struct{}{}
		_, _ = w.Write([]byte(`{"version":3,"sources":[],"mappings":""}`))
	}))
	defer disallowed.Close()

	disallowedURL, err := url.Parse(disallowed.URL)
	if err != nil {
		t.Fatal(err)
	}
	sourceMapURL := "http://localhost:" + disallowedURL.Port() + "/app.js.map"
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><script src="/app.js"></script></head></html>`))
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprintf(w, "//# sourceMappingURL=%s\n", sourceMapURL)
	}))
	defer source.Close()

	site, page := testRegistry(t, source.URL, registry.Unauthenticated, "Home", false)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err == nil {
		t.Fatal("RunPage() error = nil; want incomplete source-map capture error")
	}
	_, metadata := readSnapshotMetadata(t, archiveRoot)
	if metadata.SourceTreeStatus != "partial" ||
		len(metadata.Bundles) != 1 ||
		len(metadata.Bundles[0].SourceMaps) != 1 ||
		metadata.Bundles[0].SourceMaps[0].FetchStatus != "rejected" {
		t.Fatalf("disallowed source-map metadata = %#v", metadata)
	}
	select {
	case <-disallowedRequests:
		t.Fatal("disallowed source-map host received a request")
	default:
	}
	if state, err := archive.ReadPageState(archiveRoot, page.Key, page.AccessProfile); err != nil || state != nil {
		t.Fatalf("incomplete source-map crawl advanced page state: %#v, %v", state, err)
	}
}

func TestRunPageCapturesBoundedMiscAssetsAndCSSImages(t *testing.T) {
	requested := make(map[string]int)
	var requestedMu sync.Mutex
	assets := map[string]string{
		"/app.js":          "application/javascript",
		"/styles/main.css": "text/css",
		"/images/one.png":  "image/png",
		"/images/two.webp": "image/webp",
		"/images/bg.jpg":   "image/jpeg",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedMu.Lock()
		requested[r.URL.Path]++
		requestedMu.Unlock()
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><script src="/app.js"></script><link rel="stylesheet" href="/styles/main.css"></head><body><img srcset="/images/one.png 1x, /images/two.webp 2x"></body></html>`))
			return
		}
		contentType, ok := assets[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		if r.URL.Path == "/styles/main.css" {
			_, _ = w.Write([]byte(`body { background-image: url("../images/bg.jpg"); src: url("/font.woff2"); }`))
			return
		}
		_, _ = w.Write([]byte("asset content: " + r.URL.Path))
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", true)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err != nil {
		t.Fatal(err)
	}

	requestedMu.Lock()
	defer requestedMu.Unlock()
	_, metadata := readSnapshotMetadata(t, archiveRoot)
	if metadata.MiscAssetCaptureStatus != "complete" || metadata.MiscAssetCaptureTruncated {
		t.Fatalf("asset capture status = %q, truncated = %t", metadata.MiscAssetCaptureStatus, metadata.MiscAssetCaptureTruncated)
	}
	if metadata.BundleCaptureStatus != "complete" || requested["/app.js"] != 1 {
		t.Fatalf("bundle capture status = %q, app.js requests = %d; want complete and one fetch", metadata.BundleCaptureStatus, requested["/app.js"])
	}
	if len(metadata.MiscAssets) != 5 {
		t.Fatalf("captured %d assets; want 5: %#v", len(metadata.MiscAssets), metadata.MiscAssets)
	}
	if requested["/font.woff2"] != 0 {
		t.Fatal("non-image CSS url() reference was fetched")
	}
	for _, asset := range metadata.MiscAssets {
		if asset.Status != "archived" || asset.SHA256 == "" || asset.ArchivePath == "" {
			t.Errorf("asset metadata = %#v; want archived asset with digest and path", asset)
			continue
		}
		if _, err := os.Stat(filepath.Join(archiveRoot, filepath.FromSlash(asset.ArchivePath))); err != nil {
			t.Errorf("archived asset %q is missing: %v", asset.URL, err)
		}
	}
}

func TestRunPageKeepsMiscSnapshotWhenAssetCaptureFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><script src="/broken.js"></script></head></html>`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", true)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err == nil {
		t.Fatal("RunPage() error = nil; want incomplete-asset error")
	}

	snapshotPath, metadata := readSnapshotMetadata(t, archiveRoot)
	if metadata.MiscAssetCaptureStatus != "failed" {
		t.Fatalf("asset capture status = %q; want failed", metadata.MiscAssetCaptureStatus)
	}
	if len(metadata.MiscAssets) != 1 || metadata.MiscAssets[0].Status != "failed" {
		t.Fatalf("asset failures = %#v; want one recorded failure", metadata.MiscAssets)
	}
	if _, err := os.Stat(filepath.Join(snapshotPath, "page.html")); err != nil {
		t.Fatalf("misc page was not archived after asset failure: %v", err)
	}
	if state, err := archive.ReadPageState(archiveRoot, page.Key, page.AccessProfile); err != nil || state != nil {
		t.Fatalf("incomplete crawl advanced last-success state: %#v, %v", state, err)
	}
}

func TestRunPageSkipsUnchangedPageBeforeAssetCapture(t *testing.T) {
	pageHTML := `<html><head><script src="/app.js"></script></head><body data-machine-id="machine-a">first</body></html>`
	scriptBody := "version one"
	var contentMu sync.RWMutex
	var bundleRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentMu.RLock()
		currentPageHTML, currentScriptBody := pageHTML, scriptBody
		contentMu.RUnlock()
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(currentPageHTML))
			return
		}
		bundleRequests.Add(1)
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(currentScriptBody))
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", true)
	archiveRoot := t.TempDir()
	run := func() archive.PageMetadata {
		t.Helper()
		if err := RunPage(context.Background(), site, page, archiveRoot); err != nil {
			t.Fatal(err)
		}
		state, err := archive.ReadPageState(archiveRoot, page.Key, page.AccessProfile)
		if err != nil {
			t.Fatal(err)
		}
		if state == nil {
			t.Fatal("successful crawl did not persist page state")
		}
		return readSnapshotMetadataForCrawl(t, archiveRoot, state.LastSuccessfulCrawlID)
	}

	first := run()
	if first.ChangeSignals.BaselineAvailable {
		t.Fatalf("first run unexpectedly had a baseline: %#v", first.ChangeSignals)
	}
	time.Sleep(time.Millisecond)
	contentMu.Lock()
	scriptBody = "version two"
	pageHTML = strings.Replace(pageHTML, "machine-a", "machine-b", 1)
	contentMu.Unlock()
	second := run()
	if second.CrawlID != first.CrawlID || bundleRequests.Load() != 1 {
		t.Fatalf("unchanged page updated its snapshot or fetched bundles: crawl %q -> %q, bundle requests %d",
			first.CrawlID, second.CrawlID, bundleRequests.Load())
	}

	time.Sleep(time.Millisecond)
	contentMu.Lock()
	pageHTML = `<html><head><script src="/app.js"></script></head><body data-machine-id="machine-b">second</body></html>`
	contentMu.Unlock()
	third := run()
	if !isTrueChange(third.ChangeSignals.PageContentChanged) ||
		!isFalseChange(third.ChangeSignals.IdentityChanged) ||
		!isTrueChange(third.ChangeSignals.AssetSetChanged) ||
		!isTrueChange(third.ChangeSignals.Changed) {
		t.Fatalf("page-only change signals = %#v", third.ChangeSignals)
	}
	if bundleRequests.Load() != 2 {
		t.Fatalf("bundle requests after real page change = %d; want 2", bundleRequests.Load())
	}
}

func TestRunPageCanDetectChangesUsingOnlyFilteredBundleLinks(t *testing.T) {
	var pageHTML atomic.Value
	pageHTML.Store(`<html><head><script src="/app.js"></script><link rel="stylesheet" href="/app.css"></head><body>first</body></html>`)
	var bundleRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(pageHTML.Load().(string)))
			return
		}
		bundleRequests.Add(1)
		_, _ = w.Write([]byte("asset"))
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	root := t.TempDir()
	options := RunOptions{ChangeDetectionBundleLinksOnly: true}
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
		t.Fatal(err)
	}
	firstState, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
	if err != nil || firstState == nil {
		t.Fatalf("first page state = %#v, %v", firstState, err)
	}
	if firstState.ChangeDetectionMode != archive.ChangeDetectionModeBundleLinksOnly {
		t.Fatalf("persisted detection mode = %q", firstState.ChangeDetectionMode)
	}

	pageHTML.Store(`<html><head><link rel="stylesheet" href="/app.css"><script src="/app.js"></script></head><body>updated server content</body></html>`)
	if err := RunPageWithOptions(context.Background(), site, page, root, options); err != nil {
		t.Fatal(err)
	}
	secondState, err := archive.ReadPageState(root, page.Key, page.AccessProfile)
	if err != nil || secondState == nil {
		t.Fatalf("second page state = %#v, %v", secondState, err)
	}
	if secondState.LastSuccessfulCrawlID != firstState.LastSuccessfulCrawlID || bundleRequests.Load() != 2 {
		t.Fatalf("unchanged bundle links updated state or fetched assets: crawl %q -> %q, bundle requests=%d",
			firstState.LastSuccessfulCrawlID, secondState.LastSuccessfulCrawlID, bundleRequests.Load())
	}
}

func isTrueChange(value *bool) bool {
	return value != nil && *value
}

func isFalseChange(value *bool) bool {
	return value != nil && !*value
}

func TestRunPageCapsMiscAssetRequests(t *testing.T) {
	var assetRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			var page strings.Builder
			page.WriteString("<html><head></head><body>")
			for index := 0; index <= maxAssetsPerRun; index++ {
				fmt.Fprintf(&page, `<img src="/image-%d.png">`, index)
			}
			page.WriteString("</body></html>")
			_, _ = w.Write([]byte(page.String()))
			return
		}
		assetRequests.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("image"))
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", true)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err == nil {
		t.Fatal("RunPage() error = nil; want incomplete-capture error at the per-run limit")
	}

	_, metadata := readSnapshotMetadata(t, archiveRoot)
	if got := assetRequests.Load(); got != maxAssetsPerRun {
		t.Fatalf("asset requests = %d; want maximum %d", got, maxAssetsPerRun)
	}
	if !metadata.MiscAssetCaptureTruncated || metadata.MiscAssetCaptureStatus != "partial" {
		t.Fatalf("asset capture metadata = %#v; want truncated partial capture", metadata)
	}
}

func TestRunPageConcurrentAssetFetches(t *testing.T) {
	for _, kind := range []string{"bundles", "source maps", "misc assets"} {
		t.Run(kind, func(t *testing.T) {
			var active, peak atomic.Int32
			var sharedRequests atomic.Int32
			gate := make(chan struct{})
			var release sync.Once
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/" {
					w.Header().Set("Content-Type", "text/html")
					if kind == "misc assets" {
						_, _ = w.Write([]byte(`<html><head></head><body><img src="/1.png"><img src="/2.png"><img src="/3.png"></body></html>`))
					} else {
						_, _ = w.Write([]byte(`<html><head><meta name="page-meta" data-internal-page-name="Home"><script src="/1.js"></script><script src="/2.js"></script><script src="/3.js"></script></head></html>`))
					}
					return
				}
				target := (kind == "bundles" && strings.HasSuffix(r.URL.Path, ".js")) ||
					(kind == "source maps" && strings.HasSuffix(r.URL.Path, ".map")) ||
					(kind == "misc assets" && strings.HasSuffix(r.URL.Path, ".png"))
				if target {
					now := active.Add(1)
					for old := peak.Load(); now > old && !peak.CompareAndSwap(old, now); old = peak.Load() {
					}
					if now == 2 {
						release.Do(func() { close(gate) })
					}
					select {
					case <-gate:
					case <-time.After(5 * time.Second):
					}
					defer active.Add(-1)
				}
				switch {
				case strings.HasSuffix(r.URL.Path, ".js"):
					w.Header().Set("Content-Type", "application/javascript")
					if kind == "source maps" {
						name := "shared.map"
						if r.URL.Path == "/3.js" {
							name = "other.map"
						}
						_, _ = fmt.Fprintf(w, "//# sourceMappingURL=/%s\n", name)
					} else {
						_, _ = w.Write([]byte("window.ok = true;"))
					}
				case strings.HasSuffix(r.URL.Path, ".map"):
					if r.URL.Path == "/shared.map" {
						sharedRequests.Add(1)
					}
					_, _ = w.Write([]byte(`{"version":3,"sources":["src/test.ts"],"sourcesContent":["content"],"mappings":""}`))
				default:
					_, _ = w.Write([]byte("image"))
				}
			}))
			defer server.Close()
			site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", kind == "misc assets")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := RunPageWithOptions(ctx, site, page, t.TempDir(), RunOptions{
				Limits: CrawlLimits{MaxAssetConcurrency: 2},
			}); err != nil {
				t.Fatal(err)
			}
			if got := peak.Load(); got != 2 {
				t.Fatalf("peak concurrent %s requests = %d; want 2", kind, got)
			}
			if kind == "source maps" && sharedRequests.Load() != 1 {
				t.Fatalf("shared source map requests = %d; want 1", sharedRequests.Load())
			}
		})
	}
}

func TestConcurrentAssetBudgetAndDeduplication(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte("abcd"))
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	pageURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	limits, err := (CrawlLimits{
		MaxAssetConcurrency: 4, MaxAssetsPerRun: 3,
		MaxAssetResponseBytes: 10, MaxAssetRunBytes: 12,
	}).resolved()
	if err != nil {
		t.Fatal(err)
	}
	budget := newAssetCaptureBudget(limits)
	jobs := []assetFetchJob{
		{url: server.URL + "/1"}, {url: server.URL + "/1"},
		{url: server.URL + "/2"}, {url: server.URL + "/3"}, {url: server.URL + "/4"},
	}
	prefetchAssets(context.Background(), site, page, pageURL, nil, budget, jobs)
	if requests.Load() != 3 || budget.requests != 3 || budget.totalBytes != 12 {
		t.Fatalf("budget requests=%d network=%d bytes=%d; want 3, 3, 12", budget.requests, requests.Load(), budget.totalBytes)
	}
	archived, skipped := 0, 0
	for _, result := range budget.fetched {
		switch result.Status {
		case "archived":
			archived++
		case "skipped":
			skipped++
		}
	}
	if archived != 3 || skipped != 1 {
		t.Fatalf("budget results: archived=%d skipped=%d; want 3 and 1", archived, skipped)
	}
}

func TestConcurrentAssetWaitCancellation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "Home", false)
	pageURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	limits, err := (CrawlLimits{
		MaxAssetConcurrency: 2, MaxAssetResponseBytes: 10, MaxAssetRunBytes: 10,
	}).resolved()
	if err != nil {
		t.Fatal(err)
	}
	budget := newAssetCaptureBudget(limits)
	first := make(chan fetchedResource, 1)
	go func() {
		first <- fetchAsset(context.Background(), site, page, pageURL, nil, server.URL+"/first", budget, nil)
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	second := make(chan fetchedResource, 1)
	go func() {
		second <- fetchAsset(ctx, site, page, pageURL, nil, server.URL+"/second", budget, nil)
	}()
	cancel()
	select {
	case result := <-second:
		if result.Status != "skipped" {
			t.Errorf("canceled fetch status = %q; want skipped", result.Status)
		}
	case <-time.After(5 * time.Second):
		t.Error("canceled fetch did not stop while waiting for the byte budget")
	}
	close(release)
	if result := <-first; result.Status != "archived" {
		t.Fatalf("first fetch = %#v; want archived", result)
	}
	if budget.requests != 1 {
		t.Fatalf("requests = %d; want one", budget.requests)
	}
}

func TestRunPageDoesNotRequestMiscAssetsOutsideAllowlist(t *testing.T) {
	destinationRequests := make(chan struct{}, 1)
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		destinationRequests <- struct{}{}
		_, _ = w.Write([]byte("asset"))
	}))
	defer destination.Close()
	destinationURL, err := url.Parse(destination.URL)
	if err != nil {
		t.Fatal(err)
	}
	disallowedURL := "http://localhost:" + destinationURL.Port() + "/asset.js"

	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<html><head><script src="%s"></script></head></html>`, disallowedURL)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer source.Close()

	site, page := testRegistry(t, source.URL, registry.Unauthenticated, "Home", true)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err != nil {
		t.Fatalf("RunPage() should succeed while excluding disallowed scripts: %v", err)
	}

	_, metadata := readSnapshotMetadata(t, archiveRoot)
	select {
	case <-destinationRequests:
		t.Fatal("disallowed asset host received a request")
	default:
	}
	if len(metadata.MiscAssets) != 1 || metadata.MiscAssets[0].Status != "excluded" {
		t.Fatalf("disallowed asset metadata = %#v; want a recorded exclusion", metadata.MiscAssets)
	}
}

func TestRunPageDoesNotFollowDisallowedRedirect(t *testing.T) {
	destinationHit := make(chan struct{}, 1)
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		destinationHit <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer destination.Close()

	destinationURL, err := url.Parse(destination.URL)
	if err != nil {
		t.Fatal(err)
	}
	disallowedURL := "http://localhost:" + destinationURL.Port() + "/"
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, disallowedURL, http.StatusFound)
	}))
	defer source.Close()

	site, page := testRegistry(t, source.URL, registry.Unauthenticated, "", false)
	err = RunPage(context.Background(), site, page, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "outside the page-domain allowlist") {
		t.Fatalf("RunPage() error = %v; want disallowed redirect error", err)
	}
	select {
	case <-destinationHit:
		t.Fatal("disallowed redirect destination received a request")
	default:
	}
}

func TestAuthenticatedPageUsesConfiguredCookieWithoutArchivingIt(t *testing.T) {
	const secret = "test-cookie-value"
	t.Setenv("ROBLOX_AUTH_COOKIE", secret)
	rawHTML := []byte(`<html><head><page-meta data-internal-page-name="Home"></page-meta></head></html>`)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Cookie"); got != ".ROBLOSECURITY="+secret {
			t.Errorf("Cookie header = %q", got)
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(rawHTML)
	}))
	defer server.Close()
	transport := crawlerhttp.Client().HTTPClient.Transport
	crawlerhttp.Client().HTTPClient.Transport = server.Client().Transport
	t.Cleanup(func() {
		crawlerhttp.Client().HTTPClient.Transport = transport
	})

	site, page := testRegistry(t, server.URL, registry.Authenticated, "Home", false)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err != nil {
		t.Fatal(err)
	}

	_, metadata := readSnapshotMetadata(t, archiveRoot)
	if strings.Contains(metadata.RequestedURL, secret) || strings.Contains(metadata.FinalURL, secret) {
		t.Fatal("page metadata contains authentication credentials")
	}
}

func TestAuthenticatedPageRequiresCredential(t *testing.T) {
	t.Setenv("ROBLOX_AUTH_COOKIE", "")
	requested := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requested = true
	}))
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Authenticated, "", false)
	err := RunPage(context.Background(), site, page, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "ROBLOX_AUTH_COOKIE") {
		t.Fatalf("RunPage() error = %v; want missing-credential error", err)
	}
	if requested {
		t.Fatal("request was made without an authenticated credential")
	}
}

func TestRunPageRejectsNon200WithoutArchiving(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	site, page := testRegistry(t, server.URL, registry.Unauthenticated, "", false)
	archiveRoot := t.TempDir()
	if err := RunPage(context.Background(), site, page, archiveRoot); err == nil {
		t.Fatal("RunPage() error = nil; want status error")
	}
	if _, err := os.Stat(filepath.Join(archiveRoot, "pages")); !os.IsNotExist(err) {
		t.Fatalf("page archive exists after HTTP 404: %v", err)
	}
}
