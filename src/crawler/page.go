package crawler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	nethttp "net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/golang/glog"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/archive"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/bundle"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/html"
	crawlerhttp "github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/http"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/registry"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/sourcemap"
	gohtml "golang.org/x/net/html"
)

const maxPageResponseBytes = 10 << 20

type RunOptions struct {
	GitIntegrationEnabled          bool
	GitCommitFilter                string
	GitCommitCategorization        bool
	GitHubIntegrationEnabled       bool
	DownloadRobloxSources          bool
	ChangeDetectionBundleLinksOnly bool
	BatchMode                      bool
	GitHubConfig                   archive.GitHubConfig
	Limits                         CrawlLimits
	LayoutMode                     archive.LayoutMode
	OmitRegistryKeyFromPaths       bool
	SourceLayout                   archive.SourceLayoutMode
	StartedAt                      time.Time
	Progress                       bool
	Batch                          *batchPublication
	batchSourcesOnly               bool
}

type batchPublication struct {
	mu      sync.Mutex
	entries []batchCommitEntry
	tree    *archive.PreparedLayoutRun
}

type batchCommitEntry struct {
	page          registry.Page
	paths         []string
	state         archive.PageState
	crawl         string
	previousState []byte
	stateExisted  bool
	previous      *archive.PageState
	prepared      *archive.PreparedLayoutRun
}

type CrawlLimits struct {
	MaxAssetsPerRun            int
	MaxBundleReferencesPerPage int
	MaxAssetResponseBytes      int64
	MaxAssetRunBytes           int64
	MaxAssetConcurrency        int
	MaxCommittedMemoryBytes    int64
	// ZeroMeansUnlimited keeps zero values for the four asset caps instead of applying defaults.
	ZeroMeansUnlimited bool
}

func (limits CrawlLimits) resolved() (CrawlLimits, error) {
	if !limits.ZeroMeansUnlimited {
		if limits.MaxAssetsPerRun == 0 {
			limits.MaxAssetsPerRun = maxAssetsPerRun
		}
		if limits.MaxBundleReferencesPerPage == 0 {
			limits.MaxBundleReferencesPerPage = maxBundleReferencesPerPage
		}
		if limits.MaxAssetResponseBytes == 0 {
			limits.MaxAssetResponseBytes = maxAssetResponseBytes
		}
		if limits.MaxAssetRunBytes == 0 {
			limits.MaxAssetRunBytes = maxAssetRunBytes
		}
	}
	if limits.MaxAssetConcurrency == 0 {
		limits.MaxAssetConcurrency = 4
	}
	if limits.MaxAssetsPerRun < 0 || limits.MaxAssetsPerRun == int(^uint(0)>>1) ||
		limits.MaxBundleReferencesPerPage < 0 ||
		limits.MaxAssetConcurrency < 1 ||
		limits.MaxAssetResponseBytes < 0 || limits.MaxAssetResponseBytes == int64(^uint64(0)>>1) ||
		limits.MaxAssetRunBytes < 0 || limits.MaxAssetRunBytes == int64(^uint64(0)>>1) ||
		limits.MaxCommittedMemoryBytes < 0 || limits.MaxCommittedMemoryBytes == int64(^uint64(0)>>1) {
		return CrawlLimits{}, fmt.Errorf("crawl limits must be non-negative and below their maximum integer values")
	}
	return limits, nil
}

const (
	maxAssetResponseBytes      = 10 << 20
	maxAssetRunBytes           = 50 << 20
	maxAssetsPerRun            = 100
	maxBundleRecursionDepth    = 8
	maxBundleReferencesPerPage = 100
)

func countLimitReached(limit, count int) bool {
	return limit > 0 && count >= limit
}

func byteLimitReached(limit, count int64) bool {
	return limit > 0 && count >= limit
}

func readWithLimit(reader io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		return io.ReadAll(reader)
	}
	return io.ReadAll(io.LimitReader(reader, limit+1))
}

var (
	cssCommentPattern  = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssURLPattern      = regexp.MustCompile(`(?i)url\(\s*(?:"([^"]*)"|'([^']*)'|([^)]*?))\s*\)`)
	pageRunLocks       sync.Map
	archiveGitRunLocks sync.Map
)

func RunPage(ctx context.Context, site *registry.Registry, page registry.Page, archiveRoot string) error {
	return RunPageWithOptions(ctx, site, page, archiveRoot, RunOptions{})
}

func RunPagesWithOptions(ctx context.Context, site *registry.Registry, pages []registry.Page, archiveRoot string, options RunOptions, maxConcurrency int) (runErr error) {
	started := runStart(options)
	stats := make([]pageRunStats, len(pages))
	sharedAssets := newSharedAssetFetches()
	defer func() {
		sharedAssets.clearCache()
		logRunSummary(started, pages, stats, sharedAssets, options, maxConcurrency, runErr)
	}()
	if maxConcurrency < 1 {
		return fmt.Errorf("maximum page concurrency must be greater than zero")
	}
	if len(pages) == 0 {
		return fmt.Errorf("at least one enabled page is required")
	}
	limits, err := options.Limits.resolved()
	if err != nil {
		return err
	}
	options.Limits = limits
	memoryBudget := newAssetMemoryBudget(limits.MaxCommittedMemoryBytes)
	sharedAssets.memory = memoryBudget
	if memoryBudget != nil {
		memoryBudget.evict = sharedAssets.evictCached
	}
	defer memoryBudget.close()
	options.Batch = &batchPublication{}
	if options.Progress {
		sharedAssets.progress = startCrawlProgress(len(pages), sharedAssets)
		defer sharedAssets.progress.close()
	}
	warnGitLayoutWithoutGit(options)
	workerCount := min(maxConcurrency, len(pages))
	var preparedPages []*preparedPage
	if options.BatchMode {
		if err := validateRunOptions(options); err != nil {
			return err
		}
		if sharedAssets.progress != nil {
			sharedAssets.progress.active.Add(int64(len(pages)))
		}
		preparedPages = prepareBatchPages(ctx, site, pages, archiveRoot, options, stats, sharedAssets, limits, workerCount)
		var prefetchTime time.Duration
		if memoryBudget == nil {
			prefetchTime = prefetchBatchBundles(ctx, site, pages, preparedPages, limits, workerCount)
		}
		var activePages []int
		for index, input := range preparedPages {
			if input != nil && input.err == nil && !input.unchanged {
				activePages = append(activePages, index)
			}
		}
		if len(activePages) > 0 {
			share := prefetchTime / time.Duration(len(activePages))
			for _, index := range activePages {
				stats[index].captureTime += share
			}
			stats[activePages[0]].captureTime += prefetchTime % time.Duration(len(activePages))
		}
		mode := options.LayoutMode
		if mode == "" {
			mode = archive.LayoutHistorical
		}
		options.batchSourcesOnly = mode == archive.LayoutGit && options.SourceLayout == archive.SourceLayoutSourcesOnly
		if options.batchSourcesOnly && memoryBudget == nil {
			captureBatchPages(ctx, site, pages, preparedPages, archiveRoot, sharedAssets, stats, workerCount, limits, options.DownloadRobloxSources)
		}
	}

	type pageJob struct {
		index int
		page  registry.Page
	}
	jobs := make(chan pageJob)
	runErrors := make([]error, len(pages))
	glog.V(51).Infof("Crawl batch started pages=%d concurrency=%d", len(pages), workerCount)
	var workers sync.WaitGroup
	workers.Add(workerCount)
	for range workerCount {
		go func() {
			defer workers.Done()
			for job := range jobs {
				stats[job.index].started = true
				var work *pageProgress
				if sharedAssets.progress != nil {
					work = &sharedAssets.progress.pages[job.index]
					if !options.BatchMode {
						sharedAssets.progress.active.Add(1)
					}
				}
				var prepared *preparedPage
				if preparedPages != nil {
					prepared = preparedPages[job.index]
				}
				err := runPageWithOptions(ctx, site, job.page, archiveRoot, options, sharedAssets, &stats[job.index], work, prepared)
				if preparedPages != nil {
					preparedPages[job.index] = nil
				}
				stats[job.index].err = err
				if sharedAssets.progress != nil {
					work.stage.Store(4)
					sharedAssets.progress.active.Add(-1)
					if err != nil {
						sharedAssets.progress.failed.Add(1)
					}
					sharedAssets.progress.completed.Add(1)
				}
				if err != nil {
					runErrors[job.index] = fmt.Errorf("page %q (%s): %w", job.page.Key, job.page.AccessProfile, err)
				}
			}
		}()
	}

	for index, page := range pages {
		select {
		case jobs <- pageJob{index: index, page: page}:
		case <-ctx.Done():
			runErrors[index] = ctx.Err()
			for remaining := index + 1; remaining < len(pages); remaining++ {
				runErrors[remaining] = ctx.Err()
			}
			close(jobs)
			workers.Wait()
			releasePreparedPageLocks(preparedPages)
			if failedIndex, sourceErr := finishBatchSourcesOnly(ctx, archiveRoot, options, pages, stats); sourceErr != nil {
				if failedIndex < 0 {
					failedIndex = 0
				}
				runErrors[failedIndex] = errors.Join(runErrors[failedIndex], fmt.Errorf("batch source tree: %w", sourceErr))
				stats[failedIndex].err = runErrors[failedIndex]
			}
			err := errors.Join(runErrors...)
			if commitErr := finishBatchCommit(ctx, archiveRoot, options, pages, stats, options.Batch.entries); commitErr != nil {
				err = errors.Join(err, fmt.Errorf("batch Git commit: %w", commitErr))
			}
			glog.V(51).Infof("Crawl batch finished pages=%d failed=%t", len(pages), err != nil)
			return err
		}
	}
	close(jobs)
	workers.Wait()
	if failedIndex, sourceErr := finishBatchSourcesOnly(ctx, archiveRoot, options, pages, stats); sourceErr != nil {
		if failedIndex < 0 {
			failedIndex = 0
		}
		runErrors[failedIndex] = errors.Join(runErrors[failedIndex], fmt.Errorf("batch source tree: %w", sourceErr))
		stats[failedIndex].err = runErrors[failedIndex]
	}
	if commitErr := finishBatchCommit(ctx, archiveRoot, options, pages, stats, options.Batch.entries); commitErr != nil {
		for index, page := range pages {
			for _, entry := range options.Batch.entries {
				if entry.page.Key == page.Key && entry.page.AccessProfile == page.AccessProfile {
					if runErrors[index] == nil {
						runErrors[index] = fmt.Errorf("batch Git commit: %w", commitErr)
					}
					stats[index].err = runErrors[index]
					break
				}
			}
		}
	}
	return errors.Join(runErrors...)
}

func captureBatchPages(ctx context.Context, site *registry.Registry, pages []registry.Page, prepared []*preparedPage, archiveRoot string, sharedAssets *sharedAssetFetches, stats []pageRunStats, concurrency int, limits CrawlLimits, downloadRobloxSources bool) {
	jobs := make(chan int)
	var workers sync.WaitGroup
	workers.Add(concurrency)
	for range concurrency {
		go func() {
			defer workers.Done()
			for index := range jobs {
				if prepared[index] == nil || prepared[index].err != nil || prepared[index].unchanged {
					continue
				}
				prepared[index].unlock = lockPageRun(pages[index])
				var work *pageProgress
				if sharedAssets.progress != nil {
					work = &sharedAssets.progress.pages[index]
				}
				if err := capturePageAssets(ctx, site, pages[index], archiveRoot, limits, sharedAssets, &stats[index], work, prepared[index], downloadRobloxSources); err != nil {
					prepared[index].err = err
				}
			}
		}()
	}
	for index := range pages {
		jobs <- index
	}
	close(jobs)
	workers.Wait()
}

func releasePreparedPageLocks(prepared []*preparedPage) {
	for _, input := range prepared {
		if input != nil && input.unlock != nil {
			input.unlock()
			input.unlock = nil
		}
	}
}

