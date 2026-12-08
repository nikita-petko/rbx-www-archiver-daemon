package http

import (
	"context"
	"fmt"
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestVerboseHTTPLogging(t *testing.T) {
	for _, level := range []int{50, 53, 10000} {
		t.Run(fmt.Sprint(level), func(t *testing.T) {
			command := exec.Command(os.Args[0], "-test.run=^TestVerboseHTTPLoggingHelper$", "-logtostderr=true", fmt.Sprintf("-v=%d", level))
			command.Env = append(os.Environ(), "ARCHIVER_VERBOSE_TEST=1")
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("verbose logging helper: %v: %s", err, output)
			}
			logs := string(output)
			hasRequest := strings.Contains(logs, "HTTP request method=GET")
			if hasRequest != (level >= 53) {
				t.Fatalf("verbosity %d request logging = %t; logs: %s", level, hasRequest, logs)
			}
			if level >= 53 && (!strings.Contains(logs, "HTTP retry decision status=503") ||
				!strings.Contains(logs, "attempt=2") || !strings.Contains(logs, "status=200")) {
				t.Fatalf("verbosity %d missing retry or response diagnostics: %s", level, logs)
			}
			for _, secret := range []string{"private-secret", "query-secret", "cookie-secret"} {
				if strings.Contains(logs, secret) {
					t.Errorf("verbosity %d exposed %q in logs", level, secret)
				}
			}
		})
	}
}

func TestVerboseHTTPLoggingHelper(t *testing.T) {
	if os.Getenv("ARCHIVER_VERBOSE_TEST") != "1" {
		t.Skip("subprocess helper")
	}
	requests := 0
	server := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		requests++
		if requests == 1 {
			w.WriteHeader(nethttp.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(nethttp.StatusOK)
	}))
	defer server.Close()
	client := newClient()
	client.RetryWaitMin = time.Millisecond
	client.RetryWaitMax = time.Millisecond
	response, err := do(client, context.Background(), nethttp.MethodGet, server.URL+"/private-secret?token=query-secret", nethttp.Header{
		"Cookie": []string{"cookie-secret"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != nethttp.StatusOK || requests != 2 {
		t.Fatalf("response status = %d, requests = %d; want 200 after one retry", response.StatusCode, requests)
	}
}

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
