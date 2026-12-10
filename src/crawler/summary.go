package crawler

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/golang/glog"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/archive"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/registry"
)

type pageRunStats struct {
	started, published, incomplete, gitCommit, gitSkipped, syncAttempted, syncFailed, syncStatusFailed   bool
	finalizationFailed, failureRecordFailed                                                              bool
	sourceTreePrepared, sourceTreeReused                                                                 bool
	err                                                                                                  error
	httpStatus                                                                                           int
	pageBytes, assetBytes, bundleBytes, mapBytes, sourceBytes, miscBytes                                 int64
	assetRequests, references, bundles, bundleAvailable, bundleNotModified, bundleExcluded, bundleFailed int
	maps, mapsParsed, mapsSkipped, sources, miscAssets, miscAvailable, miscExcluded, miscFailed          int
	identity                                                                                             string
	discoveryTruncated, bundleTruncated, miscTruncated                                                   bool
	changes                                                                                              *archive.PageChangeSignals
	pageReadTime, captureTime, publicationWaitTime, prepareTime, gitCheckTime, sourceCompareTime         time.Duration
	publishTime, commitStateTime, syncTime, cleanupTime                                                  time.Duration
}

func (stats *pageRunStats) capture(metadata archive.PageMetadata, sources []archive.RecoveredSource, budget *assetCaptureBudget) {
	stats.identity = metadata.IdentityClassification
	stats.references = len(metadata.BundleReferences)
	stats.discoveryTruncated = metadata.BundleDiscoveryTruncated
	stats.bundleTruncated = metadata.BundleCaptureTruncated
	stats.miscTruncated = metadata.MiscAssetCaptureTruncated
	stats.sources = len(sources)
	for _, source := range sources {
		stats.sourceBytes += int64(len(source.Content))
	}
	stats.assetRequests = budget.requests
	stats.assetBytes = budget.totalBytes
	for _, bundle := range metadata.Bundles {
		stats.bundles++
		stats.bundleBytes += int64(len(bundle.Content))
		switch bundle.FetchStatus {
		case "archived":
			stats.bundleAvailable++
		case "not_modified":
			stats.bundleAvailable++
			stats.bundleNotModified++
		case "excluded":
			stats.bundleExcluded++
		default:
			stats.bundleFailed++
		}
		for _, sourceMap := range bundle.SourceMaps {
			stats.maps++
			stats.mapBytes += int64(len(sourceMap.Content))
			if sourceMap.ParseStatus == "parsed" {
				stats.mapsParsed++
			}
			if sourceMap.SkipReason == "configured_host" {
				stats.mapsSkipped++
			}
		}
	}
	for _, asset := range metadata.MiscAssets {
		stats.miscAssets++
		stats.miscBytes += int64(len(asset.Content))
		switch asset.Status {
		case "archived", "not_modified":
			stats.miscAvailable++
		case "excluded":
			stats.miscExcluded++
		default:
			stats.miscFailed++
		}
	}
}

func runStart(options RunOptions) time.Time {
	if !options.StartedAt.IsZero() {
		return options.StartedAt
	}
	return time.Now()
}

func measureDuration(total *time.Duration) func() {
	started := time.Now()
	recorded := false
	return func() {
		if !recorded {
			*total += time.Since(started)
			recorded = true
		}
	}
}