func finishBatchSourcesOnly(ctx context.Context, archiveRoot string, options RunOptions, pages []registry.Page, stats []pageRunStats) (int, error) {
	entries := append([]batchCommitEntry(nil), options.Batch.entries...)
	if !options.batchSourcesOnly || len(entries) == 0 {
		return -1, nil
	}
	firstIndex := batchEntryPageIndex(pages, entries[0].page)
	finishedPages := make(map[*archive.PreparedLayoutRun]bool, len(entries))
	rollback := func(preparedTree *archive.PreparedLayoutRun, cause error) (int, error) {
		var rollbackErrors []error
		if preparedTree != nil {
			if err := preparedTree.Finish(false); err != nil {
				rollbackErrors = append(rollbackErrors, fmt.Errorf("restore previous combined source tree: %w", err))
			}
		}
		for index := len(entries) - 1; index >= 0; index-- {
			entry := entries[index]
			if entry.prepared != nil && !finishedPages[entry.prepared] {
				if err := entry.prepared.Finish(false); err != nil {
					pageIndex := batchEntryPageIndex(pages, entry.page)
					stats[pageIndex].finalizationFailed = true
					rollbackErrors = append(rollbackErrors, fmt.Errorf("restore page %s: %w", entry.page.Key, err))
				}
				finishedPages[entry.prepared] = true
				pageIndex := batchEntryPageIndex(pages, entry.page)
				stats[pageIndex].published = false
			}
		}
		options.Batch.entries = nil
		return firstIndex, errors.Join(append([]error{cause}, rollbackErrors...)...)
	}

	updates := make([]archive.BatchSourceContribution, 0, len(entries))
	for _, entry := range entries {
		sources, err := entry.prepared.BatchSources()
		if err != nil {
			return rollback(nil, fmt.Errorf("read staged source contribution for %s/%s: %w", entry.page.Key, entry.page.AccessProfile, err))
		}
		updates = append(updates, archive.BatchSourceContribution{
			RegistryKey: entry.page.Key, AccessProfile: entry.page.AccessProfile, Sources: sources,
		})
	}
	stopPrepare := measureDuration(&stats[firstIndex].prepareTime)
	sourceTree, err := archive.PrepareBatchSourceTree(archiveRoot, updates)
	stopPrepare()
	if err != nil {
		return rollback(nil, fmt.Errorf("prepare combined batch source tree: %w", err))
	}
	if sourceTree == nil {
		return -1, nil
	}
	if options.GitIntegrationEnabled {
		stopCheck := measureDuration(&stats[firstIndex].gitCheckTime)
		checkPaths, err := archive.FilterGitCommitPaths(ctx, archiveRoot, sourceTree.CheckPaths(), options.GitCommitFilter)
		if err == nil {
			checkPaths = excludeGitStatePaths(checkPaths)
			err = archive.CheckArchivePathsClean(ctx, archiveRoot, checkPaths)
		}
		stopCheck()
		if err != nil {
			return rollback(sourceTree, fmt.Errorf("check combined source tree before update: %w", err))
		}
	}

	commitFilter, err := archive.ParseGitCommitFilter(options.GitCommitFilter)
	if err != nil {
		return rollback(sourceTree, err)
	}
	treeChanged := !commitFilter.IncludesPath("sources/current/source")
	if options.GitIntegrationEnabled && strings.TrimSpace(options.GitCommitFilter) == "" {
		stopCompare := measureDuration(&stats[firstIndex].sourceCompareTime)
		treeChanged, err = sourceTree.SourceTreeChanged(ctx)
		stopCompare()
		if err != nil {
			return rollback(sourceTree, fmt.Errorf("compare combined batch source tree: %w", err))
		}
	}
	if options.GitIntegrationEnabled && strings.TrimSpace(options.GitCommitFilter) == "" && !treeChanged {
		remaining := make([]batchCommitEntry, 0, len(entries))
		for _, entry := range entries {
			signals := entry.prepared.Metadata.ChangeSignals
			if entry.previous != nil && entry.previous.LayoutMode == archive.LayoutGit &&
				signals.Changed != nil && !*signals.Changed {
				pageIndex := batchEntryPageIndex(pages, entry.page)
				stats[pageIndex].gitSkipped = true
				stats[pageIndex].published = false
				if err := entry.prepared.Finish(false); err != nil {
					finishedPages[entry.prepared] = true
					stats[pageIndex].finalizationFailed = true
					return rollback(sourceTree, fmt.Errorf("discard unchanged page %s: %w", entry.page.Key, err))
				}
				finishedPages[entry.prepared] = true
				glog.Infof("Page unchanged: %q (profile=%q); skipping Git commit", entry.page.Key, entry.page.AccessProfile)
				continue
			}
			remaining = append(remaining, entry)
		}
		entries = remaining
		options.Batch.entries = entries
		if len(entries) == 0 {
			if err := sourceTree.Finish(false); err != nil {
				return firstIndex, fmt.Errorf("clean unchanged batch source tree: %w", err)
			}
			return -1, nil
		}
	}

	if !sourceTree.SourceTreeReused {
		if err := sourceTree.Publish(); err != nil {
			return rollback(sourceTree, fmt.Errorf("publish combined batch source tree: %w", err))
		}
		if paths := sourceTree.Paths(); len(paths) > 0 {
			entries[0].paths = append(entries[0].paths, paths...)
			options.Batch.entries = entries
		}
	}

	commits := make([]archive.BatchPageCommit, 0, len(entries))
	for _, entry := range entries {
		commits = append(commits, archive.BatchPageCommit{
			Paths: entry.paths, State: entry.state,
			PreviousState: entry.previousState, StateExisted: entry.stateExisted,
		})
	}
	stopState := measureDuration(&stats[firstIndex].commitStateTime)
	err = archive.WriteBatchPageStates(archiveRoot, commits)
	stopState()
	if err != nil {
		return rollback(sourceTree, fmt.Errorf("update batch page states: %w", err))
	}

	stats[firstIndex].sourceTreePrepared = true
	stats[firstIndex].sourceTreeReused = sourceTree.SourceTreeReused
	if options.GitIntegrationEnabled {
		options.Batch.tree = sourceTree
		return -1, nil
	}
	var finalizeErrors []error
	for _, entry := range entries {
		pageIndex := batchEntryPageIndex(pages, entry.page)
		if entry.prepared != nil {
			if err := entry.prepared.Finish(true); err != nil {
				stats[pageIndex].finalizationFailed = true
				finalizeErrors = append(finalizeErrors, fmt.Errorf("finalize page %s: %w", entry.page.Key, err))
			}
		}
	}
	if err := sourceTree.Finish(true); err != nil {
		stats[firstIndex].finalizationFailed = true
		finalizeErrors = append(finalizeErrors, fmt.Errorf("finalize combined source tree: %w", err))
	}
	if len(finalizeErrors) > 0 {
		return firstIndex, errors.Join(finalizeErrors...)
	}
	return -1, nil
}

func batchEntryPageIndex(pages []registry.Page, target registry.Page) int {
	for index, page := range pages {
		if page.Key == target.Key && page.AccessProfile == target.AccessProfile {
			return index
		}
	}
	return 0
}

func finishBatchCommit(ctx context.Context, archiveRoot string, options RunOptions, pages []registry.Page, stats []pageRunStats, entries []batchCommitEntry) error {
	if !options.GitIntegrationEnabled {
		return nil
	}
	if len(entries) == 0 {
		if options.Batch != nil && options.Batch.tree != nil {
			err := options.Batch.tree.Finish(true)
			options.Batch.tree = nil
			return err
		}
		return nil
	}
	commits := make([]archive.BatchPageCommit, 0, len(entries))
	for _, entry := range entries {
		commits = append(commits, archive.BatchPageCommit{
			Paths: entry.paths, State: entry.state,
			PreviousState: entry.previousState, StateExisted: entry.stateExisted,
		})
	}
	started := time.Now()
	committed, err := archive.CommitBatchWithFilterAndCategorization(ctx, archiveRoot,
		fmt.Sprintf("Archive crawl batch (%d pages)", len(entries)), commits, options.GitCommitFilter, options.GitCommitCategorization)
	elapsed := time.Since(started)
	if err == nil {
		var finalizeErrors []error
		for entryIndex, entry := range entries {
			for index, page := range pages {
				if page.Key == entry.page.Key && page.AccessProfile == entry.page.AccessProfile {
					stats[index].gitCommit = entryIndex == 0 && committed
					if entryIndex == 0 {
						stats[index].commitStateTime += elapsed
					}
					break
				}
			}
			if entry.prepared != nil {
				if err := entry.prepared.Finish(true); err != nil {
					pageIndex := batchEntryPageIndex(pages, entry.page)
					stats[pageIndex].finalizationFailed = true
					finalizeErrors = append(finalizeErrors, fmt.Errorf("finalize page %s: %w", entry.page.Key, err))
				}
			}
		}
		if committed {
			glog.V(51).Infof("Local Git batch commit completed pages=%d elapsed=%s", len(entries), elapsed)
		}
		if options.GitHubIntegrationEnabled {
			syncBatchGitHub(ctx, archiveRoot, options.GitHubConfig, entries, stats, pages)
		}
		if options.Batch != nil && options.Batch.tree != nil {
			if err := options.Batch.tree.Finish(true); err != nil {
				stats[batchEntryPageIndex(pages, entries[0].page)].finalizationFailed = true
				finalizeErrors = append(finalizeErrors, fmt.Errorf("finalize combined source tree: %w", err))
			}
			options.Batch.tree = nil
		}
		if len(finalizeErrors) > 0 {
			return errors.Join(finalizeErrors...)
		}
	} else {
		entry := entries[0]
		for index, page := range pages {
			if page.Key == entry.page.Key && page.AccessProfile == entry.page.AccessProfile {
				stats[index].commitStateTime += elapsed
				break
			}
		}
		if options.batchSourcesOnly {
			var rollbackErrors []error
			if stateErr := archive.RestoreBatchPageStates(archiveRoot, commits); stateErr != nil {
				rollbackErrors = append(rollbackErrors, stateErr)
			}
			if options.Batch != nil && options.Batch.tree != nil {
				if treeErr := options.Batch.tree.Finish(false); treeErr != nil {
					rollbackErrors = append(rollbackErrors, fmt.Errorf("restore previous combined source tree: %w", treeErr))
				}
				options.Batch.tree = nil
			}
			for _, entry := range entries {
				if entry.prepared == nil {
					continue
				}
				if err := entry.prepared.Finish(false); err != nil {
					pageIndex := batchEntryPageIndex(pages, entry.page)
					stats[pageIndex].finalizationFailed = true
					rollbackErrors = append(rollbackErrors, fmt.Errorf("restore page %s: %w", entry.page.Key, err))
				}
				pageIndex := batchEntryPageIndex(pages, entry.page)
				stats[pageIndex].published = false
			}
			err = errors.Join(append([]error{err}, rollbackErrors...)...)
		}
	}
	return err
}

func syncBatchGitHub(ctx context.Context, archiveRoot string, config archive.GitHubConfig, entries []batchCommitEntry, stats []pageRunStats, pages []registry.Page) {
	stopSyncStarted := time.Now()
	commitSHA, pushErr := archive.PushGitHub(ctx, archiveRoot, config)
	for _, entry := range entries {
		status := archive.GitHubSyncStatus{
			RegistryKey: entry.page.Key, AccessProfile: entry.page.AccessProfile, CrawlID: entry.crawl,
			RemoteURL: config.RemoteURL, Status: "succeeded", AttemptedAt: time.Now().UTC(), CommitSHA: commitSHA,
		}
		if pushErr != nil {
			status.Status = "failed"
			status.Error = pushErr.Error()
		}
		for index, page := range pages {
			if page.Key == entry.page.Key && page.AccessProfile == entry.page.AccessProfile {
				stats[index].syncAttempted = true
				stats[index].syncFailed = pushErr != nil
				stats[index].syncTime += time.Since(stopSyncStarted)
				if err := archive.WriteGitHubSyncStatus(archiveRoot, status); err != nil {
					stats[index].syncStatusFailed = true
				}
				break
			}
		}
	}
	if pushErr != nil {
		glog.Warningf("GitHub batch sync failed: %v", pushErr)
	}
}

func RunPageWithOptions(ctx context.Context, site *registry.Registry, page registry.Page, archiveRoot string, options RunOptions) (runErr error) {
	started := runStart(options)
	stats := make([]pageRunStats, 1)
	stats[0].started = true
	sharedAssets := newSharedAssetFetches()
	var memoryBudget *assetMemoryBudget
	defer memoryBudget.close()
	var work *pageProgress
	defer func() {
		stats[0].err = runErr
		sharedAssets.clearCache()
		logRunSummary(started, []registry.Page{page}, stats, sharedAssets, options, 1, runErr)
	}()
	limits, err := options.Limits.resolved()
	if err != nil {
		return err
	}
	options.Limits = limits
	memoryBudget = newAssetMemoryBudget(limits.MaxCommittedMemoryBytes)
	sharedAssets.memory = memoryBudget
	if memoryBudget != nil {
		memoryBudget.evict = sharedAssets.evictCached
	}
	if options.Progress {
		sharedAssets.progress = startCrawlProgress(1, sharedAssets)
		defer sharedAssets.progress.close()
		if sharedAssets.progress != nil {
			work = &sharedAssets.progress.pages[0]
			sharedAssets.progress.active.Add(1)
			defer func() {
				work.stage.Store(4)
				sharedAssets.progress.active.Add(-1)
				if runErr != nil {
					sharedAssets.progress.failed.Add(1)
				}
				sharedAssets.progress.completed.Add(1)
			}()
		}
	}
	warnGitLayoutWithoutGit(options)
	return runPageWithOptions(ctx, site, page, archiveRoot, options, sharedAssets, &stats[0], work, nil)
}

func warnGitLayoutWithoutGit(options RunOptions) {
	if options.LayoutMode == archive.LayoutGit && !options.GitIntegrationEnabled {
		glog.Warning("Git archive layout is enabled without Git integration; subsequent runs can permanently overwrite previous artifacts")
	}
}

func validateRunOptions(options RunOptions) error {
	mode := options.LayoutMode
	if mode == "" {
		mode = archive.LayoutHistorical
	}
	if err := mode.Validate(); err != nil {
		return err
	}
	if err := options.SourceLayout.Validate(); err != nil {
		return err
	}
	if _, err := archive.ParseGitCommitFilter(options.GitCommitFilter); err != nil {
		return err
	}
	if options.GitHubIntegrationEnabled {
		if !options.GitIntegrationEnabled {
			return fmt.Errorf("GitHub integration requires local Git integration")
		}
		if err := archive.ValidateGitHubConfig(options.GitHubConfig); err != nil {
			return fmt.Errorf("invalid GitHub integration configuration: %w", err)
		}
	}
	return nil
}

type preparedPage struct {
	requestedURL  string
	pageURL       *url.URL
	headers       nethttp.Header
	rawHTML       []byte
	parsedHTML    *gohtml.Node
	metadata      archive.PageMetadata
	budget        *assetCaptureBudget
	previous      *archive.PageState
	previousRead  bool
	unchanged     bool
	changeSignals archive.PageChangeSignals
	sources       []archive.RecoveredSource
	complete      bool
	captured      bool
	unlock        func()
	err           error
}

func releaseCapturedAssetBuffers(input *preparedPage, prepared *archive.PreparedLayoutRun, sources *[]archive.RecoveredSource) {
	if input == nil || input.budget == nil || input.budget.memory == nil {
		return
	}
	clearPageAssetContents(&input.metadata)
	if prepared != nil {
		clearPageAssetContents(&prepared.Metadata)
	}
	input.sources = nil
	if sources != nil {
		*sources = nil
	}
	input.budget.mu.Lock()
	retained := input.budget.memoryBytes
	input.budget.memoryBytes = 0
	input.budget.fetched = nil
	input.budget.mu.Unlock()
	if input.budget.memory != nil {
		if input.budget.shared != nil {
			input.budget.shared.releasePageMemory(input.budget, retained)
		} else {
			input.budget.memory.release(retained, input.budget)
		}
	}
}

func clearPageAssetContents(metadata *archive.PageMetadata) {
	for i := range metadata.Bundles {
		metadata.Bundles[i].Content = nil
		for j := range metadata.Bundles[i].SourceMaps {
			metadata.Bundles[i].SourceMaps[j].Content = nil
		}
	}
	for i := range metadata.MiscAssets {
		metadata.MiscAssets[i].Content = nil
	}
}

func prepareBatchPages(ctx context.Context, site *registry.Registry, pages []registry.Page, archiveRoot string, options RunOptions, stats []pageRunStats, sharedAssets *sharedAssetFetches, limits CrawlLimits, concurrency int) []*preparedPage {
	prepared := make([]*preparedPage, len(pages))
	jobs := make(chan int)
	var workers sync.WaitGroup
	workers.Add(concurrency)
	for range concurrency {
		go func() {
			defer workers.Done()
			for index := range jobs {
				stats[index].started = true
				if sharedAssets.progress != nil {
					sharedAssets.progress.pages[index].stage.Store(1)
				}
				input := readPageDocument(ctx, site, pages[index], limits, &stats[index])
				prepared[index] = input
				if input.err == nil {
					if err := preparePageChangeDetection(archiveRoot, pages[index], options, input); err != nil {
						input.err = err
						continue
					}
					input.budget = newAssetCaptureBudget(limits)
					input.budget.shared = sharedAssets
				}
			}
		}()
	}
	for index := range pages {
		jobs <- index
	}
	close(jobs)
	workers.Wait()
	return prepared
}

