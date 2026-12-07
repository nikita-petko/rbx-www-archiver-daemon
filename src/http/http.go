package http

import (
	"context"
	"io"
	nethttp "net/http"

	"github.com/hashicorp/go-retryablehttp"
)

// Client returns the global HTTP client instance used for making requests.
func Client() *retryablehttp.Client {
	return gHttpClient
}

// Do sends a request using the retryable client and returns the response.
// The caller must close the response body when a response is returned.
func Do(ctx context.Context, method, target string, headers nethttp.Header, body io.Reader) (*nethttp.Response, error) {
	request, err := retryablehttp.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	request.Header = headers.Clone()

	return gHttpClient.Do(request)
}
