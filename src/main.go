package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"syscall"

	"github.com/golang/glog"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/alerting"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/archive"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/crawler"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/daemon"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/flags"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/http"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/registry"
)

var applicationName string
var buildMode string
var commitSha string

// Pre-setup, runs before main.
func init() {
	flags.SetupFlags(applicationName, buildMode, commitSha)
}

// Main entrypoint.
func main() {
	if *flags.HelpFlag {
		flag.Usage()

		return
	}

	pageRegistry, err := registry.Load(*flags.PageRegistryPath, *flags.PageNameMapPath)
	if err != nil {
		glog.Fatalf("Error loading page registry: %v", err)
	}
	glog.Infof("Loaded page registry: %d configured pages, %d enabled", len(pageRegistry.Pages()), len(pageRegistry.EnabledPages()))
	var pages []registry.Page
	switch {
	case *flags.PageKey == "" && *flags.AccessProfile == "":
		pages = pageRegistry.EnabledPages()
	case *flags.PageKey == "" || *flags.AccessProfile == "":
		glog.Fatalf("--page-key and --access-profile must be provided together")
	default:
		page, err := pageRegistry.FindPage(*flags.PageKey, *flags.AccessProfile)
		if err != nil {
			glog.Fatalf("Error selecting page: %v", err)
		}
		pages = []registry.Page{page}
	}
	if len(pages) == 0 {
		glog.Fatalf("No enabled pages are available to crawl")
	}
	if *flags.MaxConcurrency < 1 {
		glog.Fatalf("--max-concurrency must be greater than zero")
	}
	if *flags.MaxAssetConcurrency < 1 || *flags.MaxAssetsPerRun < 1 || *flags.MaxBundleReferencesPerPage < 1 ||
		*flags.MaxAssetResponseBytes < 1 || *flags.MaxAssetRunBytes < 1 {
		glog.Fatalf("Crawl limits must be greater than zero")
	}
	work := func(ctx context.Context) error {
		return crawler.RunPagesWithOptions(ctx, pageRegistry, pages, *flags.ArchiveRoot, crawler.RunOptions{
			GitIntegrationEnabled:    *flags.GitIntegrationEnabled,
			GitHubIntegrationEnabled: *flags.GitHubIntegrationEnabled,
			Limits: crawler.CrawlLimits{
				MaxAssetsPerRun:            *flags.MaxAssetsPerRun,
				MaxBundleReferencesPerPage: *flags.MaxBundleReferencesPerPage,
				MaxAssetResponseBytes:      *flags.MaxAssetResponseBytes,
				MaxAssetRunBytes:           *flags.MaxAssetRunBytes,
				MaxAssetConcurrency:        *flags.MaxAssetConcurrency,
			},
			GitHubConfig: archive.GitHubConfig{
				RemoteURL:  *flags.GitHubRemoteURL,
				Username:   *flags.GitHubUsername,
				Token:      os.Getenv("GITHUB_TOKEN"),
				SSHKeyPath: *flags.GitHubSSHKeyPath,
			},
		}, *flags.MaxConcurrency)
	}

	http.Setup()
	alerting.Setup()
	defer glog.Flush()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGABRT, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *flags.Pulse {
		err := work(ctx)
		if err != nil {
			glog.Fatalf("Error during work: %v", err)
		}

		return
	}

	if err := daemon.Run(ctx, work); err != nil {
		glog.Fatalf("Error running daemon: %v", err)
	}
}