func prefetchBatchBundles(ctx context.Context, site *registry.Registry, pages []registry.Page, prepared []*preparedPage, limits CrawlLimits, pageConcurrency int) (elapsed time.Duration) {
	started := time.Now()
	defer func() { elapsed = time.Since(started) }()
	type workItem struct {
		pageIndex int
		url       string
		depth     int
		assetType string
	}
	queues := make([][]workItem, len(pages))
	seen := make([]map[string]bool, len(pages))
	for index, input := range prepared {
		seen[index] = make(map[string]bool)
		if input == nil || input.err != nil || input.unchanged {
			continue
		}
		for _, reference := range input.metadata.BundleReferences {
			if reference.PolicyStatus != "allowed" || seen[index][reference.URL] {
				continue
			}
			seen[index][reference.URL] = true
			assetType := reference.AssetType
			if assetType == "" {
				assetType = "javascript"
			}
			if countLimitReached(limits.MaxAssetsPerRun, len(queues[index])) {
				break
			}
			queues[index] = append(queues[index], workItem{pageIndex: index, url: reference.URL, assetType: assetType})
		}
	}
	for {
		var wave []workItem
		for index := range queues {
			wave = append(wave, queues[index]...)
			queues[index] = nil
		}
		if len(wave) == 0 {
			return elapsed
		}
		jobs := make(chan workItem)
		var workers sync.WaitGroup
		workerCount := len(wave)
		baseConcurrency := min(limits.MaxAssetConcurrency, len(wave))
		if baseConcurrency <= len(wave)/pageConcurrency {
			workerCount = baseConcurrency * pageConcurrency
		}
		workers.Add(workerCount)
		for range workerCount {
			go func() {
				defer workers.Done()
				for item := range jobs {
					input := prepared[item.pageIndex]
					fetchAsset(ctx, site, pages[item.pageIndex], input.pageURL, input.headers, item.url, input.budget, nil)
				}
			}()
		}
		for _, item := range wave {
			jobs <- item
		}
		close(jobs)
		workers.Wait()

		for _, item := range wave {
			if item.depth >= maxBundleRecursionDepth {
				continue
			}
			input := prepared[item.pageIndex]
			resource, exists := input.budget.fetched[item.url]
			if !exists || resource.Status != "archived" ||
				strings.Contains(strings.ToLower(resource.ContentType), "text/html") {
				continue
			}
			baseURL, err := url.Parse(resource.ResponseURL)
			if err != nil || baseURL.Hostname() == "" || !site.AllowsAssetURL(baseURL.String()) {
				baseURL, _ = url.Parse(item.url)
			}
			var nestedURLs []string
			if item.assetType == "css" {
				nestedURLs = bundle.ScanCSS(resource.Content, limits.MaxAssetsPerRun).Imports
			} else {
				nestedURLs = bundle.ScanJavaScript(resource.Content, limits.MaxAssetsPerRun).Bundles
			}
			for _, nested := range nestedURLs {
				resolved, err := normalizeBundleURL(baseURL, nested)
				if err != nil || !site.AllowsAssetURL(resolved) {
					continue
				}
				parsed, _ := url.Parse(resolved)
				if pages[item.pageIndex].AccessProfile == registry.Authenticated && parsed.Scheme != "https" {
					continue
				}
				if seen[item.pageIndex][resolved] {
					continue
				}
				seen[item.pageIndex][resolved] = true
				if countLimitReached(limits.MaxAssetsPerRun, len(seen[item.pageIndex])-1) {
					continue
				}
				queues[item.pageIndex] = append(queues[item.pageIndex], workItem{
					pageIndex: item.pageIndex, url: resolved, depth: item.depth + 1, assetType: item.assetType,
				})
			}
		}
	}
}

func readPageDocument(ctx context.Context, site *registry.Registry, page registry.Page, limits CrawlLimits, stats *pageRunStats) *preparedPage {
	input := &preparedPage{}
	expectedStatusCode := page.ExpectedStatusCode
	if expectedStatusCode == 0 {
		expectedStatusCode = nethttp.StatusOK
	}
	requestURL, err := site.PageURL(page)
	if err != nil {
		input.err = fmt.Errorf("resolve page URL: %w", err)
		return input
	}
	input.requestedURL = requestURL
	parsedRequestURL, err := url.Parse(requestURL)
	if err != nil {
		input.err = fmt.Errorf("parse page URL: %w", err)
		return input
	}
	if page.AccessProfile == registry.Authenticated && parsedRequestURL.Scheme != "https" {
		input.err = fmt.Errorf("authenticated page %q must use HTTPS", page.Key)
		return input
	}
	input.headers, err = requestHeaders(page)
	if err != nil {
		input.err = err
		return input
	}

	stopPageRead := measureDuration(&stats.pageReadTime)
	response, err := crawlerhttp.DoWithRedirectPolicyAndExpectedStatus(
		ctx, nethttp.MethodGet, requestURL, input.headers, nil,
		func(request *nethttp.Request) bool {
			if page.AccessProfile == registry.Authenticated &&
				(request.URL.Scheme != "https" || !strings.EqualFold(request.URL.Host, parsedRequestURL.Host)) {
				return false
			}
			return site.AllowsPageURL(request.URL.String())
		},
		expectedStatusCode,
	)
	if err != nil {
		stopPageRead()
		glog.Warningf("Page request failed: %q (profile=%q; no HTTP response)", page.Key, page.AccessProfile)
		input.err = fmt.Errorf("fetch page %q: %w", page.Key, err)
		return input
	}
	defer response.Body.Close()
	stats.httpStatus = response.StatusCode
	glog.Infof("Page response: %q (profile=%q; HTTP %d)", page.Key, page.AccessProfile, response.StatusCode)
	if response.StatusCode != expectedStatusCode {
		stopPageRead()
		if location := response.Header.Get("Location"); location != "" && response.Request != nil {
			redirectURL, parseErr := response.Request.URL.Parse(location)
			if parseErr == nil && !site.AllowsPageURL(redirectURL.String()) {
				input.err = fmt.Errorf("page %q redirected outside the page-domain allowlist", page.Key)
				return input
			}
		}
		input.err = fmt.Errorf("page %q returned HTTP status %d; expected %d", page.Key, response.StatusCode, expectedStatusCode)
		return input
	}
	contentType := response.Header.Get("Content-Type")
	if contentType != "" && !strings.HasPrefix(strings.ToLower(contentType), "text/html") {
		stopPageRead()
		input.err = fmt.Errorf("page %q returned non-HTML content type %q", page.Key, contentType)
		return input
	}
	if response.Request == nil || !site.AllowsPageURL(response.Request.URL.String()) {
		stopPageRead()
		input.err = fmt.Errorf("page %q final URL is not in the page-domain allowlist", page.Key)
		return input
	}
	input.pageURL = response.Request.URL
	input.rawHTML, err = io.ReadAll(io.LimitReader(response.Body, maxPageResponseBytes+1))
	stopPageRead()
	stats.pageBytes = int64(len(input.rawHTML))
	if err != nil {
		input.err = fmt.Errorf("read page %q response: %w", page.Key, err)
		return input
	}
	if len(input.rawHTML) > maxPageResponseBytes {
		input.err = fmt.Errorf("page %q response exceeds %d bytes", page.Key, maxPageResponseBytes)
		return input
	}
	stopCapture := measureDuration(&stats.captureTime)
	defer stopCapture()
	input.parsedHTML, err = html.Parse(input.rawHTML)
	if err != nil {
		input.err = fmt.Errorf("parse page %q HTML: %w", page.Key, err)
		return input
	}

	observedName, identityDiagnostic := extractPageName(input.rawHTML)
	references, discoveryTruncated := discoverBundleReferences(site, input.pageURL, input.parsedHTML, limits.MaxBundleReferencesPerPage)
	expectedName, hasExpectedName := site.ExpectedControlPageName(page)
	classification := archive.IdentityObserved
	var identityMatched *bool
	if identityDiagnostic != "" {
		classification = archive.IdentityMisc
	} else if hasExpectedName {
		matched := observedName == expectedName
		identityMatched = &matched
		if matched {
			classification = archive.IdentityControl
		} else {
			classification = archive.IdentityVariant
		}
	}
	now := time.Now().UTC()
	input.metadata = archive.PageMetadata{
		CrawlID: now.Format("20060102T150405.000000000Z"), CrawledAt: now,
		RegistryKey: page.Key, AccessProfile: page.AccessProfile, RequestedURL: requestURL,
		FinalURL: input.pageURL.String(), ExpectedControlPageName: expectedName,
		ObservedInternalPageName: observedName, IdentityClassification: classification,
		IdentityMatchedExpected: identityMatched, IdentityDiagnostic: identityDiagnostic,
		ResponseStatus: response.StatusCode, ContentType: contentType,
		MiscAssetCaptureEnabled: page.ArchiveMiscAssets, MiscAssetCaptureStatus: "disabled",
		BundleDiscoveryStatus: "complete", BundleDiscoveryTruncated: discoveryTruncated,
		BundleReferences: references, BundleCaptureStatus: "pending", SourceTreeStatus: "pending",
	}
	if discoveryTruncated {
		input.metadata.BundleDiscoveryStatus = "truncated"
	}
	return input
}

func preparePageChangeDetection(archiveRoot string, page registry.Page, options RunOptions, input *preparedPage) error {
	if options.ChangeDetectionBundleLinksOnly {
		input.metadata.ChangeDetectionMode = archive.ChangeDetectionModeBundleLinksOnly
	}
	previous, err := archive.ReadPageState(archiveRoot, page.Key, page.AccessProfile)
	if err != nil {
		return fmt.Errorf("load previous page state: %w", err)
	}
	input.previous = previous
	input.previousRead = true
	if previous == nil || !archiveOptionsMatchState(previous, options) {
		return nil
	}

	signals, _ := archive.ComparePage(previous, input.metadata, input.rawHTML)
	if options.ChangeDetectionBundleLinksOnly {
		if signals.BundleLinksChanged == nil || *signals.BundleLinksChanged {
			return nil
		}
		unchanged := false
		signals.Changed = &unchanged
		input.changeSignals = signals
		input.unchanged = true
		return nil
	}
	if signals.PageContentChanged == nil || *signals.PageContentChanged ||
		signals.IdentityChanged == nil || *signals.IdentityChanged {
		return nil
	}
	unchanged := false
	signals.Changed = &unchanged
	input.changeSignals = signals
	input.unchanged = true
	return nil
}

func archiveOptionsMatchState(previous *archive.PageState, options RunOptions) bool {
	mode := options.LayoutMode
	if mode == "" {
		mode = archive.LayoutHistorical
	}
	sourceLayout := options.SourceLayout
	if sourceLayout == "" {
		sourceLayout = archive.SourceLayoutDefault
	}
	return previous.LayoutMode == mode &&
		previous.OmitRegistryKeyFromPaths == options.OmitRegistryKeyFromPaths &&
		(previous.SourceLayout == sourceLayout ||
			(previous.SourceLayout == "" && sourceLayout == archive.SourceLayoutDefault))
}