func logRunSummary(started time.Time, pages []registry.Page, stats []pageRunStats, shared *sharedAssetFetches, options RunOptions, maxConcurrency int, runErr error) {
	var startedCount, succeeded, failed, canceled, auth, unauth int
	var responses, http2xx, http3xx, http4xx, http5xx, httpOther int
	var control, variant, observed, misc, discoveryTruncated, bundleTruncated, miscTruncated int
	var snapshots, incomplete, commits, skipped, syncAttempts, syncFailures, syncStatusFailures, finalizationFailures, failureRecordFailures int
	var initial, changed, unchanged, unknown int
	var pageBytes, assetBytes, bundleBytes, mapBytes, sourceBytes, miscBytes int64
	var requests, references, bundles, bundleAvailable, bundleNotModified, bundleExcluded, bundleFailed int
	var maps, mapsParsed, mapsSkipped, sources, miscAssets, miscAvailable, miscExcluded, miscFailed int
	var sourceTreesPrepared, sourceTreesReused int
	var pageReadTime, captureTime, publicationWaitTime, prepareTime, gitCheckTime, sourceCompareTime time.Duration
	var publishTime, commitStateTime, syncTime, cleanupTime time.Duration
	for index, page := range pages {
		switch page.AccessProfile {
		case registry.Authenticated:
			auth++
		case registry.Unauthenticated:
			unauth++
		}
		stat := stats[index]
		if !stat.started {
			continue
		}
		if stat.sourceTreePrepared {
			sourceTreesPrepared++
			if stat.sourceTreeReused {
				sourceTreesReused++
			}
		}
		startedCount++
		switch {
		case stat.err == nil:
			succeeded++
		case !stat.finalizationFailed && !stat.failureRecordFailed && (errors.Is(stat.err, context.Canceled) || errors.Is(stat.err, context.DeadlineExceeded)):
			canceled++
		default:
			failed++
		}
		if stat.httpStatus != 0 {
			responses++
			switch stat.httpStatus / 100 {
			case 2:
				http2xx++
			case 3:
				http3xx++
			case 4:
				http4xx++
			case 5:
				http5xx++
			default:
				httpOther++
			}
		}
		switch stat.identity {
		case archive.IdentityControl:
			control++
		case archive.IdentityVariant:
			variant++
		case archive.IdentityObserved:
			observed++
		case archive.IdentityMisc:
			misc++
		}
		if stat.discoveryTruncated {
			discoveryTruncated++
		}
		if stat.bundleTruncated {
			bundleTruncated++
		}
		if stat.miscTruncated {
			miscTruncated++
		}
		if stat.published {
			snapshots++
		}
		if stat.incomplete {
			incomplete++
		}
		if stat.gitCommit {
			commits++
		}
		if stat.gitSkipped {
			skipped++
		}
		if stat.syncAttempted {
			syncAttempts++
		}
		if stat.syncFailed {
			syncFailures++
		}
		if stat.syncStatusFailed {
			syncStatusFailures++
		}
		if stat.finalizationFailed {
			finalizationFailures++
		}
		if stat.failureRecordFailed {
			failureRecordFailures++
		}
		if (stat.published || stat.gitSkipped) && !stat.incomplete && stat.changes != nil {
			switch {
			case !stat.changes.BaselineAvailable:
				initial++
			case stat.changes.Changed == nil:
				unknown++
			case *stat.changes.Changed:
				changed++
			default:
				unchanged++
			}
		}
		pageBytes += stat.pageBytes
		assetBytes += stat.assetBytes
		bundleBytes += stat.bundleBytes
		mapBytes += stat.mapBytes
		sourceBytes += stat.sourceBytes
		miscBytes += stat.miscBytes
		requests += stat.assetRequests
		references += stat.references
		bundles += stat.bundles
		bundleAvailable += stat.bundleAvailable
		bundleNotModified += stat.bundleNotModified
		bundleExcluded += stat.bundleExcluded
		bundleFailed += stat.bundleFailed
		maps += stat.maps
		mapsParsed += stat.mapsParsed
		mapsSkipped += stat.mapsSkipped
		sources += stat.sources
		miscAssets += stat.miscAssets
		miscAvailable += stat.miscAvailable
		miscExcluded += stat.miscExcluded
		miscFailed += stat.miscFailed
		pageReadTime += stat.pageReadTime
		captureTime += stat.captureTime
		publicationWaitTime += stat.publicationWaitTime
		prepareTime += stat.prepareTime
		gitCheckTime += stat.gitCheckTime
		sourceCompareTime += stat.sourceCompareTime
		publishTime += stat.publishTime
		commitStateTime += stat.commitStateTime
		syncTime += stat.syncTime
		cleanupTime += stat.cleanupTime
	}
	result := "success"
	if runErr != nil {
		result = "failed"
		if failed == 0 && (canceled > 0 || errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded)) {
			result = "canceled"
		}
	}
	mode := options.LayoutMode
	switch mode {
	case "":
		mode = archive.LayoutHistorical
	case archive.LayoutHistorical, archive.LayoutGit:
	default:
		mode = "invalid"
	}
	sourceMode := options.SourceLayout
	switch sourceMode {
	case "":
		sourceMode = archive.SourceLayoutDefault
	case archive.SourceLayoutDefault, archive.SourceLayoutSourcesOnly:
	default:
		sourceMode = "invalid"
	}
	assetConcurrency := options.Limits.MaxAssetConcurrency
	if assetConcurrency == 0 {
		assetConcurrency = 4
	}
	robloxSources := "disabled"
	if options.DownloadRobloxSources {
		robloxSources = "enabled"
	}
	memoryLimit := "disabled"
	if options.Limits.MaxCommittedMemoryBytes > 0 {
		memoryLimit = formatBytes(options.Limits.MaxCommittedMemoryBytes)
	}
	memory := readCrawlMemory(shared)
	assetMemory := formatBytes(memory.assetUsed) + " retained"
	if memory.assetReserved > 0 {
		assetMemory += " + " + formatBytes(memory.assetReserved) + " reserved"
	}
	if memory.assetLimit > 0 {
		assetMemory += " / " + formatBytes(memory.assetLimit)
	}
	shared.mu.Lock()
	fetches, readBytes, hits, joined := shared.fetches, shared.readBytes, shared.cacheHits, shared.joined
	shared.mu.Unlock()
	glog.Infof("Crawl summary\n"+
		"  Result:       %s | layout: %s | sources: %s\n"+
		"  Started:      %s | elapsed: %s\n"+
		"  Concurrency:  %d pages | %d assets per page\n"+
		"  Roblox sources: %s\n"+
		"  Memory cap:   %s retained asset buffers | Go runtime soft limit\n"+
		"  Memory use:   Go heap %s | runtime sys %s | GC cycles %d | asset buffers %s\n"+
		"\n"+
		"  Pages:        %d selected | %d started | %d succeeded | %d failed | %d canceled | %d not started\n"+
		"  Profiles:     %d authenticated | %d unauthenticated (selected)\n"+
		"  HTTP:         %d responses | %d 2xx | %d 3xx | %d 4xx | %d 5xx | %d other\n"+
		"  Identities:   %d control | %d variant | %d observed | %d misc\n"+
		"  Snapshots:    %d published | %d incomplete\n"+
		"  Changes:      %d initial | %d changed | %d unchanged | %d unknown\n"+
		"\n"+
		"  Bundles:      %d references | %d observed | %d available (%d not modified) | %d excluded | %d failed\n"+
		"  Source maps:  %d observed | %d parsed | %d skipped | %d unparsed | %d source observations\n"+
		"  Misc assets:  %d observed | %d available | %d excluded | %d failed\n"+
		"  Truncated:    %d discovery | %d bundle capture | %d misc capture (pages)\n"+
		"  Asset I/O:    %d fetches | %s read | %d batch cache hits | %d batch in-flight joins\n"+
		"  Page budgets: %d requests | %s accounted\n"+
		"  Content:      HTML read %s | bundles %s | maps %s | sources %s | misc %s\n"+
		"  Source trees: %d built | %d reused (complete captures prepared)\n"+
		"  Timing:       %s page read | %s capture | %s publication wait | %s prepare\n"+
		"                %s Git checks | %s source comparison | %s publish | %s commit/state | %s sync | %s cleanup\n"+
		"                (sum of page durations; overlapping work may exceed elapsed time)\n"+
		"\n"+
		"  Git:          %d commits | %d unchanged skipped | %d sync attempts | %d sync failures | %d sync status write failures\n"+
		"  Errors:       %d finalization failures | %d failure record write failures",
		result, mode, sourceMode, started.UTC().Format(time.RFC3339), time.Since(started).Round(time.Millisecond), maxConcurrency, assetConcurrency, robloxSources, memoryLimit,
		formatBytes(int64(memory.heapAlloc)), formatBytes(int64(memory.sys)), memory.numGC, assetMemory,
		len(pages), startedCount, succeeded, failed, canceled, len(pages)-startedCount, auth, unauth,
		responses, http2xx, http3xx, http4xx, http5xx, httpOther, control, variant, observed, misc,
		snapshots, incomplete, initial, changed, unchanged, unknown,
		references, bundles, bundleAvailable, bundleNotModified, bundleExcluded, bundleFailed,
		maps, mapsParsed, mapsSkipped, maps-mapsParsed-mapsSkipped, sources, miscAssets, miscAvailable, miscExcluded, miscFailed,
		discoveryTruncated, bundleTruncated, miscTruncated, fetches, formatBytes(readBytes), hits, joined,
		requests, formatBytes(assetBytes), formatBytes(pageBytes), formatBytes(bundleBytes),
		formatBytes(mapBytes), formatBytes(sourceBytes), formatBytes(miscBytes),
		sourceTreesPrepared-sourceTreesReused, sourceTreesReused,
		pageReadTime.Round(time.Millisecond), captureTime.Round(time.Millisecond), publicationWaitTime.Round(time.Millisecond), prepareTime.Round(time.Millisecond),
		gitCheckTime.Round(time.Millisecond), sourceCompareTime.Round(time.Millisecond), publishTime.Round(time.Millisecond), commitStateTime.Round(time.Millisecond),
		syncTime.Round(time.Millisecond), cleanupTime.Round(time.Millisecond),
		commits, skipped, syncAttempts, syncFailures, syncStatusFailures, finalizationFailures, failureRecordFailures)
}

