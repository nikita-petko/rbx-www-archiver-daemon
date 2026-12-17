package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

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
	glog.Infof("Loaded page registry: %d configured page/profile runs, %d enabled", len(pageRegistry.Pages()), len(pageRegistry.EnabledPages()))
	if *flags.MaxConcurrency < 1 {
		glog.Fatalf("--max-concurrency must be greater than zero")
	}
	if *flags.MaxAssetConcurrency < 1 || *flags.MaxAssetsPerRun < 0 || *flags.MaxBundleReferencesPerPage < 0 ||
		*flags.MaxAssetResponseBytes < 0 || *flags.MaxAssetRunBytes < 0 || *flags.MaxCommittedMemoryBytes < 0 {
		glog.Fatalf("Crawl limits are invalid")
	}
	mode := archive.LayoutMode(*flags.ArchiveLayout)
	if err := mode.Validate(); err != nil {
		glog.Fatalf("Invalid archive layout: %v", err)
	}
	sourceMode := archive.SourceLayoutMode(*flags.SourceLayout)
	if err := sourceMode.Validate(); err != nil {
		glog.Fatalf("Invalid source layout: %v", err)
	}
	work := func(ctx context.Context) error {
		started := time.Now()
		githubConfig := archive.GitHubConfig{
			RemoteURL:  *flags.GitHubRemoteURL,
			Username:   *flags.GitHubUsername,
			Token:      os.Getenv("GITHUB_TOKEN"),
			SSHKeyPath: *flags.GitHubSSHKeyPath,
		}
		if *flags.GitHubIntegrationEnabled {
			if err := archive.SyncGitHub(ctx, *flags.ArchiveRoot, githubConfig); err != nil {
				return fmt.Errorf("synchronize archive from GitHub: %w", err)
			}
		}
		pages, warning, err := crawler.SelectCrawlPages(ctx, pageRegistry, *flags.PageKeys, *flags.AccessProfiles, os.Getenv("ROBLOX_AUTH_COOKIE"))
		if err != nil {
			glog.Infof("Crawl summary\n  Result:       preflight failed\n  Started:      %s | elapsed: %s", started.UTC().Format(time.RFC3339), time.Since(started).Round(time.Millisecond))
			return err
		}
		if warning != "" {
			glog.Warning(warning)
		}
		return crawler.RunPagesWithOptions(ctx, pageRegistry, pages, *flags.ArchiveRoot, crawler.RunOptions{
			StartedAt:                      started,
			Progress:                       true,
			BatchMode:                      *flags.BatchMode,
			DownloadRobloxSources:          *flags.DownloadRobloxSources,
			ChangeDetectionBundleLinksOnly: *flags.ChangeDetectionBundleLinksOnly,
			GitIntegrationEnabled:          *flags.GitIntegrationEnabled,
			GitCommitFilter:                *flags.GitCommitFilter,
			GitCommitCategorization:        *flags.GitCommitCategorization,
			GitHubIntegrationEnabled:       *flags.GitHubIntegrationEnabled,
			LayoutMode:                     mode,
			OmitRegistryKeyFromPaths:       *flags.OmitRegistryKeyFromPaths,
			SourceLayout:                   sourceMode,
			Limits: crawler.CrawlLimits{
				MaxAssetsPerRun:            *flags.MaxAssetsPerRun,
				MaxBundleReferencesPerPage: *flags.MaxBundleReferencesPerPage,
				MaxAssetResponseBytes:      *flags.MaxAssetResponseBytes,
				MaxAssetRunBytes:           *flags.MaxAssetRunBytes,
				MaxAssetConcurrency:        *flags.MaxAssetConcurrency,
				MaxCommittedMemoryBytes:    *flags.MaxCommittedMemoryBytes,
				ZeroMeansUnlimited:         true,
			},
			GitHubConfig: githubConfig,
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
