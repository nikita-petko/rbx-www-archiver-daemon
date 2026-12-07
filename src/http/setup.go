package http

import (
	"time"

	"github.com/golang/glog"
	"github.com/hashicorp/go-retryablehttp"
)

const (
	requestTimeout = 30 * time.Second
	maxRetries     = 3
)

func newClient() *retryablehttp.Client {
	client := retryablehttp.NewClient()
	client.Logger = &glogAdapter{}
	client.RetryMax = maxRetries
	client.HTTPClient.Timeout = requestTimeout

	return client
}

var gHttpClient = newClient()

func Setup() {
	glog.Info("HTTP client setup complete")
}
