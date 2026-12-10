package crawler

import (
	"context"
	"fmt"
	nethttp "net/http"
	"net/url"
	"path"
	"strings"

	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/archive"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/registry"
)

type robloxSourceDownload struct {
	path          string
	url           string
	bundleIndexes []int
}

func robloxSourceFileReference(pageURL *url.URL, rawPath string) (string, string, error) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" || strings.ContainsAny(rawPath, "\\\x00?#") || strings.HasPrefix(rawPath, "//") {
		return "", "", fmt.Errorf("invalid Roblox source path")
	}

	switch {
	case strings.HasPrefix(rawPath, "~/"):
		rawPath = strings.TrimPrefix(rawPath, "~/")
	case strings.HasPrefix(rawPath, "/"):
		rawPath = strings.TrimLeft(rawPath, "/")
	default:
		rawPath = path.Join("js", rawPath)
	}
	sourcePath := path.Clean(rawPath)
	if sourcePath == "." || sourcePath == ".." || strings.HasPrefix(sourcePath, "../") ||
		strings.HasPrefix(sourcePath, "/") {
		return "", "", fmt.Errorf("Roblox source path escapes the site root")
	}

	sourceURL := *pageURL
	sourceURL.Path = "/" + sourcePath
	sourceURL.RawPath = ""
	sourceURL.RawQuery = ""
	sourceURL.Fragment = ""
	return sourcePath, sourceURL.String(), nil
}

func captureRobloxSourceFiles(
	ctx context.Context,
	site *registry.Registry,
	page registry.Page,
	pageURL *url.URL,
	pageHeaders nethttp.Header,
	budget *assetCaptureBudget,
	bundles []archive.BundleMetadata,
	downloads []robloxSourceDownload,
) ([]archive.RecoveredSource, bool) {
	if len(downloads) == 0 {
		return nil, false
	}

	budget.mu.Lock()
	remainingRequests := len(downloads)
	if budget.limits.MaxAssetsPerRun > 0 {
		remainingRequests = max(0, budget.limits.MaxAssetsPerRun-budget.requests)
	}
	selected := make(map[string]bool, len(downloads))
	jobs := make([]assetFetchJob, 0, min(remainingRequests, len(downloads)))
	truncated := false
	for _, download := range downloads {
		if !site.AllowsAssetURL(download.url) {
			truncated = true
			continue
		}
		if _, fetched := budget.fetched[download.url]; fetched {
			selected[download.url] = true
			continue
		}
		if budget.limits.MaxAssetsPerRun > 0 && remainingRequests <= 0 {
			truncated = true
			continue
		}
		selected[download.url] = true
		jobs = append(jobs, assetFetchJob{url: download.url})
		remainingRequests--
	}
	budget.mu.Unlock()
	prefetchAssets(ctx, site, page, pageURL, pageHeaders, budget, jobs)

	sources := make([]archive.RecoveredSource, 0, len(downloads))
	for _, download := range downloads {
		if !selected[download.url] {
			continue
		}
		resource, exists := budget.fetched[download.url]
		if !exists {
			resource = fetchAsset(ctx, site, page, pageURL, pageHeaders, download.url, budget, nil)
		}
		if resource.ResponseCode == nethttp.StatusNotFound {
			continue
		}
		if resource.Status != "archived" || strings.Contains(strings.ToLower(resource.ContentType), "text/html") {
			truncated = true
			continue
		}
		for _, bundleIndex := range download.bundleIndexes {
			bundle := bundles[bundleIndex]
			sources = append(sources, archive.RecoveredSource{
				Path: download.path, Content: string(resource.Content),
				BundleURL: bundle.URL, BundleName: bundle.BundleName,
			})
		}
	}
	return sources, truncated
}

func (download *robloxSourceDownload) addBundleIndex(index int) {
	for _, existing := range download.bundleIndexes {
		if existing == index {
			return
		}
	}
	download.bundleIndexes = append(download.bundleIndexes, index)
}
