package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := openDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func testStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(testDB(t))
}

func TestFeedAndEntryFlow(t *testing.T) {
	store := testStore(t)

	if err := store.AddFeed(context.Background(), "https://example.com/feed.rss"); err != nil {
		t.Fatalf("addFeed: %v", err)
	}
	// Duplicate registration is ignored.
	if err := store.AddFeed(context.Background(), "https://example.com/feed.rss"); err != nil {
		t.Fatalf("addFeed duplicate: %v", err)
	}
	feeds, err := store.ListFeeds(context.Background())
	if err != nil {
		t.Fatalf("listFeeds: %v", err)
	}
	if len(feeds) != 1 {
		t.Fatalf("expected 1 feed, got %d", len(feeds))
	}
	feedID := feeds[0].ID

	pub := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	inserted, err := store.InsertEntry(context.Background(), feedID, "g1", "https://example.com/1", "First", "body", &pub)
	if err != nil {
		t.Fatalf("insertEntry: %v", err)
	}
	if !inserted {
		t.Fatal("first insert should report inserted=true")
	}
	inserted, err = store.InsertEntry(context.Background(), feedID, "g1", "https://example.com/1", "First", "body", &pub)
	if err != nil {
		t.Fatalf("insertEntry duplicate: %v", err)
	}
	if inserted {
		t.Fatal("duplicate guid insert should report inserted=false")
	}
	earlier := pub.Add(-time.Hour)
	if _, err := store.InsertEntry(context.Background(), feedID, "g2", "https://example.com/2", "Second", "", &earlier); err != nil {
		t.Fatalf("insertEntry g2: %v", err)
	}

	entries, err := store.LatestEntries(context.Background(), 10, 0)
	if err != nil {
		t.Fatalf("latestEntries: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	// Entries sort newest first by published time.
	if entries[0].GUID != "g1" {
		t.Errorf("expected newest entry g1 first, got %q", entries[0].GUID)
	}
	if entries[0].FeedTitle != "" && entries[0].FeedTitle != feeds[0].Title {
		t.Errorf("unexpected feed title %q", entries[0].FeedTitle)
	}

	page, err := store.LatestEntries(context.Background(), 1, 1)
	if err != nil {
		t.Fatalf("latestEntries page: %v", err)
	}
	if len(page) != 1 || page[0].GUID != "g2" {
		t.Errorf("expected second page to be g2, got %+v", page)
	}

	unread, err := store.UnreadCount(context.Background())
	if err != nil {
		t.Fatalf("unreadCount: %v", err)
	}
	if unread != 2 {
		t.Fatalf("expected 2 unread, got %d", unread)
	}
	if err := store.MarkRead(context.Background(), entries[0].ID); err != nil {
		t.Fatalf("markRead: %v", err)
	}
	unread, err = store.UnreadCount(context.Background())
	if err != nil {
		t.Fatalf("unreadCount after read: %v", err)
	}
	if unread != 1 {
		t.Fatalf("expected 1 unread after markRead, got %d", unread)
	}
	entries, err = store.LatestEntries(context.Background(), 10, 0)
	if err != nil {
		t.Fatalf("latestEntries after read: %v", err)
	}
	if !entries[0].Read {
		t.Error("entry should be marked read")
	}
}

func TestSaveAndBookmarkFlags(t *testing.T) {
	store := testStore(t)
	if err := store.AddFeed(context.Background(), "https://example.com/feed.rss"); err != nil {
		t.Fatalf("addFeed: %v", err)
	}
	feeds, _ := store.ListFeeds(context.Background())
	if _, err := store.InsertEntry(context.Background(), feeds[0].ID, "g1", "https://example.com/1", "First", "", nil); err != nil {
		t.Fatalf("insertEntry: %v", err)
	}
	if _, err := store.InsertEntry(context.Background(), feeds[0].ID, "g2", "https://example.com/2", "Second", "", nil); err != nil {
		t.Fatalf("insertEntry: %v", err)
	}
	entries, _ := store.LatestEntries(context.Background(), 10, 0)
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	id := entries[0].ID

	if n, err := store.SavedCount(context.Background()); err != nil || n != 0 {
		t.Fatalf("savedCount before: n=%d err=%v", n, err)
	}
	if err := store.SetSaved(context.Background(), id, true); err != nil {
		t.Fatalf("setSaved: %v", err)
	}
	if err := store.SetBookmarked(context.Background(), id, true); err != nil {
		t.Fatalf("setBookmarked: %v", err)
	}
	got, err := store.GetEntry(context.Background(), id)
	if err != nil {
		t.Fatalf("getEntry: %v", err)
	}
	if !got.Saved || !got.Bookmarked {
		t.Errorf("expected saved+bookmarked, got %+v", got)
	}
	saved, err := store.SavedEntries(context.Background(), 10, 0)
	if err != nil || len(saved) != 1 || saved[0].ID != id {
		t.Errorf("savedEntries: %v %+v", err, saved)
	}
	if n, _ := store.SavedCount(context.Background()); n != 1 {
		t.Errorf("savedCount after: %d", n)
	}
	if err := store.SetSaved(context.Background(), id, false); err != nil {
		t.Fatalf("setSaved off: %v", err)
	}
	if saved, _ := store.SavedEntries(context.Background(), 10, 0); len(saved) != 0 {
		t.Errorf("savedEntries after unsave: %d", len(saved))
	}
}

// TestMigrateOldDatabase opens a database created with the original
// schema (no bookmarked/saved columns) and expects openDB to add them.
func TestMigrateOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	oldSchema := `
CREATE TABLE feeds (id INTEGER PRIMARY KEY, url TEXT NOT NULL UNIQUE, title TEXT NOT NULL DEFAULT '', etag TEXT NOT NULL DEFAULT '', last_modified TEXT NOT NULL DEFAULT '', last_fetched_at TIMESTAMP);
CREATE TABLE entries (id INTEGER PRIMARY KEY, feed_id INTEGER NOT NULL REFERENCES feeds(id), guid TEXT NOT NULL, url TEXT NOT NULL, title TEXT NOT NULL, description TEXT NOT NULL DEFAULT '', published_at TIMESTAMP, fetched_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP, read INTEGER NOT NULL DEFAULT 0, UNIQUE(feed_id, guid));`
	if _, err := raw.Exec(oldSchema); err != nil {
		t.Fatalf("create old schema: %v", err)
	}
	raw.Close()

	db, err := openDB(path)
	if err != nil {
		t.Fatalf("openDB on old database: %v", err)
	}
	defer db.Close()
	store := NewStore(db)
	if err := store.AddFeed(context.Background(), "https://example.com/feed.rss"); err != nil {
		t.Fatalf("addFeed: %v", err)
	}
	feeds, _ := store.ListFeeds(context.Background())
	if _, err := store.InsertEntry(context.Background(), feeds[0].ID, "g1", "https://example.com/1", "First", "", nil); err != nil {
		t.Fatalf("insertEntry: %v", err)
	}
	entries, err := store.LatestEntries(context.Background(), 10, 0)
	if err != nil || len(entries) != 1 {
		t.Fatalf("latestEntries on migrated db: %v (%d entries)", err, len(entries))
	}
	if err := store.SetSaved(context.Background(), entries[0].ID, true); err != nil {
		t.Fatalf("setSaved on migrated db: %v", err)
	}
}

func TestShortTextAndFormatTime(t *testing.T) {
	if got := shortText("あいうえお", 3); got != "あいう…" {
		t.Errorf("shortText multibyte: got %q", got)
	}
	if got := shortText("abc", 5); got != "abc" {
		t.Errorf("shortText short input: got %q", got)
	}
	if got := formatTime(sql.NullTime{}); got != "" {
		t.Errorf("formatTime invalid: got %q", got)
	}
}

func TestDeleteFeedRemovesEntries(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if err := store.AddFeed(ctx, "https://example.com/a.rss"); err != nil {
		t.Fatal(err)
	}
	if err := store.AddFeed(ctx, "https://example.com/b.rss"); err != nil {
		t.Fatal(err)
	}
	feeds, err := store.ListFeeds(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range feeds {
		if _, err := store.InsertEntry(ctx, f.ID, "g1", "https://example.com/1", "T", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := store.DeleteFeedByURL(ctx, "https://example.com/a.rss")
	if err != nil || !removed {
		t.Fatalf("DeleteFeedByURL = %v, %v", removed, err)
	}
	feeds, _ = store.ListFeeds(ctx)
	if len(feeds) != 1 || feeds[0].URL != "https://example.com/b.rss" {
		t.Fatalf("feeds after delete: %+v", feeds)
	}
	entries, _ := store.LatestEntries(ctx, 10, 0)
	if len(entries) != 1 {
		t.Fatalf("expected only the other feed's entry, got %d", len(entries))
	}
	removed, err = store.DeleteFeedByURL(ctx, "https://example.com/missing.rss")
	if err != nil || removed {
		t.Fatalf("missing feed: %v, %v", removed, err)
	}
}
