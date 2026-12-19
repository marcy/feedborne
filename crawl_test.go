package main

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mmcdole/gofeed"
)

const testRSS = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
<title>Test Feed</title><link>https://example.com/</link><description>d</description>
<item><title>First</title><link>https://example.com/1</link><guid>g1</guid><pubDate>Fri, 21 Nov 2026 10:00:00 +0900</pubDate><description>hello &lt;b&gt;world&lt;/b&gt;</description></item>
<item><title>Second</title><link>https://example.com/2</link><guid>g2</guid><pubDate>Fri, 21 Nov 2026 11:00:00 +0900</pubDate><description>two</description></item>
</channel></rss>`

func TestStripTags(t *testing.T) {
	if got := stripTags("hello <b>world</b>\n  again"); got != "hello world again" {
		t.Errorf("stripTags: got %q", got)
	}
	if got := stripTags("plain"); got != "plain" {
		t.Errorf("stripTags plain: got %q", got)
	}
}

func TestCrawlFeed(t *testing.T) {
	store := testStore(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(testRSS))
	}))
	defer srv.Close()

	if err := store.AddFeed(context.Background(), srv.URL); err != nil {
		t.Fatalf("addFeed: %v", err)
	}
	feeds, err := store.ListFeeds(context.Background())
	if err != nil || len(feeds) != 1 {
		t.Fatalf("listFeeds: %v (%d feeds)", err, len(feeds))
	}

	n, err := crawlFeed(context.Background(), srv.Client(), gofeed.NewParser(), store, feeds[0])
	if err != nil {
		t.Fatalf("crawlFeed: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 new entries, got %d", n)
	}

	entries, err := store.LatestEntries(context.Background(), 10, 0)
	if err != nil {
		t.Fatalf("latestEntries: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 stored entries, got %d", len(entries))
	}
	if entries[0].Title != "Second" {
		t.Errorf("expected newest entry first, got %q", entries[0].Title)
	}
	var first *Entry
	for i := range entries {
		if entries[i].GUID == "g1" {
			first = &entries[i]
		}
	}
	if first == nil || first.Description != "hello world" {
		t.Errorf("expected stripped description %q, got %+v", "hello world", first)
	}

	// Feed metadata (title, ETag) was stored.
	feeds, err = store.ListFeeds(context.Background())
	if err != nil {
		t.Fatalf("listFeeds after crawl: %v", err)
	}
	if feeds[0].Title != "Test Feed" {
		t.Errorf("expected feed title stored, got %q", feeds[0].Title)
	}
	if feeds[0].ETag != `"v1"` {
		t.Errorf("expected etag stored, got %q", feeds[0].ETag)
	}

	// Second crawl hits the 304 path and adds nothing.
	n, err = crawlFeed(context.Background(), srv.Client(), gofeed.NewParser(), store, feeds[0])
	if err != nil {
		t.Fatalf("crawlFeed second: %v", err)
	}
	if n != 0 {
		t.Fatalf("expected 0 new entries on 304, got %d", n)
	}
	if !strings.Contains(testRSS, "Test Feed") {
		t.Fatal("fixture sanity")
	}
}

// TestCrawlFeedDateCutoff: on a repeat crawl (LastFetched set),
// items published before the last fetch are skipped even when the
// server returns the full list again; newer items and items
// without a date are still imported.
func TestCrawlFeedDateCutoff(t *testing.T) {
	rss := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
<title>Cutoff Feed</title><link>https://example.com</link><description>d</description>
<item><title>Old</title><link>https://example.com/old</link><guid>old</guid><pubDate>Wed, 06 May 2026 10:00:00 GMT</pubDate></item>
<item><title>New</title><link>https://example.com/new</link><guid>new</guid><pubDate>Wed, 08 Jul 2026 10:00:00 GMT</pubDate></item>
<item><title>NoDate</title><link>https://example.com/nodate</link><guid>nodate</guid></item>
</channel></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(rss))
	}))
	defer srv.Close()

	store := testStore(t)
	ctx := context.Background()
	if err := store.AddFeed(ctx, srv.URL); err != nil {
		t.Fatalf("addFeed: %v", err)
	}
	feeds, err := store.ListFeeds(ctx)
	if err != nil || len(feeds) != 1 {
		t.Fatalf("listFeeds: %v (%d feeds)", err, len(feeds))
	}

	// Simulate a feed whose last successful fetch was 2026-06-01.
	f := feeds[0]
	f.LastFetched = sql.NullTime{Time: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Valid: true}
	n, err := crawlFeed(ctx, srv.Client(), gofeed.NewParser(), store, f)
	if err != nil {
		t.Fatalf("crawlFeed: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 new entries (New + NoDate), got %d", n)
	}
	entries, err := store.LatestEntries(ctx, 10, 0)
	if err != nil {
		t.Fatalf("latestEntries: %v", err)
	}
	for _, e := range entries {
		if e.GUID == "old" {
			t.Error("entry published before the cutoff should have been skipped")
		}
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 stored entries, got %d", len(entries))
	}
}

// TestCrawlFeedsLogs runs the whole crawl through an injected logger
// writing to a buffer: the per-feed result and the summary must show
// up as structured records, and a failing feed must be logged and
// skipped instead of failing the crawl.
func TestCrawlFeedsLogs(t *testing.T) {
	store := testStore(t)

	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(testRSS))
	}))
	defer good.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bad.Close()

	if err := store.AddFeed(context.Background(), good.URL); err != nil {
		t.Fatalf("AddFeed good: %v", err)
	}
	if err := store.AddFeed(context.Background(), bad.URL); err != nil {
		t.Fatalf("AddFeed bad: %v", err)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	if err := crawlFeeds(context.Background(), store, good.Client(), gofeed.NewParser(), logger, 2); err != nil {
		t.Fatalf("crawlFeeds: %v", err)
	}

	out := buf.String()
	for _, want := range []string{
		`msg="crawled feed"`,
		"url=" + good.URL,
		"new_entries=2",
		`level=WARN msg="crawl feed failed"`,
		"url=" + bad.URL,
		`msg="crawl complete"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("crawl log should contain %q, got:\n%s", want, out)
		}
	}
}

// TestCrawlFeedContextCancel checks that the caller's context reaches
// the HTTP request: a crawl started with an already-cancelled context
// fails instead of fetching the feed.
func TestCrawlFeedContextCancel(t *testing.T) {
	store := testStore(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(testRSS))
	}))
	defer srv.Close()

	if err := store.AddFeed(context.Background(), srv.URL); err != nil {
		t.Fatalf("AddFeed: %v", err)
	}
	feeds, err := store.ListFeeds(context.Background())
	if err != nil {
		t.Fatalf("ListFeeds: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := crawlFeed(ctx, srv.Client(), gofeed.NewParser(), store, feeds[0]); err == nil {
		t.Fatal("crawlFeed with cancelled context should fail")
	}
}
