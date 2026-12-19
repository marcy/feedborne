package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/mmcdole/gofeed"
)

var tagRe = regexp.MustCompile(`<[^>]*>`)

func stripTags(s string) string {
	s = tagRe.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(s), " ")
}

// crawlFeeds fetches every registered feed once and stores new
// entries. Feeds are fetched in parallel, at most concurrency at a
// time (values below 1 mean 1, i.e. sequential), because the wait
// is almost all network latency. A feed that fails is logged and
// skipped; the crawl as a whole only fails when the feed list
// itself cannot be read. Cancelling ctx stops new fetches from
// starting and aborts in-flight requests.
func crawlFeeds(ctx context.Context, store *Store, client *http.Client, parser *gofeed.Parser, logger *slog.Logger, concurrency int) error {
	feeds, err := store.ListFeeds(ctx)
	if err != nil {
		return err
	}
	if concurrency < 1 {
		concurrency = 1
	}
	type result struct {
		feed Feed
		n    int
		err  error
	}
	jobs := make(chan Feed)
	results := make(chan result)
	var wg sync.WaitGroup
	for i := 0; i < concurrency && i < len(feeds); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range jobs {
				n, err := crawlFeed(ctx, client, parser, store, f)
				results <- result{feed: f, n: n, err: err}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, f := range feeds {
			select {
			case jobs <- f:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		close(results)
	}()
	totalNew := 0
	for r := range results {
		if r.err != nil {
			logger.Warn("crawl feed failed", "url", r.feed.URL, "err", r.err)
			continue
		}
		logger.Info("crawled feed", "url", r.feed.URL, "new_entries", r.n)
		totalNew += r.n
	}
	logger.Info("crawl complete", "new_entries", totalNew)
	return nil
}

func crawlFeed(ctx context.Context, client *http.Client, parser *gofeed.Parser, store *Store, f Feed) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "feedborne/0.1 (+https://github.com/marcy/feedborne)")
	if f.ETag != "" {
		req.Header.Set("If-None-Match", f.ETag)
	}
	if f.LastModified != "" {
		req.Header.Set("If-Modified-Since", f.LastModified)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return 0, nil
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("unexpected status %s", resp.Status)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err
	}
	feed, err := parser.ParseString(string(body))
	if err != nil {
		return 0, err
	}
	var entries []CrawlEntry
	// Collect oldest first so ids roughly follow publication order.
	for i := len(feed.Items) - 1; i >= 0; i-- {
		item := feed.Items[i]
		var published *time.Time
		if item.PublishedParsed != nil {
			published = item.PublishedParsed
		} else if item.UpdatedParsed != nil {
			published = item.UpdatedParsed
		}
		// Date cutoff: on a repeat crawl, skip items published
		// before the last successful fetch — that fetch already
		// covered them, even when the server ignores conditional
		// requests and returns the full item list again. Items
		// without a date are always kept; GUID dedupe prevents
		// duplicates. The first crawl (no LastFetched) imports
		// everything the feed currently carries.
		if f.LastFetched.Valid && published != nil && published.Before(f.LastFetched.Time) {
			continue
		}
		guid := item.GUID
		if guid == "" {
			guid = item.Link
		}
		desc := item.Description
		if desc == "" {
			desc = item.Content
		}
		entries = append(entries, CrawlEntry{
			GUID:        guid,
			URL:         item.Link,
			Title:       item.Title,
			Description: stripTags(desc),
			PublishedAt: published,
		})
	}
	title := feed.Title
	if title == "" {
		title = f.Title
	}
	// Entries and fetch metadata commit in one transaction; see
	// Store.SaveCrawlResult.
	return store.SaveCrawlResult(ctx, f, title, resp.Header.Get("ETag"), resp.Header.Get("Last-Modified"), entries)
}

func feedAdd(ctx context.Context, store *Store, url string) error {
	if err := store.AddFeed(ctx, url); err != nil {
		return err
	}
	fmt.Printf("added: %s\n", url)
	return nil
}

func feedRemove(ctx context.Context, store *Store, url string) error {
	removed, err := store.DeleteFeedByURL(ctx, url)
	if err != nil {
		return err
	}
	if !removed {
		return fmt.Errorf("feed not found: %s", url)
	}
	fmt.Printf("removed: %s\n", url)
	return nil
}

func feedList(ctx context.Context, store *Store) error {
	feeds, err := store.ListFeeds(ctx)
	if err != nil {
		return err
	}
	for _, f := range feeds {
		fmt.Printf("%d\t%s\t%s\n", f.ID, f.Title, f.URL)
	}
	return nil
}