func capturePageAssets(ctx context.Context, site *registry.Registry, page registry.Page, archiveRoot string, limits CrawlLimits, sharedAssets *sharedAssetFetches, stats *pageRunStats, work *pageProgress, input *preparedPage, downloadRobloxSources bool) error {
	if input.err != nil {
		return input.err
	}
	if !input.previousRead {
		previous, err := archive.ReadPageState(archiveRoot, page.Key, page.AccessProfile)
		if err != nil {
			return fmt.Errorf("load previous page state: %w", err)
		}
		input.previous = previous
		input.previousRead = true
	}
	if work != nil {
		work.stage.Store(1)
	}
	glog.V(51).Infof("Page parsed page=%q profile=%s crawl=%s bytes=%d identity=%s bundle_references=%d discovery_truncated=%t", page.Key, page.AccessProfile, input.metadata.CrawlID, len(input.rawHTML), input.metadata.IdentityClassification, len(input.metadata.BundleReferences), input.metadata.BundleDiscoveryTruncated)

	budget := input.budget
	if budget == nil {
		budget = newAssetCaptureBudget(limits)
		budget.shared = sharedAssets
		input.budget = budget
	}
	budget.progress = sharedAssets.progress
	budget.memory = sharedAssets.memory
	budget.work = work
	stopCapture := measureDuration(&stats.captureTime)
	defer stopCapture()
	bundles, sources, bundleCaptureTruncated := captureBundles(ctx, site, page, input.pageURL, input.headers, input.metadata.BundleReferences, budget, archiveRoot, input.previous, downloadRobloxSources)
	input.metadata.Bundles = bundles
	input.metadata.BundleCaptureTruncated = bundleCaptureTruncated || input.metadata.BundleDiscoveryTruncated
	input.metadata.BundleCaptureStatus = bundleCaptureStatus(bundles, input.metadata.BundleCaptureTruncated)
	input.metadata.SourceTreeStatus = sourceTreeStatus(bundles, sources)
	if page.ArchiveMiscAssets && input.metadata.IdentityClassification == archive.IdentityMisc {
		assets, truncated := captureMiscAssets(ctx, site, page, input.pageURL, input.headers, input.parsedHTML, budget)
		input.metadata.MiscAssets = assets
		input.metadata.MiscAssetCaptureTruncated = truncated
		input.metadata.MiscAssetCaptureStatus = miscAssetCaptureStatus(assets, truncated)
	} else if page.ArchiveMiscAssets {
		input.metadata.MiscAssetCaptureStatus = "not_applicable"
	}
	input.sources = sources
	stats.capture(input.metadata, sources, budget)
	stopCapture()
	glog.V(51).Infof("Capture finished page=%q profile=%s crawl=%s bundles=%d bundle_status=%s source_tree_status=%s sources=%d misc_assets=%d misc_status=%s requests=%d bytes=%d", page.Key, page.AccessProfile, input.metadata.CrawlID, len(bundles), input.metadata.BundleCaptureStatus, input.metadata.SourceTreeStatus, len(sources), len(input.metadata.MiscAssets), input.metadata.MiscAssetCaptureStatus, budget.requests, budget.totalBytes)
	if glog.V(52) {
		for _, captured := range bundles {
			glog.Infof("Bundle result page=%q profile=%s %s fetch=%s status=%d source_maps=%d source_map_status=%s", page.Key, page.AccessProfile, crawlerhttp.DescribeTarget(captured.URL), captured.FetchStatus, captured.ResponseStatus, len(captured.SourceMaps), captured.SourceMapStatus)
			for _, sourceMap := range captured.SourceMaps {
				glog.Infof("Source map result page=%q profile=%s %s mapped=%t fetch=%s status=%d parse=%s sources=%d error=%q", page.Key, page.AccessProfile, crawlerhttp.DescribeTarget(sourceMap.URL), sourceMap.RetrievalURL != "", sourceMap.FetchStatus, sourceMap.ResponseStatus, sourceMap.ParseStatus, sourceMap.SourceCount, sourceMap.Error)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	input.complete = input.metadata.BundleCaptureStatus == "complete" &&
		(input.metadata.SourceTreeStatus == "complete" || input.metadata.SourceTreeStatus == "empty" || input.metadata.SourceTreeStatus == "not_found") &&
		(!page.ArchiveMiscAssets || input.metadata.IdentityClassification != archive.IdentityMisc || input.metadata.MiscAssetCaptureStatus == "complete")
	input.captured = true
	return nil
}

func runPageWithOptions(ctx context.Context, site *registry.Registry, page registry.Page, archiveRoot string, options RunOptions, sharedAssets *sharedAssetFetches, stats *pageRunStats, work *pageProgress, pageInput *preparedPage) (runErr error) {
	var unlock func()
	if pageInput != nil && pageInput.unlock != nil {
		unlock = pageInput.unlock
		pageInput.unlock = nil
	} else {
		unlock = lockPageRun(page)
	}
	defer unlock()

	limits, err := options.Limits.resolved()
	if err != nil {
		return err
	}
	if err := validateRunOptions(options); err != nil {
		return err
	}
	commitFilter, err := archive.ParseGitCommitFilter(options.GitCommitFilter)
	if err != nil {
		return err
	}
	mode := options.LayoutMode
	if mode == "" {
		mode = archive.LayoutHistorical
	}

	attemptStartedAt := time.Now().UTC()
	attemptCrawlID := attemptStartedAt.Format("20060102T150405.000000000Z")
	glog.V(51).Infof("Page run started page=%q profile=%s attempt=%s max_assets=%d max_bundle_references=%d max_asset_response_bytes=%d max_asset_run_bytes=%d max_asset_concurrency=%d", page.Key, page.AccessProfile, attemptCrawlID, limits.MaxAssetsPerRun, limits.MaxBundleReferencesPerPage, limits.MaxAssetResponseBytes, limits.MaxAssetRunBytes, limits.MaxAssetConcurrency)
	var requestedURL string
	defer func() {
		if runErr == nil {
			glog.V(51).Infof("Page run finished page=%q profile=%s attempt=%s elapsed=%s", page.Key, page.AccessProfile, attemptCrawlID, time.Since(attemptStartedAt))
			return
		}
		failure := archive.PageRunFailure{
			CrawlID:       attemptCrawlID,
			RegistryKey:   page.Key,
			AccessProfile: page.AccessProfile,
			RequestedURL:  requestedURL,
			StartedAt:     attemptStartedAt,
			FailedAt:      time.Now().UTC(),
			Error:         runErr.Error(),
		}
		if err := archive.WritePageRunFailure(archiveRoot, failure); err != nil {
			stats.failureRecordFailed = true
			glog.V(51).Infof("Page run failure record failed page=%q profile=%s attempt=%s", page.Key, page.AccessProfile, attemptCrawlID)
			runErr = errors.Join(runErr, fmt.Errorf("record failed page run: %w", err))
		}
		glog.V(51).Infof("Page run failed page=%q profile=%s attempt=%s elapsed=%s", page.Key, page.AccessProfile, attemptCrawlID, time.Since(attemptStartedAt))
	}()

	if pageInput == nil {
		pageInput = readPageDocument(ctx, site, page, limits, stats)
	}
	requestedURL = pageInput.requestedURL
	if pageInput.err != nil {
		return pageInput.err
	}
	if !pageInput.previousRead {
		if err := preparePageChangeDetection(archiveRoot, page, options, pageInput); err != nil {
			return err
		}
	}
	if pageInput.unchanged {
		if err := ctx.Err(); err != nil {
			return err
		}
		stats.changes = &pageInput.changeSignals
		stats.gitSkipped = options.GitIntegrationEnabled
		glog.Infof("Page unchanged: %q (profile=%q); skipping asset capture and archive update", page.Key, page.AccessProfile)
		if options.GitHubIntegrationEnabled {
			syncGitHub(ctx, archiveRoot, options.GitHubConfig, page, pageInput.metadata.CrawlID, stats)
		}
		return nil
	}
	if !pageInput.captured {
		if err := capturePageAssets(ctx, site, page, archiveRoot, limits, sharedAssets, stats, work, pageInput, options.DownloadRobloxSources); err != nil {
			releaseCapturedAssetBuffers(pageInput, nil, nil)
			return err
		}
	}
	rawHTML := pageInput.rawHTML
	metadata := pageInput.metadata
	recoveredSources := pageInput.sources
	previousState := pageInput.previous
	complete := pageInput.complete
	var prepared *archive.PreparedLayoutRun
	releasedAssetBuffers := false
	releaseAssetBuffers := func() {
		if !releasedAssetBuffers {
			releaseCapturedAssetBuffers(pageInput, prepared, &recoveredSources)
			releasedAssetBuffers = true
		}
	}
	defer releaseAssetBuffers()
	if err := os.MkdirAll(archiveRoot, 0755); err != nil {
		return fmt.Errorf("create archive root: %w", err)
	}
	if options.batchSourcesOnly {
		stopPrepare := measureDuration(&stats.prepareTime)
		prepared, err = archive.PrepareLayoutRunWithoutCombinedSourceTree(archiveRoot, mode, metadata, rawHTML, recoveredSources, previousState, complete, options.SourceLayout, options.OmitRegistryKeyFromPaths)
		stopPrepare()
		if err != nil {
			return fmt.Errorf("prepare page archive: %w", err)
		}
	}
	if options.Batch != nil {
		if sharedAssets.progress != nil {
			work.stage.Store(3)
			sharedAssets.progress.waiting.Add(1)
		}
		stopWait := measureDuration(&stats.publicationWaitTime)
		options.Batch.mu.Lock()
		stopWait()
		if sharedAssets.progress != nil {
			sharedAssets.progress.waiting.Add(-1)
			sharedAssets.progress.publishing.Add(1)
			defer sharedAssets.progress.publishing.Add(-1)
		}
		defer options.Batch.mu.Unlock()
	} else {
		if sharedAssets.progress != nil {
			work.stage.Store(3)
			sharedAssets.progress.waiting.Add(1)
		}
		stopWait := measureDuration(&stats.publicationWaitTime)
		publicationUnlock, err := lockArchiveGitRun(archiveRoot)
		stopWait()
		if sharedAssets.progress != nil {
			sharedAssets.progress.waiting.Add(-1)
		}
		if err != nil {
			return fmt.Errorf("lock archive publication: %w", err)
		}
		if sharedAssets.progress != nil {
			sharedAssets.progress.publishing.Add(1)
			defer sharedAssets.progress.publishing.Add(-1)
		}
		defer publicationUnlock()
	}
	if !options.batchSourcesOnly {
		stopPrepare := measureDuration(&stats.prepareTime)
		prepared, err = archive.PrepareLayoutRunWithPathOptions(archiveRoot, mode, metadata, rawHTML, recoveredSources, previousState, complete, options.SourceLayout, options.OmitRegistryKeyFromPaths)
		stopPrepare()
		if err != nil {
			return fmt.Errorf("prepare page archive: %w", err)
		}
	}
	releaseAssetBuffers()
	stats.sourceTreePrepared = complete && !options.batchSourcesOnly
	stats.sourceTreeReused = prepared.SourceTreeReused
	published := false
	defer func() {
		stopCleanup := measureDuration(&stats.cleanupTime)
		defer stopCleanup()
		if !options.batchSourcesOnly || !complete || !published {
			if err := prepared.Finish(published); err != nil {
				stats.finalizationFailed = true
				runErr = errors.Join(runErr, err)
			}
		}
		stats.published = published
		stats.incomplete = published && !complete
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if options.GitIntegrationEnabled && complete {
		stopGitCheck := measureDuration(&stats.gitCheckTime)
		checkPaths := prepared.CheckPaths()
		if options.Batch != nil {
			checkPaths = checkPathsExcludingBatchChanges(checkPaths, options.Batch.entries)
		}
		checkPaths, err = archive.FilterGitCommitPaths(ctx, archiveRoot, checkPaths, options.GitCommitFilter)
		if err != nil {
			return fmt.Errorf("filter archive checks by Git commit selection: %w", err)
		}
		checkPaths = excludeGitStatePaths(checkPaths)
		err = archive.CheckArchivePathsClean(ctx, archiveRoot, checkPaths)
		stopGitCheck()
		if err != nil {
			return fmt.Errorf("check archive before update: %w", err)
		}
		signals := prepared.Metadata.ChangeSignals
		if strings.TrimSpace(options.GitCommitFilter) == "" &&
			!options.batchSourcesOnly && previousState != nil && previousState.LayoutMode == mode &&
			signals.Changed != nil && !*signals.Changed {
			changed := false
			if commitFilter.IncludesPath("sources/current/source") {
				stopCompare := measureDuration(&stats.sourceCompareTime)
				changed, err = prepared.SourceTreeChanged(ctx)
				stopCompare()
				if err != nil {
					return fmt.Errorf("compare combined source tree: %w", err)
				}
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			if !changed {
				stats.changes = &signals
				stats.gitSkipped = true
				glog.Infof("Page unchanged: %q (profile=%q); skipping Git commit", page.Key, page.AccessProfile)
				if options.GitHubIntegrationEnabled {
					syncGitHub(ctx, archiveRoot, options.GitHubConfig, page, metadata.CrawlID, stats)
				}
				return nil
			}
		}
	}
	stopPublish := measureDuration(&stats.publishTime)
	err = prepared.Publish()
	stopPublish()
	if err != nil {
		return fmt.Errorf("publish page archive: %w", err)
	}
	glog.V(51).Infof("Page snapshot written page=%q profile=%s crawl=%s layout=%s", page.Key, page.AccessProfile, metadata.CrawlID, mode)
	if err := ctx.Err(); err != nil {
		return err
	}
	if !complete {
		published = true
		return fmt.Errorf("page archived with incomplete bundle or source-map capture; last-success state not advanced")
	}
	metadata = prepared.Metadata
	stats.changes = &metadata.ChangeSignals
	nextState := prepared.State

	if options.batchSourcesOnly {
		stopCommit := measureDuration(&stats.commitStateTime)
		statePath := archive.PageStatePath(archiveRoot, nextState.RegistryKey, nextState.AccessProfile)
		previousStateData, previousStateErr := os.ReadFile(statePath)
		stateExisted := previousStateErr == nil
		if previousStateErr != nil && !os.IsNotExist(previousStateErr) {
			stopCommit()
			return fmt.Errorf("read previous page state before batch commit: %w", previousStateErr)
		}
		options.Batch.entries = append(options.Batch.entries, batchCommitEntry{
			page: page, paths: prepared.Paths(), state: nextState, crawl: metadata.CrawlID,
			previousState: previousStateData, stateExisted: stateExisted, previous: previousState,
			prepared: prepared,
		})
		stopCommit()
		published = true
	} else if options.GitIntegrationEnabled {
		if options.Batch != nil {
			stopCommit := measureDuration(&stats.commitStateTime)
			statePath := archive.PageStatePath(archiveRoot, nextState.RegistryKey, nextState.AccessProfile)
			previousStateData, previousStateErr := os.ReadFile(statePath)
			stateExisted := previousStateErr == nil
			if previousStateErr != nil && !os.IsNotExist(previousStateErr) {
				stopCommit()
				return fmt.Errorf("read previous page state before batch commit: %w", previousStateErr)
			}
			options.Batch.entries = append(options.Batch.entries, batchCommitEntry{
				page: page, paths: prepared.Paths(), state: nextState, crawl: metadata.CrawlID,
				previousState: previousStateData, stateExisted: stateExisted,
			})
			if err := archive.WriteBatchPageState(archiveRoot, nextState); err != nil {
				stopCommit()
				return fmt.Errorf("archive page %q succeeded, but updating last-success state failed: %w", page.Key, err)
			}
			stopCommit()
			published = true
		} else {
			glog.V(51).Infof("Local Git commit starting page=%q profile=%s crawl=%s", page.Key, page.AccessProfile, metadata.CrawlID)
			message := fmt.Sprintf("Archive page %s (%s) crawl %s", page.Key, page.AccessProfile, metadata.CrawlID)
			stopCommit := measureDuration(&stats.commitStateTime)
			committed, err := archive.CommitPageRunWithFilterAndCategorization(ctx, archiveRoot, message, prepared.Paths(), nextState, options.GitCommitFilter, options.GitCommitCategorization)
			stopCommit()
			if err != nil {
				return fmt.Errorf("page archived, but local Git commit failed; last-success state not advanced: %w", err)
			}
			stats.gitCommit = committed
			published = true
			if committed {
				glog.V(51).Infof("Local Git commit completed page=%q profile=%s crawl=%s", page.Key, page.AccessProfile, metadata.CrawlID)
			}
			if options.GitHubIntegrationEnabled {
				syncGitHub(ctx, archiveRoot, options.GitHubConfig, page, metadata.CrawlID, stats)
			}
		}
	} else {
		stopState := measureDuration(&stats.commitStateTime)
		err := archive.WritePageState(archiveRoot, nextState)
		stopState()
		if err != nil {
			return fmt.Errorf("archive page %q succeeded, but updating last-success state failed: %w", page.Key, err)
		}
		published = true
	}

	return nil
}

func syncGitHub(ctx context.Context, archiveRoot string, config archive.GitHubConfig, page registry.Page, crawlID string, stats *pageRunStats) {
	stopSync := measureDuration(&stats.syncTime)
	defer stopSync()
	glog.V(51).Infof("GitHub sync starting page=%q profile=%s crawl=%s", page.Key, page.AccessProfile, crawlID)
	status := archive.GitHubSyncStatus{
		RegistryKey: page.Key, AccessProfile: page.AccessProfile, CrawlID: crawlID,
		RemoteURL: config.RemoteURL, Status: "succeeded", AttemptedAt: time.Now().UTC(),
	}
	commitSHA, pushErr := archive.PushGitHub(ctx, archiveRoot, config)
	stats.syncAttempted = true
	stats.syncFailed = pushErr != nil
	status.CommitSHA = commitSHA
	if pushErr != nil {
		status.Status = "failed"
		status.Error = pushErr.Error()
		glog.Warningf("Local archive commit %s exists, but GitHub sync failed for page %s (%s): %v", commitSHA, page.Key, page.AccessProfile, pushErr)
	}
	if err := archive.WriteGitHubSyncStatus(archiveRoot, status); err != nil {
		stats.syncStatusFailed = true
		glog.Warningf("Could not write GitHub sync status for page %s (%s) crawl %s: %v", page.Key, page.AccessProfile, crawlID, err)
	}
	glog.V(51).Infof("GitHub sync finished page=%q profile=%s crawl=%s status=%s", page.Key, page.AccessProfile, crawlID, status.Status)
}

func checkPathsExcludingBatchChanges(paths []string, entries []batchCommitEntry) []string {
	publishedPaths := make([]string, 0)
	for _, entry := range entries {
		for _, path := range entry.paths {
			publishedPaths = append(publishedPaths, filepath.Clean(path))
		}
	}
	filtered := make([]string, 0, len(paths))
	for _, path := range paths {
		clean := filepath.ToSlash(filepath.Clean(path))
		if clean == "sources" || strings.HasPrefix(clean, "sources/") ||
			strings.Contains(clean, "/sources/") || strings.HasSuffix(clean, "/sources") {
			continue
		}
		absolute := filepath.Clean(path)
		overlapsPublishedPath := false
		for _, published := range publishedPaths {
			if pathWithin(published, absolute) {
				overlapsPublishedPath = true
				break
			}
		}
		if overlapsPublishedPath {
			continue
		}
		filtered = append(filtered, path)
	}
	return filtered
}

func excludeGitStatePaths(paths []string) []string {
	filtered := make([]string, 0, len(paths))
	for _, path := range paths {
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(path)))
		if clean == "state" || strings.HasPrefix(clean, "state/") {
			continue
		}
		filtered = append(filtered, path)
	}
	return filtered
}

func pathWithin(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	return err == nil && (relative == "." ||
		(relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))))
}

func lockArchiveGitRun(root string) (func(), error) {
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve archive root: %w", err)
	}
	rootPath, err = filepath.EvalSymlinks(rootPath)
	if err != nil {
		return nil, fmt.Errorf("resolve archive root symlinks: %w", err)
	}
	lock, _ := archiveGitRunLocks.LoadOrStore(rootPath, &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	return mutex.Unlock, nil
}

func discoverBundleReferences(site *registry.Registry, pageURL *url.URL, document *gohtml.Node, limit int) ([]archive.BundleReference, bool) {
	discovered, truncated := bundle.Discover(document, limit)
	references := make([]archive.BundleReference, 0, len(discovered))
	byURL := make(map[string]int, len(discovered))
	for _, reference := range discovered {
		resolvedURL, err := normalizeBundleURL(pageURL, reference.URL)
		if err != nil {
			references = append(references, archive.BundleReference{
				URL: reference.URL, AssetType: reference.AssetType, Names: reference.Names, Sources: reference.Sources,
				PolicyStatus: "rejected", PolicyError: "invalid or unsupported bundle URL",
			})
			continue
		}
		if !site.AllowsAssetURL(resolvedURL) {
			references = append(references, archive.BundleReference{
				URL: resolvedURL, AssetType: reference.AssetType, Names: reference.Names, Sources: reference.Sources,
				PolicyStatus: "excluded", PolicyError: "bundle host is outside the asset-domain allowlist",
			})
			continue
		}
		if index, exists := byURL[resolvedURL]; exists {
			references[index].Names = mergeStrings(references[index].Names, reference.Names)
			references[index].Sources = mergeStrings(references[index].Sources, reference.Sources)
			continue
		}
		byURL[resolvedURL] = len(references)
		references = append(references, archive.BundleReference{
			URL: resolvedURL, AssetType: reference.AssetType, Names: reference.Names, Sources: reference.Sources,
			PolicyStatus: "allowed",
		})
	}
	return references, truncated
}

func normalizeBundleURL(baseURL *url.URL, rawURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", err
	}
	if parsed.User != nil {
		return "", fmt.Errorf("bundle URL must not contain credentials")
	}
	if !parsed.IsAbs() {
		parsed = baseURL.ResolveReference(parsed)
	}
	if parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", fmt.Errorf("bundle URL must use HTTP or HTTPS")
	}
	parsed.Fragment = ""
	return parsed.String(), nil
}

