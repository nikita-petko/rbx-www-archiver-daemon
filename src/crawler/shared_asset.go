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

type assetCacheKey struct {
	url, profile, origin, locale, etag, lastModified string
	cookie                                           [sha256.Size]byte
}

type assetFlightResult struct {
	resource  fetchedResource
	bytesRead int64
	fromCache bool
}

type assetFlight struct {
	done   chan struct{}
	result assetFlightResult
}

type cachedAssetResult struct {
	result assetFlightResult
	owner  *assetCaptureBudget
	bytes  int64
}

type sharedAssetFetches struct {
	mu           sync.Mutex
	inflight     map[assetFlightKey]*assetFlight
	cached       map[assetCacheKey]cachedAssetResult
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
		cached:       make(map[assetCacheKey]cachedAssetResult),
		bundleCached: make(map[string][]byte),
		cacheAssets:  true,
	}
}

func (shared *sharedAssetFetches) fetch(ctx context.Context, key assetFlightKey, fetch func() assetFlightResult) assetFlightResult {
	return shared.fetchWithBudget(ctx, key, nil, fetch)
}

func (shared *sharedAssetFetches) fetchWithBudget(ctx context.Context, key assetFlightKey, budget *assetCaptureBudget, fetch func() assetFlightResult) assetFlightResult {
	if cached, ok := shared.cachedResult(key, budget); ok {
		return cached
	}
	shared.mu.Lock()
	if cached, ok := shared.cachedResultLocked(key, budget); ok {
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
		len(shared.cached) < 1024 && int64(len(result.resource.Content)) <= maxAssetRunBytes-shared.bytes {
		size := int64(len(result.resource.Content))
		var owner *assetCaptureBudget
		if budget != nil && budget.memory != nil {
			owner = budget
		}
		shared.cached[assetCacheKeyFor(key)] = cachedAssetResult{result: result, owner: owner, bytes: size}
		shared.bytes += size
	}
	delete(shared.inflight, key)
	close(flight.done)
	shared.mu.Unlock()
	return result
}

func (shared *sharedAssetFetches) cachedResult(key assetFlightKey, budget *assetCaptureBudget) (assetFlightResult, bool) {
	shared.mu.Lock()
	defer shared.mu.Unlock()
	return shared.cachedResultLocked(key, budget)
}

func (shared *sharedAssetFetches) cachedResultLocked(key assetFlightKey, budget *assetCaptureBudget) (assetFlightResult, bool) {
	cacheKey := assetCacheKeyFor(key)
	entry, ok := shared.cached[cacheKey]
	if !shared.cacheAssets || !ok {
		return assetFlightResult{}, false
	}
	if key.responseLimit > 0 && int64(len(entry.result.resource.Content)) > key.responseLimit {
		return assetFlightResult{}, false
	}
	if budget != nil && budget.memory != nil {
		if entry.owner != nil && entry.owner != budget {
			return assetFlightResult{}, false
		}
		if entry.owner == nil {
			if !budget.memory.claimCache(entry.bytes, budget) {
				return assetFlightResult{}, false
			}
			entry.owner = budget
			shared.cached[cacheKey] = entry
			budget.mu.Lock()
			budget.memoryBytes += entry.bytes
			budget.mu.Unlock()
		}
	}
	shared.cacheHits++
	result := entry.result
	result.fromCache = true
	return result, true
}

func (shared *sharedAssetFetches) evictCached(required int64) int64 {
	shared.mu.Lock()
	defer shared.mu.Unlock()
	var freed int64
	for key, entry := range shared.cached {
		if entry.owner != nil {
			continue
		}
		delete(shared.cached, key)
		shared.bytes -= entry.bytes
		freed += entry.bytes
		if shared.memory != nil {
			shared.memory.releaseCache(entry.bytes)
		}
		if freed >= required {
			break
		}
	}
	return freed
}

func (shared *sharedAssetFetches) releasePageMemory(budget *assetCaptureBudget, retained int64) {
	if budget == nil || budget.memory == nil {
		return
	}
	shared.mu.Lock()
	var cached int64
	for key, entry := range shared.cached {
		if entry.owner == budget {
			cached += entry.bytes
			entry.owner = nil
			shared.cached[key] = entry
		}
	}
	budget.memory.releasePage(retained, cached, budget)
	shared.mu.Unlock()
}

func (shared *sharedAssetFetches) clearCache() {
	shared.mu.Lock()
	for key, entry := range shared.cached {
		delete(shared.cached, key)
		if entry.owner == nil && shared.memory != nil {
			shared.memory.releaseCache(entry.bytes)
		}
	}
	shared.bytes = 0
	shared.bundleMu.Lock()
	clear(shared.bundleCached)
	shared.bundleBytes = 0
	shared.bundleMu.Unlock()
	shared.mu.Unlock()
}

func (shared *sharedAssetFetches) readBundle(root string, state archive.BundleValidatorState, responseLimit int64) ([]byte, error) {
	key := state.ArchivePath
	shared.bundleMu.Lock()
	if content, ok := shared.bundleCached[key]; shared.cacheAssets && ok {
		shared.bundleMu.Unlock()
		shared.mu.Lock()
		shared.cacheHits++
		shared.mu.Unlock()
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

func assetCacheKeyFor(key assetFlightKey) assetCacheKey {
	return assetCacheKey{
		url: key.url, profile: key.profile, origin: key.origin, locale: key.locale,
		etag: key.etag, lastModified: key.lastModified, cookie: key.cookie,
	}
}
