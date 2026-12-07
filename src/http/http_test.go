package http

import (
	"context"
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDoPassesRequestDetails(t *testing.T) {
	server := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if r.Method != nethttp.MethodPost {
			t.Errorf("method = %q; want %q", r.Method, nethttp.MethodPost)
		}
		if got := r.Header.Get("X-Crawl-Test"); got != "present" {
			t.Errorf("header = %q; want %q", got, "present")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		if got := string(body); got != "payload" {
			t.Errorf("body = %q; want %q", got, "payload")
		}
		w.WriteHeader(nethttp.StatusCreated)
	}))
	defer server.Close()

	headers := nethttp.Header{"X-Crawl-Test": []string{"present"}}
	response, err := Do(context.Background(), nethttp.MethodPost, server.URL, headers, strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != nethttp.StatusCreated {
		t.Fatalf("status = %d; want %d", response.StatusCode, nethttp.StatusCreated)
	}
}

func TestDoHonorsRequestContext(t *testing.T) {
	requestStarted := make(chan struct{})
	server := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		close(requestStarted)
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		response, err := Do(ctx, nethttp.MethodGet, server.URL, nil, nil)
		if response != nil {
			response.Body.Close()
		}
		result <- err
	}()

	<-requestStarted
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("Do() error = nil; want cancellation error")
		}
	case <-time.After(time.Second):
		t.Fatal("Do() did not return after request context cancellation")
	}
}

func TestDoWithRedirectPolicyDoesNotFollowRejectedRedirect(t *testing.T) {
	destinationRequest := make(chan struct{}, 1)
	destination := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		destinationRequest <- struct{}{}
		w.WriteHeader(nethttp.StatusOK)
	}))
	defer destination.Close()

	source := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		nethttp.Redirect(w, r, destination.URL, nethttp.StatusFound)
	}))
	defer source.Close()

	allowedHost := strings.TrimPrefix(source.URL, "http://")
	response, err := DoWithRedirectPolicy(context.Background(), nethttp.MethodGet, source.URL, nil, nil, func(request *nethttp.Request) bool {
		return request.URL.Host == allowedHost
	})
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != nethttp.StatusFound {
		t.Fatalf("status = %d; want %d", response.StatusCode, nethttp.StatusFound)
	}
	select {
	case <-destinationRequest:
		t.Fatal("rejected redirect destination received a request")
	default:
	}
}