func mergeStrings(existing, added []string) []string {
	merged := append([]string(nil), existing...)
	for _, value := range added {
		if value == "" {
			continue
		}
		found := false
		for _, current := range merged {
			if current == value {
				found = true
				break
			}
		}
		if !found {
			merged = append(merged, value)
		}
	}
	return merged
}

func bundleAssetType(assetType string) string {
	if assetType == "css" {
		return "css"
	}
	return "javascript"
}

type assetCaptureBudget struct {
	mu          sync.Mutex
	cond        *sync.Cond
	requests    int
	totalBytes  int64
	reserved    int64
	fetched     map[string]fetchedResource
	inflight    map[string]bool
	shared      *sharedAssetFetches
	progress    *crawlProgress
	work        *pageProgress
	limits      CrawlLimits
	memory      *assetMemoryBudget
	memoryBytes int64
}

type fetchedResource struct {
	Status       string
	ResponseURL  string
	ContentType  string
	ResponseCode int
	ETag         string
	LastModified string
	Content      []byte
	Error        string
}

type assetValidators struct {
	etag         string
	lastModified string
}

func newAssetCaptureBudget(limits CrawlLimits) *assetCaptureBudget {
	budget := &assetCaptureBudget{fetched: make(map[string]fetchedResource), inflight: make(map[string]bool), limits: limits}
	budget.cond = sync.NewCond(&budget.mu)
	return budget
}

type assetFetchJob struct {
	url        string
	validators *assetValidators
}

func prefetchAssets(ctx context.Context, site *registry.Registry, page registry.Page, pageURL *url.URL, headers nethttp.Header, budget *assetCaptureBudget, jobs []assetFetchJob) {
	if budget.limits.MaxAssetConcurrency <= 1 || len(jobs) == 0 {
		return
	}
	unique := make(map[string]bool, len(jobs))
	queue := make([]assetFetchJob, 0, len(jobs))
	for _, job := range jobs {
		if !unique[job.url] {
			unique[job.url] = true
			queue = append(queue, job)
		}
	}
	work := make(chan assetFetchJob)
	var workers sync.WaitGroup
	for range min(budget.limits.MaxAssetConcurrency, len(queue)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for job := range work {
				fetchAsset(ctx, site, page, pageURL, headers, job.url, budget, job.validators)
			}
		}()
	}
	for _, job := range queue {
		work <- job
	}
	close(work)
	workers.Wait()
}

type bundleWorkItem struct {
	reference        archive.BundleReference
	referringPages   []string
	referringBundles []string
	depth            int
}

type sourceMapResult struct {
	metadata archive.SourceMapMetadata
	sources  []sourcemap.Source
}

