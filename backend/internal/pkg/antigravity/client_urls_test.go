//go:build unit

package antigravity

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

type modelURLsTransport func(*http.Request) (*http.Response, error)

func (f modelURLsTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestFetchAvailableModelsWithURLs_EndpointContract(t *testing.T) {
	for _, tc := range []struct {
		name            string
		urls, wantCalls []string
	}{
		{"single", []string{"https://daily.test"}, []string{"daily.test"}},
		{"fallback", []string{"https://daily.test", "https://prod.test"}, []string{"daily.test", "prod.test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			client := &Client{httpClient: &http.Client{Timeout: 2 * time.Second, Transport: modelURLsTransport(func(req *http.Request) (*http.Response, error) {
				calls = append(calls, req.URL.Host)
				if req.URL.Path != "/v1internal:fetchAvailableModels" || req.Method != http.MethodPost || req.Header.Get("Authorization") != "Bearer synthetic-token" {
					t.Errorf("unexpected request contract: %s %s", req.Method, req.URL)
				}
				var body FetchAvailableModelsRequest
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Project != "synthetic-project" {
					t.Errorf("request body: %+v %v", body, err)
				}
				status := http.StatusOK
				if req.URL.Host == "daily.test" {
					status = http.StatusTooManyRequests
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"models":{"gemini-test":{"displayName":"synthetic"}}}`)), Request: req}, nil
			})}}
			resp, raw, err := client.FetchAvailableModelsWithURLs(context.Background(), "synthetic-token", "synthetic-project", tc.urls)
			if !reflect.DeepEqual(tc.wantCalls, calls) {
				t.Fatalf("calls: got %v want %v", calls, tc.wantCalls)
			}
			if len(tc.urls) == 1 {
				if err == nil {
					t.Fatal("single endpoint 429 must be returned without default fallback")
				}
			} else if err != nil || resp.Models["gemini-test"].DisplayName != "synthetic" || raw["models"] == nil {
				t.Fatalf("fallback response: %+v %v", resp, err)
			}
		})
	}
}

type modelURLsTrackedBody struct {
	io.Reader
	closed bool
}

func (b *modelURLsTrackedBody) Close() error { b.closed = true; return nil }

func TestFetchAvailableModelsWithURLs_ResponseLimit(t *testing.T) {
	body := &modelURLsTrackedBody{Reader: strings.NewReader(strings.Repeat("x", int((8<<20))+2))}
	client := &Client{httpClient: &http.Client{Transport: modelURLsTransport(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: body, Request: req}, nil
	})}}
	_, _, err := client.FetchAvailableModelsWithURLs(context.Background(), "synthetic", "project", []string{"https://daily.test"})
	if err == nil || !strings.Contains(err.Error(), "8388608") || !body.closed {
		t.Fatalf("limit/close not preserved: err=%v closed=%v", err, body.closed)
	}
}

func TestFetchAvailableModelsWithURLs_RedirectRestrictions(t *testing.T) {
	calls := 0
	client := &Client{httpClient: &http.Client{Timeout: 3 * time.Second, Transport: modelURLsTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": []string{BaseURLs[0] + "/v1internal:fetchAvailableModels"}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	})}}
	_, _, err := client.FetchAvailableModelsWithURLs(context.Background(), "synthetic", "project", []string{"https://daily.test"})
	if err == nil || calls != 1 {
		t.Fatalf("cross-endpoint redirect: calls=%d err=%v", calls, err)
	}
	if client.httpClient.CheckRedirect != nil || client.httpClient.Timeout != 3*time.Second {
		t.Fatal("shared HTTP client was mutated")
	}
	req := &http.Request{URL: &url.URL{Scheme: "https", Host: "daily.test"}}
	if err := checkFetchAvailableModelsRedirectWithURLs(req, make([]*http.Request, 10), []string{"https://daily.test"}); err == nil {
		t.Fatal("redirect count limit was lost")
	}
	if err := checkFetchAvailableModelsRedirectWithURLs(req, nil, []string{"https://daily.test"}); err != nil {
		t.Fatal(err)
	}
}

func TestFetchAvailableModelsWithURLs_EmptyConfiguration(t *testing.T) {
	client := &Client{httpClient: &http.Client{Transport: modelURLsTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("empty URL list must not issue a request")
		return nil, nil
	})}}
	if _, _, err := client.FetchAvailableModelsWithURLs(context.Background(), "synthetic", "project", nil); err == nil {
		t.Fatal("empty URL list must return an error")
	}
	var missing *Client
	if _, _, err := missing.FetchAvailableModelsWithURLs(context.Background(), "synthetic", "project", []string{"https://daily.test"}); err == nil {
		t.Fatal("nil client must return an error")
	}
}
