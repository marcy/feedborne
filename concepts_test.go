package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmcdole/gofeed"
)

// --- 4. Config: flag > env > default ---

func TestConfigPrecedence(t *testing.T) {
	env := map[string]string{
		"FEEDBORNE_DB":                "env.db",
		"FEEDBORNE_ADDR":              "0.0.0.0:9000",
		"FEEDBORNE_CRAWL_CONCURRENCY": "7",
	}
	getenv := func(k string) string { return env[k] }

	cfg := configFromEnv(getenv)
	if cfg.DBPath != "env.db" || cfg.Addr != "0.0.0.0:9000" || cfg.CrawlConcurrency != 7 {
		t.Fatalf("env should override defaults: %+v", cfg)
	}

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	cfg.bindFlags(fs, true, true)
	if err := fs.Parse([]string{"-db", "flag.db", "-concurrency", "2"}); err != nil {
		t.Fatal(err)
	}
	if cfg.DBPath != "flag.db" || cfg.CrawlConcurrency != 2 {
		t.Errorf("flags should override env: %+v", cfg)
	}
	if cfg.Addr != "0.0.0.0:9000" {
		t.Errorf("omitted flag should keep env value: %+v", cfg)
	}

	def := configFromEnv(func(string) string { return "" })
	if def.DBPath != defaultDBPath || def.Addr != defaultAddr || def.CrawlConcurrency != defaultCrawlConcurrency {
		t.Errorf("defaults: %+v", def)
	}
	bad := configFromEnv(func(k string) string {
		if k == "FEEDBORNE_CRAWL_CONCURRENCY" {
			return "many"
		}
		return ""
	})
	if bad.CrawlConcurrency != defaultCrawlConcurrency {
		t.Errorf("invalid env concurrency should fall back: %+v", bad)
	}
}

// --- 3. Middleware: access log + panic recovery ---

func TestMiddlewareLogAndRecover(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) { panic("kaboom") })
	h := chain(mux, recoverPanics(log), logRequests(log))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/ok", nil))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("status: %d", rec.Code)
	}
	if !strings.Contains(buf.String(), "path=/ok") || !strings.Contains(buf.String(), "status=418") {
		t.Errorf("access log missing: %s", buf.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/boom", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic should become 500, got %d", rec.Code)
	}
	if !strings.Contains(buf.String(), "handler panic") || !strings.Contains(buf.String(), "kaboom") {
		t.Errorf("panic log missing: %s", buf.String())
	}
}

// --- 1. Graceful shutdown: in-flight request completes ---

func TestGracefulShutdown(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		fmt.Fprint(w, "done")
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() { serveErr <- serve(ctx, srv, ln, slog.New(slog.DiscardHandler)) }()

	respCh := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/")
		if err != nil {
			respCh <- "err: " + err.Error()
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		respCh <- string(body)
	}()

	<-started
	cancel() // shutdown begins while the request is in flight
	select {
	case err := <-serveErr:
		t.Fatalf("serve returned before in-flight request finished: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if body := <-respCh; body != "done" {
		t.Fatalf("in-flight response: %q", body)
	}
	if err := <-serveErr; err != nil {
		t.Fatalf("clean shutdown should not error: %v", err)
	}
}

// --- 2. Parallel crawl: concurrency cap + failure isolation ---

func TestCrawlFeedsParallel(t *testing.T) {
	store := testStore(t)
	var inFlight, maxInFlight atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/bad") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		n := inFlight.Add(1)
		for {
			m := maxInFlight.Load()
			if n <= m || maxInFlight.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		inFlight.Add(-1)
		w.Header().Set("Content-Type", "application/rss+xml")
		fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>F%s</title><link>https://example.com</link><description>d</description><item><title>I%s</title><link>https://example.com%s</link><guid>g%s</guid></item></channel></rss>`,
			r.URL.Path, r.URL.Path, r.URL.Path, r.URL.Path)
	}))
	defer srv.Close()

	ctx := context.Background()
	for i := 0; i < 6; i++ {
		if err := store.AddFeed(ctx, fmt.Sprintf("%s/f%d", srv.URL, i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.AddFeed(ctx, srv.URL+"/bad"); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	if err := crawlFeeds(ctx, store, srv.Client(), gofeed.NewParser(), logger, 2); err != nil {
		t.Fatalf("one failing feed must not fail the crawl: %v", err)
	}
	if got := maxInFlight.Load(); got > 2 {
		t.Errorf("concurrency cap violated: %d in flight", got)
	} else if got < 2 {
		t.Errorf("expected parallel fetches, max in flight %d", got)
	}
	entries, err := store.LatestEntries(ctx, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 6 {
		t.Errorf("expected 6 entries from the good feeds, got %d", len(entries))
	}
	if !strings.Contains(buf.String(), "crawl feed failed") || !strings.Contains(buf.String(), "new_entries=6") {
		t.Errorf("crawl log: %s", buf.String())
	}
}
