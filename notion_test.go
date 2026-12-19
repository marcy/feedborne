package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestNotionFromEnv(t *testing.T) {
	t.Setenv("FEEDBORNE_NOTION_TOKEN", "")
	t.Setenv("FEEDBORNE_NOTION_DATA_SOURCE_ID", "")
	t.Setenv("FEEDBORNE_NOTION_API_BASE", "")

	if _, ok := notionFromEnv(os.Getenv); ok {
		t.Error("should not be configured without token and data source id")
	}

	// Both values are required.
	t.Setenv("FEEDBORNE_NOTION_TOKEN", "tok")
	if _, ok := notionFromEnv(os.Getenv); ok {
		t.Error("should not be configured with only a token")
	}

	t.Setenv("FEEDBORNE_NOTION_DATA_SOURCE_ID", "ds-1")
	cfg, ok := notionFromEnv(os.Getenv)
	if !ok {
		t.Fatal("should be configured with token and data source id")
	}
	if cfg.token != "tok" || cfg.dataSourceID != "ds-1" {
		t.Errorf("unexpected config: %+v", cfg)
	}
	if cfg.apiBase != "https://api.notion.com" {
		t.Errorf("default api base: %q", cfg.apiBase)
	}

	t.Setenv("FEEDBORNE_NOTION_API_BASE", "http://localhost:9999")
	cfg, ok = notionFromEnv(os.Getenv)
	if !ok || cfg.apiBase != "http://localhost:9999" {
		t.Errorf("api base override: %+v", cfg)
	}
}

// roundTripFunc adapts a function to http.RoundTripper so tests can
// answer Notion API requests without a network or a stub server.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func stubClient(status int, respBody string, capture func(*http.Request, []byte)) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		if capture != nil {
			capture(r, body)
		}
		return &http.Response{
			StatusCode: status,
			Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(respBody)),
		}, nil
	})}
}

func TestCreateBookmarkPage(t *testing.T) {
	var gotReq *http.Request
	var gotBody string
	cfg := notionConfig{
		token:        "test-token",
		dataSourceID: "ds-123",
		apiBase:      "https://notion.example",
		client: stubClient(http.StatusOK, `{"object":"page","id":"abc"}`, func(r *http.Request, body []byte) {
			gotReq = r
			gotBody = string(body)
		}),
	}
	if err := cfg.CreateBookmarkPage(context.Background(), "Hello Entry", "https://example.com/1"); err != nil {
		t.Fatalf("CreateBookmarkPage: %v", err)
	}
	if gotReq.Method != http.MethodPost {
		t.Errorf("method: %s", gotReq.Method)
	}
	if got := gotReq.URL.String(); got != "https://notion.example/v1/pages" {
		t.Errorf("url: %s", got)
	}
	if got := gotReq.Header.Get("Authorization"); got != "Bearer test-token" {
		t.Errorf("authorization header: %q", got)
	}
	if got := gotReq.Header.Get("Notion-Version"); got != "2025-09-03" {
		t.Errorf("notion version header: %q", got)
	}
	for _, want := range []string{`"data_source_id":"ds-123"`, "Hello Entry", "https://example.com/1", "userDefined:URL"} {
		if !strings.Contains(gotBody, want) {
			t.Errorf("payload should contain %q, got %s", want, gotBody)
		}
	}
}

func TestCreateBookmarkPageErrorStatus(t *testing.T) {
	cfg := notionConfig{
		token:        "bad-token",
		dataSourceID: "ds-123",
		apiBase:      "https://notion.example",
		client:       stubClient(http.StatusUnauthorized, `{"message":"unauthorized"}`, nil),
	}
	err := cfg.CreateBookmarkPage(context.Background(), "Hello Entry", "https://example.com/1")
	if err == nil {
		t.Fatal("expected an error for a 401 response")
	}
	if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "unauthorized") {
		t.Errorf("error should carry the status and response body, got %v", err)
	}
}

func TestCreateBookmarkPageTransportError(t *testing.T) {
	cfg := notionConfig{
		token:        "test-token",
		dataSourceID: "ds-123",
		apiBase:      "https://notion.example",
		client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused")
		})},
	}
	err := cfg.CreateBookmarkPage(context.Background(), "Hello Entry", "https://example.com/1")
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("expected the transport error to surface, got %v", err)
	}
}
