package crawler

import (
	"context"
	"crypto/sha256"
	"net/http"
	"sync"

	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/archive"
)

type assetFlightKey struct {
	url, profile, origin, locale, etag, lastModified string
	cookie                                           [sha256.Size]byte
	responseLimit                                    int64
}

type assetFlightResult struct {
	resource  fetchedResource
	bytesRead int64
}

type assetFlight struct {
	done   chan struct{}
	result assetFlightResult
}

type sharedAssetFetches struct {
	mu           sync.Mutex
	inflight     map[assetFlightKey]*assetFlight
	cached       map[assetFlightKey]assetFlightResult
	bytes        int64
	fetches      int
	readBytes    int64
	cacheHits    int
	joined       int
	progress     *crawlProgress
	memory       *assetMemoryBudget
	cacheAssets  bool
	bundleMu     sync.Mutex
	bundleCached map[string][]byte
	bundleBytes  int64
}

func newSharedAssetFetches() *sharedAssetFetches {
	return &sharedAssetFetches{
		inflight:     make(map[assetFlightKey]*assetFlight),
		cached:       make(map[assetFlightKey]assetFlightResult),
		bundleCached: make(map[string][]byte),
		cacheAssets:  true,
	}
}

func (shared *sharedAssetFetches) fetch(ctx context.Context, key assetFlightKey, fetch func() assetFlightResult) assetFlightResult {
	shared.mu.Lock()
	if cached, ok := shared.cached[key]; ok {
		shared.cacheHits++
		shared.mu.Unlock()
		return cached
	}

	if flight, ok := shared.inflight[key]; ok {
		shared.joined++
		shared.mu.Unlock()
		select {
		case <-flight.done:
			return flight.result
		case <-ctx.Done():
			return assetFlightResult{resource: fetchedResource{Status: "skipped", Error: "crawl context canceled"}}
		}
	}
	flight := &assetFlight{done: make(chan struct{})}
	shared.inflight[key] = flight
	shared.fetches++
	shared.mu.Unlock()

	result := fetch()
	shared.mu.Lock()
	shared.readBytes += result.bytesRead
	flight.result = result
	if shared.cacheAssets && (result.resource.Status == "archived" || result.resource.Status == "not_modified") &&
		len(shared.cached) < 1024 && result.bytesRead <= maxAssetRunBytes-shared.bytes {
		shared.cached[key] = result
		shared.bytes += result.bytesRead
	}
	delete(shared.inflight, key)
	close(flight.done)
	shared.mu.Unlock()
	return result
}

func (shared *sharedAssetFetches) readBundle(root string, state archive.BundleValidatorState, responseLimit int64) ([]byte, error) {
	key := state.ArchivePath
	shared.bundleMu.Lock()
	if content, ok := shared.bundleCached[key]; shared.cacheAssets && ok {
		shared.bundleMu.Unlock()
		return append([]byte(nil), content...), nil
	}
	shared.bundleMu.Unlock()

	content, err := readPreviousBundleContent(root, state, responseLimit)
	if err != nil {
		return nil, err
	}
	shared.bundleMu.Lock()
	if shared.cacheAssets && len(shared.bundleCached) < 1024 && int64(len(content)) <= maxAssetRunBytes-shared.bundleBytes {
		shared.bundleCached[key] = append([]byte(nil), content...)
		shared.bundleBytes += int64(len(content))
	}
	shared.bundleMu.Unlock()
	return content, nil
}

func sharedAssetKey(assetURL, profile, origin string, headers http.Header, responseLimit int64) assetFlightKey {
	return assetFlightKey{
		url: assetURL, profile: profile, origin: origin,
		locale: headers.Get("Accept-Language"), cookie: sha256.Sum256([]byte(headers.Get("Cookie"))),
		etag: headers.Get("If-None-Match"), lastModified: headers.Get("If-Modified-Since"),
		responseLimit: responseLimit,
	}
}
