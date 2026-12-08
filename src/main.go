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
	if *flags.PageKey == "" || *flags.AccessProfile == "" {
		glog.Fatalf("Both --page-key and --access-profile are required")
	}
	page, err := pageRegistry.FindPage(*flags.PageKey, *flags.AccessProfile)
	if err != nil {
		glog.Fatalf("Error selecting page: %v", err)
	}
	work := func(ctx context.Context) error {
		return crawler.RunPageWithOptions(ctx, pageRegistry, page, *flags.ArchiveRoot, crawler.RunOptions{
			GitIntegrationEnabled:    *flags.GitIntegrationEnabled,
			GitHubIntegrationEnabled: *flags.GitHubIntegrationEnabled,
			GitHubConfig: archive.GitHubConfig{
				RemoteURL:  *flags.GitHubRemoteURL,
				Username:   *flags.GitHubUsername,
				Token:      os.Getenv("GITHUB_TOKEN"),
				SSHKeyPath: *flags.GitHubSSHKeyPath,
			},
		})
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