func captureBundles(ctx context.Context, site *registry.Registry, page registry.Page, pageURL *url.URL, pageHeaders nethttp.Header, references []archive.BundleReference, budget *assetCaptureBudget, archiveRoot string, previousState *archive.PageState, downloadRobloxSources bool) ([]archive.BundleMetadata, []archive.RecoveredSource, bool) {
	bundles := make([]archive.BundleMetadata, 0, len(references))
	queue := make([]bundleWorkItem, 0, len(references))
	queued := make(map[string]int, len(references))
	processed := make(map[string]int, len(references))
	truncated := false
	pageReference := page.Key + "/" + page.AccessProfile
	previousValidators := make(map[string]archive.BundleValidatorState)
	if previousState != nil {
		for _, validator := range previousState.BundleValidators {
			previousValidators[validator.URL] = validator
		}
	}
	var sourceDownloads []robloxSourceDownload
	sourceDownloadByURL := make(map[string]int)

	var addReference func(bundleWorkItem)
	addReference = func(item bundleWorkItem) {
		key := item.reference.URL
		if index, exists := processed[key]; exists {
			bundle := &bundles[index]
			bundle.BundleNames = mergeStrings(bundle.BundleNames, item.reference.Names)
			bundle.BundleSources = mergeStrings(bundle.BundleSources, item.reference.Sources)
			bundle.ReferringPages = mergeStrings(bundle.ReferringPages, item.referringPages)
			bundle.ReferringBundles = mergeStrings(bundle.ReferringBundles, item.referringBundles)
			if bundle.BundleName == "" && len(bundle.BundleNames) > 0 {
				bundle.BundleName = bundle.BundleNames[0]
			}
			return
		}
		if index, exists := queued[key]; exists {
			queuedItem := &queue[index]
			queuedItem.reference.Names = mergeStrings(queuedItem.reference.Names, item.reference.Names)
			queuedItem.reference.Sources = mergeStrings(queuedItem.reference.Sources, item.reference.Sources)
			queuedItem.referringPages = mergeStrings(queuedItem.referringPages, item.referringPages)
			queuedItem.referringBundles = mergeStrings(queuedItem.referringBundles, item.referringBundles)
			return
		}
		if countLimitReached(budget.limits.MaxAssetsPerRun, len(queue)) {
			truncated = true
			return
		}
		queued[key] = len(queue)
		queue = append(queue, item)
		if budget.progress != nil {
			budget.progress.bundles.Add(1)
			budget.work.bundles.Add(1)
		}
	}

	for _, reference := range references {
		item := bundleWorkItem{reference: reference, referringPages: []string{pageReference}}
		addReference(item)
	}
	if budget.work != nil {
		budget.work.stage.Store(1)
	}

	sourceMapReferences := make([][]string, 0, len(queue))
	batchEnd := 0
	for index := 0; index < len(queue); index++ {
		if index > 0 && budget.progress != nil {
			budget.progress.bundleDone.Add(1)
			budget.work.bundleDone.Add(1)
		}
		if index == batchEnd {
			batchEnd = len(queue)
			var jobs []assetFetchJob
			for _, pending := range queue[index:batchEnd] {
				parsed, err := url.Parse(pending.reference.URL)
				if pending.reference.PolicyStatus != "allowed" || err != nil ||
					(page.AccessProfile == registry.Authenticated && parsed.Scheme != "https") ||
					pending.depth > maxBundleRecursionDepth {
					continue
				}
				var conditional *assetValidators
				if validator, ok := previousValidators[pending.reference.URL]; ok && (validator.ETag != "" || validator.LastModified != "") {
					conditional = &assetValidators{etag: validator.ETag, lastModified: validator.LastModified}
				}
				jobs = append(jobs, assetFetchJob{url: pending.reference.URL, validators: conditional})
			}
			prefetchAssets(ctx, site, page, pageURL, pageHeaders, budget, jobs)
		}
		item := queue[index]
		delete(queued, item.reference.URL)
		bundleMetadata := archive.BundleMetadata{
			AssetType:        bundleAssetType(item.reference.AssetType),
			BundleNames:      append([]string(nil), item.reference.Names...),
			BundleSources:    append([]string(nil), item.reference.Sources...),
			URL:              item.reference.URL,
			FetchStatus:      "failed",
			SourceMapStatus:  "not_found",
			ReferringPages:   append([]string(nil), item.referringPages...),
			ReferringBundles: append([]string(nil), item.referringBundles...),
		}
		if len(item.reference.Names) > 0 {
			bundleMetadata.BundleName = item.reference.Names[0]
		}
		if item.reference.PolicyStatus != "allowed" {
			bundleMetadata.FetchStatus = "rejected"
			if item.reference.PolicyStatus == "excluded" {
				bundleMetadata.FetchStatus = "excluded"
			}
			bundleMetadata.FetchError = item.reference.PolicyError
			processed[item.reference.URL] = len(bundles)
			bundles = append(bundles, bundleMetadata)
			sourceMapReferences = append(sourceMapReferences, nil)
			continue
		}

		parsedURL, err := url.Parse(item.reference.URL)
		if err != nil {
			bundleMetadata.FetchError = "bundle URL is invalid"
			processed[item.reference.URL] = len(bundles)
			bundles = append(bundles, bundleMetadata)
			sourceMapReferences = append(sourceMapReferences, nil)
			continue
		}
		if page.AccessProfile == registry.Authenticated && parsedURL.Scheme != "https" {
			bundleMetadata.FetchStatus = "rejected"
			bundleMetadata.FetchError = "authenticated profile requires HTTPS bundles"
			processed[item.reference.URL] = len(bundles)
			bundles = append(bundles, bundleMetadata)
			sourceMapReferences = append(sourceMapReferences, nil)
			continue
		}
		if item.depth > maxBundleRecursionDepth {
			bundleMetadata.FetchStatus = "skipped"
			bundleMetadata.FetchError = "maximum recursive bundle depth reached"
			bundleMetadata.SourceMapStatus = "not_scanned"
			truncated = true
			processed[item.reference.URL] = len(bundles)
			bundles = append(bundles, bundleMetadata)
			sourceMapReferences = append(sourceMapReferences, nil)
			continue
		}
		if err := ctx.Err(); err != nil {
			bundleMetadata.FetchStatus = "skipped"
			bundleMetadata.FetchError = "crawl context canceled"
			truncated = true
			processed[item.reference.URL] = len(bundles)
			bundles = append(bundles, bundleMetadata)
			sourceMapReferences = append(sourceMapReferences, nil)
			continue
		}

		validator, hasValidator := previousValidators[item.reference.URL]
		var conditional *assetValidators
		if hasValidator && (validator.ETag != "" || validator.LastModified != "") {
			conditional = &assetValidators{etag: validator.ETag, lastModified: validator.LastModified}
		}
		resource, exists := budget.fetched[item.reference.URL]
		if !exists {
			resource = fetchAsset(ctx, site, page, pageURL, pageHeaders, item.reference.URL, budget, conditional)
		}
		fetchStatus := resource.Status
		if resource.Status == "not_modified" {
			var content []byte
			var readErr error
			if budget.memory != nil {
				content, readErr = readPreviousBundleContentWithMemory(ctx, archiveRoot, validator, budget.limits.MaxAssetResponseBytes, budget.memory, budget)
			} else if budget.shared != nil {
				content, readErr = budget.shared.readBundle(archiveRoot, validator, budget.limits.MaxAssetResponseBytes)
			} else {
				content, readErr = readPreviousBundleContent(archiveRoot, validator, budget.limits.MaxAssetResponseBytes)
			}
			validatorMismatch := hasValidator && validator.ResponseURL != "" && resource.ResponseURL != validator.ResponseURL
			if validator.ETag != "" && resource.ETag != "" && !weakETagsMatch(validator.ETag, resource.ETag) {
				validatorMismatch = true
			} else if validator.ETag == "" && validator.LastModified != "" &&
				resource.LastModified != "" && validator.LastModified != resource.LastModified {
				validatorMismatch = true
			}
			if !hasValidator || readErr != nil || validatorMismatch {
				const validationError = "304 response did not validate the previous archived bundle"
				budget.mu.Lock()
				delete(budget.fetched, item.reference.URL)
				budget.mu.Unlock()
				resource = fetchAsset(ctx, site, page, pageURL, pageHeaders, item.reference.URL, budget, nil)
				if resource.Status != "archived" && resource.Error != "" {
					resource.Error = validationError + "; unconditional retry failed: " + resource.Error
				}
				fetchStatus = resource.Status
			} else {
				resource.Status = "archived"
				resource.Content = content
				if resource.ETag == "" {
					resource.ETag = validator.ETag
				}
				if resource.LastModified == "" {
					resource.LastModified = validator.LastModified
				}
				budget.fetched[item.reference.URL] = resource
			}
		}
		if resource.Status == "archived" && strings.Contains(strings.ToLower(resource.ContentType), "text/html") {
			resource.Status = "failed"
			resource.Error = "bundle response was HTML, not source code"
			resource.Content = nil
			budget.fetched[item.reference.URL] = resource
			fetchStatus = "failed"
		}
		var robloxHeader bundle.RobloxBundleHeader
		if resource.Status == "archived" && bundleMetadata.AssetType == "javascript" {
			robloxHeader = bundle.ParseRobloxBundleHeader(resource.Content)
			if robloxHeader.Name != "" {
				bundleMetadata.BundleName = robloxHeader.Name
				bundleMetadata.BundleKey = robloxHeader.Key
			}
		}
		bundleMetadata.ResponseURL = resource.ResponseURL
		bundleMetadata.ContentType = resource.ContentType
		bundleMetadata.ResponseStatus = resource.ResponseCode
		bundleMetadata.ETag = resource.ETag
		bundleMetadata.LastModified = resource.LastModified
		bundleMetadata.FetchStatus = fetchStatus
		bundleMetadata.FetchError = resource.Error
		if resource.Status == "archived" {
			bundleMetadata.Content = resource.Content
		}
		if resource.Status == "skipped" {
			truncated = true
		}
		bundleIndex := len(bundles)
		processed[item.reference.URL] = bundleIndex
		bundles = append(bundles, bundleMetadata)
		if downloadRobloxSources {
			for _, rawPath := range robloxHeader.Files {
				sourcePath, sourceURL, err := robloxSourceFileReference(pageURL, rawPath)
				if err != nil {
					truncated = true
					continue
				}
				if index, exists := sourceDownloadByURL[sourceURL]; exists {
					sourceDownloads[index].addBundleIndex(bundleIndex)
					continue
				}
				sourceDownloadByURL[sourceURL] = len(sourceDownloads)
				sourceDownloads = append(sourceDownloads, robloxSourceDownload{
					path: sourcePath, url: sourceURL, bundleIndexes: []int{bundleIndex},
				})
			}
		}
		var discoveredSourceMaps []string
		if resource.Status == "archived" {
			referenceBaseURL := parsedURL
			if responseURL, parseErr := url.Parse(resource.ResponseURL); parseErr == nil &&
				responseURL.Hostname() != "" && site.AllowsAssetURL(responseURL.String()) {
				referenceBaseURL = responseURL
			}
			var nestedURLs []string
			var sourceMaps []string
			if bundleMetadata.AssetType == "css" {
				scan := bundle.ScanCSS(resource.Content, budget.limits.MaxAssetsPerRun)
				nestedURLs, sourceMaps = scan.Imports, scan.SourceMaps
				truncated = truncated || scan.Truncated
			} else {
				scan := bundle.ScanJavaScript(resource.Content, budget.limits.MaxAssetsPerRun)
				nestedURLs, sourceMaps = scan.Bundles, scan.SourceMaps
				truncated = truncated || scan.Truncated
			}
			discoveredSourceMaps = sourceMaps
			for _, nestedURL := range nestedURLs {
				resolvedURL, resolveErr := normalizeBundleURL(referenceBaseURL, nestedURL)
				reference := archive.BundleReference{
					URL: nestedURL, AssetType: bundleMetadata.AssetType, Names: nil, Sources: nil, PolicyStatus: "rejected",
					PolicyError: "invalid or unsupported nested bundle URL",
				}
				if resolveErr == nil {
					reference.URL = resolvedURL
					if site.AllowsAssetURL(resolvedURL) {
						reference.PolicyStatus = "allowed"
						reference.PolicyError = ""
					} else {
						reference.PolicyStatus = "excluded"
						reference.PolicyError = "nested bundle host is outside the asset-domain allowlist"
					}
				}
				if reference.PolicyStatus == "allowed" {
					nestedParsed, _ := url.Parse(resolvedURL)
					if page.AccessProfile == registry.Authenticated && nestedParsed.Scheme != "https" {
						reference.PolicyStatus = "rejected"
						reference.PolicyError = "authenticated profile requires HTTPS bundles"
					}
				}
				addReference(bundleWorkItem{
					reference:        reference,
					referringBundles: []string{item.reference.URL},
					depth:            item.depth + 1,
				})
			}
		}
		sourceMapReferences = append(sourceMapReferences, discoveredSourceMaps)
		if budget.progress != nil {
			budget.progress.maps.Add(int64(len(discoveredSourceMaps)))
			budget.work.maps.Add(int64(len(discoveredSourceMaps)))
		}
	}
	if len(queue) > 0 && budget.progress != nil {
		budget.progress.bundleDone.Add(1)
		budget.work.bundleDone.Add(1)
	}
	if budget.work != nil {
		budget.work.stage.Store(2)
	}

	recoveredSources := make([]archive.RecoveredSource, 0)
	sourceMapCache := make(map[string]sourceMapResult)
	sourceMapRequests := 0
	var mapJobs []assetFetchJob
	seenMapJobs := make(map[string]bool)
	for bundleIndex, references := range sourceMapReferences {
		baseURL, _ := url.Parse(bundles[bundleIndex].ResponseURL)
		if baseURL == nil {
			baseURL, _ = url.Parse(bundles[bundleIndex].URL)
		}
		for _, rawMapURL := range references {
			resolved, err := normalizeBundleURL(baseURL, rawMapURL)
			if err != nil || site.ShouldSkipSourceMapURL(resolved) || !site.AllowsAssetURL(resolved) {
				continue
			}
			parsed, _ := url.Parse(resolved)
			if page.AccessProfile == registry.Authenticated && parsed.Scheme != "https" {
				continue
			}
			retrieval, err := site.SourceMapRetrievalURL(resolved)
			if err != nil || site.ShouldSkipSourceMapURL(retrieval) ||
				seenMapJobs[retrieval] || countLimitReached(budget.limits.MaxAssetsPerRun, len(mapJobs)) {
				continue
			}
			seenMapJobs[retrieval] = true
			mapJobs = append(mapJobs, assetFetchJob{url: retrieval})
		}
	}
	prefetchAssets(ctx, site, page, pageURL, pageHeaders, budget, mapJobs)
	for bundleIndex := range bundles {
		bundleMetadata := &bundles[bundleIndex]
		references := sourceMapReferences[bundleIndex]
		if len(references) == 0 {
			if bundleMetadata.FetchStatus == "archived" {
				bundleMetadata.SourceMapStatus = "not_found"
			}
			continue
		}

		bundleMapsComplete := true
		seenMaps := make(map[string]struct{}, len(references))
		baseURL, _ := url.Parse(bundleMetadata.ResponseURL)
		if baseURL == nil {
			baseURL, _ = url.Parse(bundleMetadata.URL)
		}
		for mapIndex, rawMapURL := range references {
			if mapIndex > 0 && budget.progress != nil {
				budget.progress.mapDone.Add(1)
				budget.work.mapDone.Add(1)
			}
			inline := len(rawMapURL) >= len("data:") && strings.EqualFold(rawMapURL[:len("data:")], "data:")
			var resolvedMapURL, retrievalURL string
			if inline {
				digest := sha256.Sum256([]byte(rawMapURL))
				resolvedMapURL = "inline:sha256:" + hex.EncodeToString(digest[:])
				retrievalURL = resolvedMapURL
			} else {
				var resolveErr error
				resolvedMapURL, resolveErr = normalizeBundleURL(baseURL, rawMapURL)
				if resolveErr != nil {
					bundleMapsComplete = false
					bundleMetadata.SourceMaps = append(bundleMetadata.SourceMaps, archive.SourceMapMetadata{
						URL: rawMapURL, FetchStatus: "rejected", ParseStatus: "not_attempted",
						Error: "invalid or unsupported source-map URL",
					})
					continue
				}
			}
			if _, exists := seenMaps[resolvedMapURL]; exists {
				continue
			}
			seenMaps[resolvedMapURL] = struct{}{}
			if !inline && site.ShouldSkipSourceMapURL(resolvedMapURL) {
				bundleMetadata.SourceMaps = append(bundleMetadata.SourceMaps, configuredSkippedSourceMap(resolvedMapURL, ""))
				continue
			}
			if !inline && !site.AllowsAssetURL(resolvedMapURL) {
				bundleMapsComplete = false
				bundleMetadata.SourceMaps = append(bundleMetadata.SourceMaps, archive.SourceMapMetadata{
					URL: resolvedMapURL, FetchStatus: "rejected", ParseStatus: "not_attempted",
					Error: "source-map host is outside the asset-domain allowlist",
				})
				continue
			}
			mapURL, _ := url.Parse(resolvedMapURL)
			if !inline && page.AccessProfile == registry.Authenticated && mapURL.Scheme != "https" {
				bundleMapsComplete = false
				bundleMetadata.SourceMaps = append(bundleMetadata.SourceMaps, archive.SourceMapMetadata{
					URL: resolvedMapURL, FetchStatus: "rejected", ParseStatus: "not_attempted",
					Error: "authenticated profile requires HTTPS source maps",
				})
				continue
			}
			if !inline {
				var retrievalErr error
				retrievalURL, retrievalErr = site.SourceMapRetrievalURL(resolvedMapURL)
				if retrievalErr != nil {
					bundleMapsComplete = false
					bundleMetadata.SourceMaps = append(bundleMetadata.SourceMaps, archive.SourceMapMetadata{
						URL: resolvedMapURL, FetchStatus: "rejected", ParseStatus: "not_attempted",
						Error: retrievalErr.Error(),
					})
					continue
				}
			}
			if !inline && site.ShouldSkipSourceMapURL(retrievalURL) {
				bundleMetadata.SourceMaps = append(bundleMetadata.SourceMaps, configuredSkippedSourceMap(resolvedMapURL, retrievalURL))
				continue
			}
			if retrievalURL != resolvedMapURL && bool(glog.V(52)) {
				glog.Infof("Source map mapping original_%s retrieval_%s", crawlerhttp.DescribeTarget(resolvedMapURL), crawlerhttp.DescribeTarget(retrievalURL))
			}

			result, cached := sourceMapCache[retrievalURL]
			if !cached {
				if countLimitReached(budget.limits.MaxAssetsPerRun, sourceMapRequests) {
					result.metadata = archive.SourceMapMetadata{
						FetchStatus: "skipped", ParseStatus: "not_attempted",
						Error: "per-run source-map request limit reached",
					}
					truncated = true
				} else {
					sourceMapRequests++
					var resource fetchedResource
					if inline {
						resource = decodeInlineSourceMap(rawMapURL, budget.limits.MaxAssetResponseBytes)
					} else {
						resource = fetchAsset(ctx, site, page, pageURL, pageHeaders, retrievalURL, budget, nil)
					}
					if resource.Status == "skipped" {
						truncated = true
					}
					result.metadata = archive.SourceMapMetadata{
						ResponseURL: resource.ResponseURL, ContentType: resource.ContentType,
						ResponseStatus: resource.ResponseCode, ETag: resource.ETag, LastModified: resource.LastModified,
						FetchStatus: resource.Status, ParseStatus: "not_attempted", Error: resource.Error,
					}
					if resource.Status == "archived" && strings.Contains(strings.ToLower(resource.ContentType), "text/html") {
						result.metadata.FetchStatus = "failed"
						result.metadata.Error = "source-map response was HTML, not JSON"
					} else if resource.Status == "archived" {
						result.metadata.Content = resource.Content
						parsedSources, parseErr := sourcemap.Parse(resource.Content)
						if parseErr != nil {
							result.metadata.ParseStatus = "failed"
							result.metadata.Error = "source-map JSON could not be parsed"
						} else {
							result.metadata.ParseStatus = "parsed"
							result.metadata.SourceCount = len(parsedSources)
							result.sources = parsedSources
						}
					}
				}
				sourceMapCache[retrievalURL] = result
			}

			copyMetadata := result.metadata
			copyMetadata.URL = resolvedMapURL
			if retrievalURL != resolvedMapURL {
				copyMetadata.RetrievalURL = retrievalURL
			}
			copyMetadata.Content = append([]byte(nil), result.metadata.Content...)
			bundleMetadata.SourceMaps = append(bundleMetadata.SourceMaps, copyMetadata)
			if result.metadata.FetchStatus != "archived" || result.metadata.ParseStatus != "parsed" {
				bundleMapsComplete = false
				continue
			}
			for _, source := range result.sources {
				recoveredSources = append(recoveredSources, archive.RecoveredSource{
					Path: source.Path, Content: source.Content, SourceMapURL: resolvedMapURL,
					BundleURL: bundleMetadata.URL, BundleName: bundleMetadata.BundleName,
				})
			}
		}
		if budget.progress != nil {
			budget.progress.mapDone.Add(1)
			budget.work.mapDone.Add(1)
		}
		if bundleMapsComplete {
			bundleMetadata.SourceMapStatus = "complete"
		} else {
			bundleMetadata.SourceMapStatus = "partial"
		}
	}
	if downloadRobloxSources {
		sourceFiles, sourceFilesTruncated := captureRobloxSourceFiles(
			ctx, site, page, pageURL, pageHeaders, budget, bundles, sourceDownloads,
		)
		recoveredSources = append(recoveredSources, sourceFiles...)
		truncated = truncated || sourceFilesTruncated
	}
	return bundles, recoveredSources, truncated
}

func configuredSkippedSourceMap(sourceMapURL, retrievalURL string) archive.SourceMapMetadata {
	metadata := archive.SourceMapMetadata{
		URL: sourceMapURL, FetchStatus: "skipped", ParseStatus: "not_attempted",
		SkipReason: "configured_host", Error: "source-map hostname is configured in skip_source_map_hosts",
	}
	if retrievalURL != "" && retrievalURL != sourceMapURL {
		metadata.RetrievalURL = retrievalURL
	}
	return metadata
}

