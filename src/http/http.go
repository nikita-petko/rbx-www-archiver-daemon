package http

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	nethttp "net/http"
	"net/url"

	"github.com/hashicorp/go-retryablehttp"
)

// DescribeTarget identifies a URL without logging its path, query or credentials.
func DescribeTarget(rawURL string) string {
	digest := sha256.Sum256([]byte(rawURL))
	host := ""
	if parsed, err := url.Parse(rawURL); err == nil {
		host = parsed.Hostname()
	}
	return fmt.Sprintf("host=%q url_id=%x", host, digest[:6])
}

// Client returns the global HTTP client instance used for making requests.
func Client() *retryablehttp.Client {
	return gHttpClient
}

// Do sends a request using the retryable client and returns the response.
// The caller must close the response body when a response is returned.
func Do(ctx context.Context, method, target string, headers nethttp.Header, body io.Reader) (*nethttp.Response, error) {
	return do(gHttpClient, ctx, method, target, headers, body)
}

// DoWithRedirectPolicy sends a request and applies allowRedirect to every
// redirect target before the target is requested. A rejected redirect is
// returned as a 3xx response without following it.
func DoWithRedirectPolicy(ctx context.Context, method, target string, headers nethttp.Header, body io.Reader, allowRedirect func(*nethttp.Request) bool) (*nethttp.Response, error) {
	client := newClient()
	client.HTTPClient.Transport = gHttpClient.HTTPClient.Transport
	client.HTTPClient.CheckRedirect = func(request *nethttp.Request, _ []*nethttp.Request) error {
		if allowRedirect != nil && !allowRedirect(request) {
			return nethttp.ErrUseLastResponse
		}
		return nil
	}

	return do(client, ctx, method, target, headers, body)
}

func do(client *retryablehttp.Client, ctx context.Context, method, target string, headers nethttp.Header, body io.Reader) (*nethttp.Response, error) {
	request, err := retryablehttp.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	request.Header = headers.Clone()

	return client.Do(request)
}
