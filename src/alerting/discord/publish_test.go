package discord

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/go-retryablehttp"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/flags"
)

func setupTestWebhook(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	previousURL := *flags.DiscordWebHookUri
	previousClient := gDiscordHttpClient
	*flags.DiscordWebHookUri = server.URL
	gDiscordHttpClient = retryablehttp.NewClient()
	gDiscordHttpClient.RetryMax = 0
	gDiscordHttpClient.HTTPClient.Timeout = time.Second
	t.Cleanup(func() {
		*flags.DiscordWebHookUri = previousURL
		gDiscordHttpClient = previousClient
	})
}

func TestPublishEmbedAcceptsSuccessfulResponse(t *testing.T) {
	setupTestWebhook(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %q; want POST", r.Method)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json; charset=UTF-8" {
			t.Errorf("Content-Type = %q", got)
		}
		w.WriteHeader(http.StatusOK)
	})

	if err := PublishEmbed(context.Background(), "title", "description", 0); err != nil {
		t.Fatalf("PublishEmbed() error = %v; want nil", err)
	}
}

func TestPublishEmbedReturnsUnsuccessfulResponse(t *testing.T) {
	setupTestWebhook(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(*flags.DiscordWebHookUri))
	})

	err := PublishEmbed(context.Background(), "title", "description", 0)
	if err == nil || !strings.Contains(err.Error(), "HTTP status 403") {
		t.Fatalf("PublishEmbed() error = %v; want HTTP status 403", err)
	}
	if strings.Contains(err.Error(), *flags.DiscordWebHookUri) {
		t.Fatal("PublishEmbed() error exposed the Discord webhook URL")
	}
}