func decodeInlineSourceMap(rawURL string, limit int64) fetchedResource {
	resource := fetchedResource{Status: "failed", Error: "inline source-map data URL is invalid"}
	header, payload, ok := strings.Cut(rawURL[len("data:"):], ",")
	if !ok {
		return resource
	}
	encoded := len(header) >= len(";base64") && strings.EqualFold(header[len(header)-len(";base64"):], ";base64")
	if encoded {
		header = header[:len(header)-len(";base64")]
	}
	if header == "" || strings.HasPrefix(header, ";") {
		header = "text/plain" + header
	}
	contentType, _, err := mime.ParseMediaType(header)
	if err != nil {
		return resource
	}
	unescaped, err := url.PathUnescape(payload)
	if err != nil {
		return resource
	}
	var reader io.Reader = strings.NewReader(unescaped)
	if encoded {
		reader = base64.NewDecoder(base64.StdEncoding, reader)
	}
	content, err := readWithLimit(reader, limit)
	if err != nil {
		return resource
	}
	if limit > 0 && int64(len(content)) > limit {
		resource.Error = "inline source map exceeded the configured size limit"
		return resource
	}
	resource.Status = "archived"
	resource.Error = ""
	resource.ContentType = contentType
	resource.Content = content
	return resource
}

func sourceTreeStatus(bundles []archive.BundleMetadata, sources []archive.RecoveredSource) string {
	foundMap := false
	complete := true
	for _, bundleMetadata := range bundles {
		if bundleMetadata.SourceMapStatus == "not_found" || bundleMetadata.SourceMapStatus == "not_scanned" {
			continue
		}
		foundMap = true
		if bundleMetadata.SourceMapStatus != "complete" {
			complete = false
		}
	}
	if !foundMap {
		if len(sources) > 0 {
			return "complete"
		}
		return "not_found"
	}
	if !complete {
		return "partial"
	}
	if len(sources) == 0 {
		return "empty"
	}
	return "complete"
}

func fetchAsset(ctx context.Context, site *registry.Registry, page registry.Page, pageURL *url.URL, pageHeaders nethttp.Header, assetURL string, budget *assetCaptureBudget, validators *assetValidators) (result fetchedResource) {
	cacheHit := false
	if glog.V(52) {
		defer func() {
			budget.mu.Lock()
			requests, totalBytes := budget.requests, budget.totalBytes
			budget.mu.Unlock()
			glog.Infof("Asset result page=%q profile=%s %s status=%s response_status=%d bytes=%d conditional=%t cached=%t requests=%d total_bytes=%d error=%q", page.Key, page.AccessProfile, crawlerhttp.DescribeTarget(assetURL), result.Status, result.ResponseCode, len(result.Content), validators != nil, cacheHit, requests, totalBytes, result.Error)
		}()
	}
	parsedURL, err := url.Parse(assetURL)
	if err != nil || !site.AllowsAssetURL(assetURL) {
		return fetchedResource{Status: "rejected", Error: "asset URL is invalid or outside the asset-domain allowlist"}
	}
	if page.AccessProfile == registry.Authenticated && parsedURL.Scheme != "https" {
		return fetchedResource{Status: "rejected", Error: "authenticated profile requires HTTPS assets"}
	}
	headers := make(nethttp.Header)
	if page.Locale != "" {
		headers.Set("Accept-Language", page.Locale)
	}
	if page.AccessProfile == registry.Authenticated &&
		parsedURL.Scheme == "https" &&
		strings.EqualFold(parsedURL.Host, pageURL.Host) {
		headers.Set("Cookie", pageHeaders.Get("Cookie"))
	}
	if validators != nil {
		if strings.ContainsAny(validators.etag+validators.lastModified, "\r\n") {
			return fetchedResource{Status: "failed", Error: "stored asset validator contains invalid characters"}
		}
		if validators.etag != "" {
			headers.Set("If-None-Match", validators.etag)
		} else if validators.lastModified != "" {
			headers.Set("If-Modified-Since", validators.lastModified)
		}
	}
	origin := ""
	if page.AccessProfile == registry.Authenticated {
		origin = pageURL.Host
	}

	budget.mu.Lock()
	stopWake := context.AfterFunc(ctx, func() {
		budget.mu.Lock()
		budget.cond.Broadcast()
		budget.mu.Unlock()
	})
	defer stopWake()
	var responseLimit, reservation int64
	for {
		if cached, exists := budget.fetched[assetURL]; exists {
			budget.mu.Unlock()
			cacheHit = true
			return cached
		}
		if ctx.Err() != nil {
			budget.mu.Unlock()
			return fetchedResource{Status: "skipped", Error: "crawl context canceled"}
		}
		if budget.inflight[assetURL] {
			budget.cond.Wait()
			continue
		}
		if countLimitReached(budget.limits.MaxAssetsPerRun, budget.requests) ||
			byteLimitReached(budget.limits.MaxAssetRunBytes, budget.totalBytes) {
			resource := fetchedResource{Status: "skipped", Error: "per-run asset request or byte limit reached"}
			budget.fetched[assetURL] = resource
			budget.mu.Unlock()
			return resource
		}
		remaining := int64(^uint64(0) >> 1)
		if budget.limits.MaxAssetRunBytes > 0 {
			remaining = budget.limits.MaxAssetRunBytes - budget.totalBytes
		}
		available := remaining - budget.reserved
		if budget.memory == nil {
			if budget.limits.MaxAssetRunBytes == 0 && budget.limits.MaxAssetResponseBytes == 0 {
				responseLimit = 0
				reservation = 0
			} else {
				if available <= 0 {
					if budget.reserved > 0 {
						budget.cond.Wait()
						continue
					}
					resource := fetchedResource{Status: "skipped", Error: "per-run asset byte budget cannot fit a response"}
					budget.fetched[assetURL] = resource
					budget.mu.Unlock()
					return resource
				}
				desired := available
				if budget.limits.MaxAssetResponseBytes > 0 {
					desired = budget.limits.MaxAssetResponseBytes + 1
				}
				if budget.reserved > 0 && available < desired && budget.limits.MaxAssetResponseBytes > 0 {
					budget.cond.Wait()
					continue
				}
				reservation = min(desired, available)
				responseLimit = available
				if budget.limits.MaxAssetResponseBytes > 0 {
					responseLimit = min(responseLimit, budget.limits.MaxAssetResponseBytes)
				}
			}
		} else {
			if budget.limits.MaxAssetRunBytes > 0 && available < 2 {
				if budget.reserved > 0 {
					budget.cond.Wait()
					continue
				}
				resource := fetchedResource{Status: "skipped", Error: "per-run asset byte budget cannot fit a response"}
				budget.fetched[assetURL] = resource
				budget.mu.Unlock()
				return resource
			}
			pageAvailable := budget.memory.maxBytes - budget.memoryBytes - budget.reserved
			if pageAvailable < 2 {
				if budget.reserved > 0 {
					budget.cond.Wait()
					continue
				}
				resource := fetchedResource{Status: "skipped", Error: "configured memory budget cannot fit an asset response"}
				budget.fetched[assetURL] = resource
				budget.mu.Unlock()
				return resource
			}
			responseLimit = pageAvailable - 1
			if budget.limits.MaxAssetResponseBytes > 0 {
				responseLimit = min(responseLimit, budget.limits.MaxAssetResponseBytes)
			}
			if budget.limits.MaxAssetRunBytes > 0 {
				responseLimit = min(responseLimit, available-1)
			}
			reservation = responseLimit + 1
		}
		budget.reserved += reservation
		budget.requests++
		budget.inflight[assetURL] = true
		break
	}
	budget.mu.Unlock()
	var bytesRead int64
	var fetched assetFlightResult
	memoryReserved := false
	defer func() {
		budget.mu.Lock()
		budget.reserved -= reservation
		budget.totalBytes += bytesRead
		if memoryReserved {
			var retained int64
			if !fetched.fromCache {
				retained = int64(len(result.Content))
				budget.memoryBytes += retained
			}
			budget.memory.commit(reservation, retained)
		}
		delete(budget.inflight, assetURL)
		budget.fetched[assetURL] = result
		budget.cond.Broadcast()
		budget.mu.Unlock()
	}()
	if budget.memory != nil {
		if !budget.memory.acquirePage(ctx, budget) {
			result = fetchedResource{Status: "skipped", Error: "asset response does not fit the configured memory budget"}
			if err := ctx.Err(); err != nil {
				result.Error = "crawl context canceled while waiting for memory"
			}
			budget.mu.Lock()
			budget.requests--
			budget.mu.Unlock()
			return result
		}
		if budget.shared != nil {
			key := sharedAssetKey(assetURL, page.AccessProfile, origin, headers, responseLimit)
			if cached, ok := budget.shared.cachedResult(key, budget); ok {
				fetched = cached
				bytesRead = cached.bytesRead
				result = cached.resource
				return result
			}
		}
		if !budget.memory.reserve(ctx, reservation, budget.memoryBytes, budget) {
			result = fetchedResource{Status: "skipped", Error: "asset response does not fit the configured memory budget"}
			if err := ctx.Err(); err != nil {
				result.Error = "crawl context canceled while waiting for memory"
			}
			budget.memory.release(0, budget)
			budget.mu.Lock()
			budget.requests--
			budget.mu.Unlock()
			return result
		}
		memoryReserved = true
	}

	fetch := func() assetFlightResult {
		resource, read := fetchAssetHTTP(ctx, site, page, pageURL, assetURL, headers, validators, responseLimit)
		return assetFlightResult{resource: resource, bytesRead: read}
	}
	if budget.shared == nil {
		fetched = fetch()
	} else {
		fetched = budget.shared.fetchWithBudget(
			ctx, sharedAssetKey(assetURL, page.AccessProfile, origin, headers, responseLimit), budget, fetch,
		)
	}
	bytesRead = fetched.bytesRead
	result = fetched.resource
	return result
}

func fetchAssetHTTP(ctx context.Context, site *registry.Registry, page registry.Page, pageURL *url.URL, assetURL string, headers nethttp.Header, validators *assetValidators, responseLimit int64) (fetchedResource, int64) {
	response, requestErr := crawlerhttp.DoWithRedirectPolicy(
		ctx,
		nethttp.MethodGet,
		assetURL,
		headers,
		nil,
		func(request *nethttp.Request) bool {
			if page.AccessProfile == registry.Authenticated &&
				(request.URL.Scheme != "https" || !strings.EqualFold(request.URL.Host, pageURL.Host)) {
				return false
			}
			return site.AllowsAssetURL(request.URL.String())
		},
	)
	if requestErr != nil {
		return fetchedResource{Status: "failed", Error: "asset request failed"}, 0
	}
	defer response.Body.Close()

	resource := fetchedResource{
		ResponseCode: response.StatusCode,
		ContentType:  response.Header.Get("Content-Type"),
		ETag:         response.Header.Get("ETag"),
		LastModified: response.Header.Get("Last-Modified"),
	}
	if response.Request != nil {
		resource.ResponseURL = response.Request.URL.String()
	}
	if response.Request == nil || !site.AllowsAssetURL(response.Request.URL.String()) {
		resource.Status = "failed"
		resource.Error = "asset final URL is outside the asset-domain allowlist"
		return resource, 0
	}
	if response.StatusCode == nethttp.StatusNotModified {
		if validators == nil || (validators.etag == "" && validators.lastModified == "") {
			resource.Status = "failed"
			resource.Error = "asset returned 304 without a stored validator"
		} else {
			resource.Status = "not_modified"
		}
		return resource, 0
	}
	if response.StatusCode != nethttp.StatusOK {
		resource.Status = "failed"
		resource.Error = fmt.Sprintf("asset returned HTTP status %d", response.StatusCode)
		if response.StatusCode >= 300 && response.StatusCode < 400 {
			resource.Error = "asset redirect was blocked by the asset-domain policy"
		}
		return resource, 0
	}
	content, readErr := readWithLimit(response.Body, responseLimit)
	bytesRead := int64(len(content))
	if readErr != nil {
		resource.Status = "failed"
		resource.Error = "asset response could not be read"
		return resource, bytesRead
	}
	if responseLimit > 0 && int64(len(content)) > responseLimit {
		resource.Status = "failed"
		resource.Error = "asset response exceeded the configured size limit"
		return resource, bytesRead
	}

	resource.Status = "archived"
	resource.Content = content
	return resource, bytesRead
}

func weakETagsMatch(first, second string) bool {
	validOpaqueTag := func(tag string) bool {
		if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
			return false
		}
		for i := 1; i < len(tag)-1; i++ {
			if tag[i] < 0x21 || tag[i] == 0x22 || tag[i] == 0x7f {
				return false
			}
		}
		return true
	}
	first = strings.TrimPrefix(first, "W/")
	second = strings.TrimPrefix(second, "W/")
	return first == second && validOpaqueTag(first)
}

func readPreviousBundleContent(root string, state archive.BundleValidatorState, responseLimit int64) ([]byte, error) {
	return readPreviousBundleContentWithMemory(context.Background(), root, state, responseLimit, nil, nil)
}

func readPreviousBundleContentWithMemory(ctx context.Context, root string, state archive.BundleValidatorState, responseLimit int64, memory *assetMemoryBudget, budget *assetCaptureBudget) ([]byte, error) {
	if state.SHA256 == "" || state.ArchivePath == "" ||
		filepath.IsAbs(state.ArchivePath) || strings.Contains(state.ArchivePath, "\\") {
		return nil, fmt.Errorf("previous bundle path or digest is invalid")
	}
	relativePath := filepath.Clean(filepath.FromSlash(state.ArchivePath))
	if relativePath == "." || relativePath == ".." ||
		strings.HasPrefix(relativePath, ".."+string(filepath.Separator)) ||
		!strings.HasPrefix(filepath.ToSlash(relativePath), "bundles/") ||
		(filepath.Base(relativePath) != "bundle.js" && filepath.Base(relativePath) != "bundle.css") {
		return nil, fmt.Errorf("previous bundle path is outside the bundle archive")
	}
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve archive root: %w", err)
	}
	rootPath, err = filepath.EvalSymlinks(rootPath)
	if err != nil {
		return nil, fmt.Errorf("resolve archive root symlinks: %w", err)
	}
	bundlePath, err := filepath.EvalSymlinks(filepath.Join(rootPath, relativePath))
	if err != nil {
		return nil, fmt.Errorf("resolve previous bundle: %w", err)
	}
	withinRoot, err := filepath.Rel(rootPath, bundlePath)
	if err != nil || withinRoot == ".." || strings.HasPrefix(withinRoot, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("previous bundle resolves outside the archive root")
	}
	file, err := os.Open(bundlePath)
	if err != nil {
		return nil, fmt.Errorf("open previous bundle: %w", err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat previous bundle: %w", err)
	}
	size := info.Size()
	if responseLimit > 0 && size > responseLimit {
		return nil, fmt.Errorf("previous bundle exceeds the asset response limit")
	}
	if memory != nil {
		budget.mu.Lock()
		pageRetained := budget.memoryBytes
		budget.mu.Unlock()
		if !memory.reserve(ctx, size, pageRetained, budget) {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("wait for memory to read previous bundle: %w", err)
			}
			return nil, fmt.Errorf("previous bundle does not fit the configured memory budget")
		}
	}
	var memoryCommitted bool
	defer func() {
		if memory != nil && !memoryCommitted {
			memory.commit(size, 0)
		}
	}()
	content, err := readWithLimit(file, responseLimit)
	if err != nil {
		return nil, fmt.Errorf("read previous bundle: %w", err)
	}
	if responseLimit > 0 && int64(len(content)) > responseLimit {
		return nil, fmt.Errorf("previous bundle exceeds the asset response limit")
	}
	digest := sha256.Sum256(content)
	if hex.EncodeToString(digest[:]) != state.SHA256 {
		return nil, fmt.Errorf("previous bundle digest does not match page state")
	}
	if memory != nil {
		memory.commit(size, int64(len(content)))
		memoryCommitted = true
		budget.mu.Lock()
		budget.memoryBytes += int64(len(content))
		budget.mu.Unlock()
	}
	return content, nil
}