type crawlMemorySnapshot struct {
	heapAlloc     uint64
	sys           uint64
	numGC         uint32
	assetUsed     int64
	assetReserved int64
	assetLimit    int64
}

func readCrawlMemory(shared *sharedAssetFetches) crawlMemorySnapshot {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	snapshot := crawlMemorySnapshot{heapAlloc: stats.HeapAlloc, sys: stats.Sys, numGC: stats.NumGC}
	if shared != nil && shared.memory != nil {
		shared.memory.mu.Lock()
		snapshot.assetUsed = shared.memory.used
		snapshot.assetReserved = shared.memory.reserved
		snapshot.assetLimit = shared.memory.maxBytes
		shared.memory.mu.Unlock()
	}
	return snapshot
}

func formatProgressMemory(shared *sharedAssetFetches) string {
	memory := readCrawlMemory(shared)
	heap := formatCompactBytes(memory.heapAlloc)
	assetUsed := formatCompactBytes(uint64(memory.assetUsed))
	if memory.assetReserved > 0 {
		assetUsed += "+" + formatCompactBytes(uint64(memory.assetReserved))
	}
	if memory.assetLimit > 0 {
		return fmt.Sprintf("H%s B%s/%s", heap, assetUsed, formatCompactBytes(uint64(memory.assetLimit)))
	}
	return fmt.Sprintf("H%s B%s", heap, assetUsed)
}

func formatCompactBytes(bytes uint64) string {
	const units = " KMGTPE"
	size := float64(bytes)
	unit := 0
	for size >= 1024 && unit < len(units)-1 {
		size /= 1024
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%dB", bytes)
	}
	return fmt.Sprintf("%.1f%s", size, string(units[unit]))
}

func formatBytes(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	size, unit := float64(bytes), 0
	for size >= 1024 && unit < len(units)-1 {
		size /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %s (%d B)", size, units[unit], bytes)
}
