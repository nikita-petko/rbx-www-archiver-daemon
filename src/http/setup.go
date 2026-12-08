package http

import (
	"context"
	nethttp "net/http"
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
	// The retryable client's default logger includes full URLs, including queries.
	client.Logger = nil
	client.RetryMax = maxRetries
	client.HTTPClient.Timeout = requestTimeout
	client.RequestLogHook = func(_ retryablehttp.Logger, request *nethttp.Request, retry int) {
		if glog.V(53) {
			glog.Infof("HTTP request method=%s %s attempt=%d", request.Method, DescribeTarget(request.URL.String()), retry+1)
		}
	}
	client.ResponseLogHook = func(_ retryablehttp.Logger, response *nethttp.Response) {
		if glog.V(53) && response.Request != nil {
			glog.Infof("HTTP response method=%s %s status=%d", response.Request.Method, DescribeTarget(response.Request.URL.String()), response.StatusCode)
		}
	}
	client.CheckRetry = func(ctx context.Context, response *nethttp.Response, requestErr error) (bool, error) {
		retry, err := retryablehttp.DefaultRetryPolicy(ctx, response, requestErr)
		if (retry || requestErr != nil) && bool(glog.V(53)) {
			status := 0
			if response != nil {
				status = response.StatusCode
			}
			glog.Infof("HTTP retry decision status=%d request_error=%t retry=%t", status, requestErr != nil, retry)
		}
		return retry, err
	}

	return client
}

var gHttpClient = newClient()

func Setup() {
	glog.Info("HTTP client setup complete")
}