func miscAssetFromResource(assetURL, kind string, resource fetchedResource) archive.MiscAsset {
	return archive.MiscAsset{
		URL: assetURL, Kind: kind, Status: resource.Status,
		ContentType: resource.ContentType, Content: resource.Content, Error: resource.Error,
	}
}

func bundleCaptureStatus(bundles []archive.BundleMetadata, truncated bool) string {
	archived := 0
	for _, bundle := range bundles {
		if bundle.FetchStatus == "excluded" {
			continue
		} else if bundle.FetchStatus == "archived" || bundle.FetchStatus == "not_modified" {
			archived++
		} else {
			truncated = true
		}
	}
	if !truncated {
		return "complete"
	}
	if archived == 0 {
		return "failed"
	}
	return "partial"
}

func lockPageRun(page registry.Page) func() {
	key := page.Key + "\x00" + page.AccessProfile
	lock, _ := pageRunLocks.LoadOrStore(key, &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	return mutex.Unlock
}

type assetReference struct {
	rawURL  string
	baseURL *url.URL
	kind    string
}

func captureMiscAssets(ctx context.Context, site *registry.Registry, page registry.Page, pageURL *url.URL, pageHeaders nethttp.Header, document *gohtml.Node, budget *assetCaptureBudget) ([]archive.MiscAsset, bool) {
	queue, truncated := discoverMiscAssetReferences(document, pageURL, budget.limits.MaxAssetsPerRun)
	queued := make(map[string]struct{}, len(queue))
	for _, reference := range queue {
		queued[assetReferenceKey(reference)] = struct{}{}
	}

	assets := make([]archive.MiscAsset, 0, len(queue))
	seenURLs := make(map[string]struct{}, len(queue))
	batchEnd := 0
	for index := 0; index < len(queue); index++ {
		if index == batchEnd {
			batchEnd = len(queue)
			var jobs []assetFetchJob
			for _, pending := range queue[index:batchEnd] {
				assetURL, err := resolveAssetURL(pending.baseURL, pending.rawURL, site)
				if err == nil {
					jobs = append(jobs, assetFetchJob{url: assetURL})
				}
			}
			prefetchAssets(ctx, site, page, pageURL, pageHeaders, budget, jobs)
		}
		reference := queue[index]
		assetURL, err := resolveAssetURL(reference.baseURL, reference.rawURL, site)
		if err != nil {
			normalized, normalizeErr := normalizeBundleURL(reference.baseURL, reference.rawURL)
			if reference.kind == "javascript" && normalizeErr == nil && !site.AllowsAssetURL(normalized) {
				assets = append(assets, archive.MiscAsset{
					URL: normalized, Kind: reference.kind, Status: "excluded",
					Error: "asset host is outside the asset-domain allowlist",
				})
				continue
			}
			assets = append(assets, archive.MiscAsset{
				URL: reference.rawURL, Kind: reference.kind, Status: "rejected",
				Error: "asset URL is invalid or outside the asset-domain allowlist",
			})
			continue
		}
		if _, exists := seenURLs[assetURL]; exists {
			continue
		}
		seenURLs[assetURL] = struct{}{}

		if err := ctx.Err(); err != nil {
			assets = append(assets, archive.MiscAsset{
				URL: assetURL, Kind: reference.kind, Status: "skipped", Error: "crawl context canceled",
			})
			break
		}
		resource, exists := budget.fetched[assetURL]
		if !exists {
			if countLimitReached(budget.limits.MaxAssetsPerRun, budget.requests) ||
				byteLimitReached(budget.limits.MaxAssetRunBytes, budget.totalBytes) {
				truncated = true
				assets = append(assets, archive.MiscAsset{
					URL: assetURL, Kind: reference.kind, Status: "skipped",
					Error: "per-run asset request or byte limit reached",
				})
				break
			}
			resource = fetchAsset(ctx, site, page, pageURL, pageHeaders, assetURL, budget, nil)
		}
		assets = append(assets, miscAssetFromResource(assetURL, reference.kind, resource))
		if resource.Status == "skipped" {
			truncated = true
		}

		if resource.Status == "archived" && reference.kind == "stylesheet" && isCSSAsset(assetURL, resource.ContentType) {
			cssURLs, cssTruncated := cssImageURLs(string(resource.Content), budget.limits.MaxAssetsPerRun)
			if cssTruncated {
				truncated = true
			}
			for _, cssURL := range cssURLs {
				cssBase, _ := url.Parse(resource.ResponseURL)
				cssReference := assetReference{rawURL: cssURL, baseURL: cssBase, kind: "image"}
				key := assetReferenceKey(cssReference)
				if _, exists := queued[key]; exists {
					continue
				}
				if countLimitReached(budget.limits.MaxAssetsPerRun, len(queue)) {
					truncated = true
					continue
				}
				queued[key] = struct{}{}
				queue = append(queue, cssReference)
			}
		}
	}
	return assets, truncated
}

func discoverMiscAssetReferences(document *gohtml.Node, pageURL *url.URL, limit int) ([]assetReference, bool) {
	var references []assetReference
	seen := make(map[string]struct{})
	truncated := false
	var visit func(*gohtml.Node, bool)
	add := func(rawURL, kind string) {
		rawURL = strings.TrimSpace(rawURL)
		if rawURL != "" {
			key := kind + "\x00" + rawURL
			if _, exists := seen[key]; exists {
				return
			}
			if countLimitReached(limit, len(references)) {
				truncated = true
				return
			}
			seen[key] = struct{}{}
			references = append(references, assetReference{rawURL: rawURL, baseURL: pageURL, kind: kind})
		}
	}
	addSrcset := func(value, kind string) {
		srcsetLimit := 0
		if limit > 0 {
			srcsetLimit = limit + 1
		}
		urls := parseSrcset(value, srcsetLimit)
		if limit > 0 && len(urls) > limit {
			truncated = true
		}
		for _, rawURL := range urls {
			add(rawURL, kind)
		}
	}

	visit = func(node *gohtml.Node, inPicture bool) {
		isPicture := inPicture || (node.Type == gohtml.ElementNode && strings.EqualFold(node.Data, "picture"))
		if node.Type == gohtml.ElementNode {
			switch strings.ToLower(node.Data) {
			case "script":
				if source, ok := html.Attribute(node, "src"); ok {
					add(source, "javascript")
				}
			case "link":
				rel, _ := html.Attribute(node, "rel")
				as, _ := html.Attribute(node, "as")
				href, hasHref := html.Attribute(node, "href")
				if hasHref && (hasRelToken(rel, "stylesheet") ||
					(hasRelToken(rel, "preload") && (strings.EqualFold(as, "style") || strings.EqualFold(as, "script")))) {
					kind := "stylesheet"
					if strings.EqualFold(as, "script") {
						kind = "javascript"
					}
					add(href, kind)
				} else if hasHref && hasRelToken(rel, "preload") && strings.EqualFold(as, "image") {
					add(href, "image")
				}
			case "img":
				if source, ok := html.Attribute(node, "src"); ok {
					add(source, "image")
				}
				if sourceSet, ok := html.Attribute(node, "srcset"); ok {
					addSrcset(sourceSet, "image")
				}
			case "source":
				sourceType, _ := html.Attribute(node, "type")
				if isPicture || strings.HasPrefix(strings.ToLower(sourceType), "image/") {
					if source, ok := html.Attribute(node, "src"); ok {
						add(source, "image")
					}
					if sourceSet, ok := html.Attribute(node, "srcset"); ok {
						addSrcset(sourceSet, "image")
					}
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child, isPicture)
		}
	}
	visit(document, false)
	return references, truncated
}

func parseSrcset(value string, limit int) []string {
	var urls []string
	for index := 0; index < len(value); {
		for index < len(value) && (value[index] == ',' || value[index] == ' ' || value[index] == '\t' || value[index] == '\n' || value[index] == '\r' || value[index] == '\f') {
			index++
		}
		if index == len(value) {
			break
		}
		start := index
		for index < len(value) && value[index] != ' ' && value[index] != '\t' && value[index] != '\n' && value[index] != '\r' && value[index] != '\f' {
			index++
		}
		candidate := value[start:index]
		hasSeparator := strings.HasSuffix(candidate, ",")
		candidate = strings.TrimRight(candidate, ",")
		if candidate != "" && !strings.HasPrefix(strings.ToLower(candidate), "data:") {
			urls = append(urls, candidate)
			if limit > 0 && len(urls) >= limit {
				break
			}
		}
		if !hasSeparator {
			for index < len(value) && value[index] != ',' {
				index++
			}
			if index < len(value) {
				index++
			}
		}
	}
	return urls
}

func cssImageURLs(content string, limit int) ([]string, bool) {
	content = cssCommentPattern.ReplaceAllString(content, "")
	matchLimit := -1
	if limit > 0 {
		matchLimit = limit + 1
	}
	matches := cssURLPattern.FindAllStringSubmatch(content, matchLimit)
	truncated := limit > 0 && len(matches) > limit
	if truncated {
		matches = matches[:limit]
	}
	var urls []string
	for _, match := range matches {
		rawURL := match[1]
		if rawURL == "" {
			rawURL = match[2]
		}
		if rawURL == "" {
			rawURL = strings.TrimSpace(match[3])
		}
		if isImageAssetURL(rawURL) && !strings.HasPrefix(strings.ToLower(rawURL), "data:") {
			urls = append(urls, rawURL)
		}
	}
	return urls, truncated
}

func isImageAssetURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	switch strings.ToLower(filepath.Ext(parsed.Path)) {
	case ".apng", ".avif", ".bmp", ".gif", ".ico", ".jpeg", ".jpg", ".png", ".svg", ".webp":
		return true
	default:
		return false
	}
}

func isCSSAsset(rawURL, contentType string) bool {
	if strings.Contains(strings.ToLower(contentType), "text/css") {
		return true
	}
	parsed, err := url.Parse(rawURL)
	return err == nil && strings.EqualFold(filepath.Ext(parsed.Path), ".css")
}

func hasRelToken(rel, token string) bool {
	for _, value := range strings.Fields(rel) {
		if strings.EqualFold(value, token) {
			return true
		}
	}
	return false
}

func resolveAssetURL(baseURL *url.URL, rawURL string, site *registry.Registry) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", err
	}
	if parsed.User != nil {
		return "", fmt.Errorf("asset URL contains credentials")
	}
	if !parsed.IsAbs() {
		parsed = baseURL.ResolveReference(parsed)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("unsupported asset URL scheme")
	}
	parsed.Fragment = ""
	if !site.AllowsAssetURL(parsed.String()) {
		return "", fmt.Errorf("asset host is not allowed")
	}
	return parsed.String(), nil
}

func assetReferenceKey(reference assetReference) string {
	return reference.baseURL.String() + "\x00" + reference.kind + "\x00" + reference.rawURL
}

func miscAssetCaptureStatus(assets []archive.MiscAsset, truncated bool) string {
	archived := 0
	for _, asset := range assets {
		if asset.Status == "excluded" {
			continue
		} else if asset.Status == "archived" {
			archived++
		} else {
			truncated = true
		}
	}
	if !truncated {
		return "complete"
	}
	if archived == 0 {
		return "failed"
	}
	return "partial"
}

func requestHeaders(page registry.Page) (nethttp.Header, error) {
	headers := make(nethttp.Header)
	if page.Locale != "" {
		if strings.ContainsAny(page.Locale, "\r\n") {
			return nil, fmt.Errorf("page %q has an invalid locale header value", page.Key)
		}
		headers.Set("Accept-Language", page.Locale)
	}

	if page.AccessProfile == registry.Authenticated {
		cookie := os.Getenv("ROBLOX_AUTH_COOKIE")
		if cookie == "" {
			return nil, fmt.Errorf("authenticated page %q requires ROBLOX_AUTH_COOKIE from a secure secret source", page.Key)
		}
		if strings.ContainsAny(cookie, "\r\n;") {
			return nil, fmt.Errorf("ROBLOX_AUTH_COOKIE contains invalid characters")
		}
		headers.Set("Cookie", ".ROBLOSECURITY="+cookie)
	}
	return headers, nil
}

func extractPageName(rawHTML []byte) (string, string) {
	tokenizer := gohtml.NewTokenizer(bytes.NewReader(rawHTML))
	inHead := false
	var observed string
	pageMetaCount := 0

	for {
		tokenType := tokenizer.Next()
		switch tokenType {
		case gohtml.StartTagToken, gohtml.SelfClosingTagToken:
			tagName, _ := tokenizer.TagName()
			tag := strings.ToLower(string(tagName))
			switch tag {
			case "head":
				inHead = true
				continue
			case "body":
				inHead = false
			}
			if !inHead || (tag != "page-meta" && tag != "meta") {
				continue
			}

			name := ""
			metaName := ""
			for {
				key, value, more := tokenizer.TagAttr()
				if strings.EqualFold(string(key), "data-internal-page-name") {
					name = string(value)
				} else if strings.EqualFold(string(key), "name") {
					metaName = string(value)
				}
				if !more {
					break
				}
			}
			if tag == "meta" && !strings.EqualFold(metaName, "page-meta") {
				continue
			}
			pageMetaCount++
			if pageMetaCount > 1 {
				return "", "multiple page-meta elements in HTML head"
			}
			observed = strings.TrimSpace(name)
			if observed == "" {
				return "", "page-meta is missing a non-empty data-internal-page-name"
			}
		case gohtml.EndTagToken:
			tagName, _ := tokenizer.TagName()
			if strings.EqualFold(string(tagName), "head") {
				inHead = false
			}
		case gohtml.ErrorToken:
			if err := tokenizer.Err(); err != io.EOF {
				return "", fmt.Sprintf("tokenize page identity: %v", err)
			}
			if pageMetaCount == 0 {
				return "", "page-meta element was not found in HTML head"
			}
			return observed, ""
		}
	}
}
