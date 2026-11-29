package main

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/mmcdole/gofeed"
)

var tagRe = regexp.MustCompile(`<[^>]*>`)

func stripTags(s string) string {
	s = tagRe.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(s), " ")
}

// crawlFeeds fetches every registered feed once and stores new
// entries. A feed that fails is logged and skipped; the crawl as a
// whole only fails when the feed list itself cannot be read.
func crawlFeeds(store *Store, client *http.Client, parser *gofeed.Parser, logger *slog.Logger) error {
	feeds, err := store.ListFeeds()
	if err != nil {
		return err
	}
	totalNew := 0
	for _, f := range feeds {
		n, err := crawlFeed(client, parser, store, f)
		if err != nil {
			logger.Warn("crawl feed failed", "url", f.URL, "err", err)
			continue
		}
		logger.Info("crawled feed", "url", f.URL, "new_entries", n)
		totalNew += n
	}
	logger.Info("crawl complete", "new_entries", totalNew)
	return nil
}

func crawlFeed(client *http.Client, parser *gofeed.Parser, store *Store, f Feed) (int, error) {
	req, err := http.NewRequest(http.MethodGet, f.URL, nil)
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
	newCount := 0
	// Insert oldest first so ids roughly follow publication order.
	for i := len(feed.Items) - 1; i >= 0; i-- {
		item := feed.Items[i]
		guid := item.GUID
		if guid == "" {
			guid = item.Link
		}
		var published *time.Time
		if item.PublishedParsed != nil {
			published = item.PublishedParsed
		} else if item.UpdatedParsed != nil {
			published = item.UpdatedParsed
		}
		desc := item.Description
		if desc == "" {
			desc = item.Content
		}
		inserted, err := store.InsertEntry(f.ID, guid, item.Link, item.Title, stripTags(desc), published)
		if err != nil {
			return newCount, err
		}
		if inserted {
			newCount++
		}
	}
	title := feed.Title
	if title == "" {
		title = f.Title
	}
	if err := store.UpdateFeedAfterFetch(f, title, resp.Header.Get("ETag"), resp.Header.Get("Last-Modified")); err != nil {
		return newCount, err
	}
	return newCount, nil
}

func feedAdd(store *Store, url string) error {
	if err := store.AddFeed(url); err != nil {
		return err
	}
	fmt.Printf("added: %s\n", url)
	return nil
}

func feedList(store *Store) error {
	feeds, err := store.ListFeeds()
	if err != nil {
		return err
	}
	for _, f := range feeds {
		fmt.Printf("%d\t%s\t%s\n", f.ID, f.Title, f.URL)
	}
	return nil
}
