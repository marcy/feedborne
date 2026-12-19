package main

import (
	"context"
	"database/sql"
	_ "embed"
	"time"

	"feedborne/internal/db"

	_ "modernc.org/sqlite"
)

//go:embed db/schema.sql
var schemaSQL string

type Feed struct {
	ID           int64
	URL          string
	Title        string
	ETag         string
	LastModified string
	LastFetched  sql.NullTime
}

type Entry struct {
	ID          int64
	FeedID      int64
	FeedTitle   string
	GUID        string
	URL         string
	Title       string
	Description string
	PublishedAt sql.NullTime
	Read        bool
	Bookmarked  bool
	Saved       bool
}

func openDB(path string) (*sql.DB, error) {
	database, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	// One connection serializes writers. The crawler fetches feeds in
	// parallel, but SQLite allows a single writer at a time anyway;
	// queueing in database/sql is cheaper than busy-timeout retries.
	database.SetMaxOpenConns(1)
	if _, err := database.Exec(schemaSQL); err != nil {
		return nil, err
	}
	if err := migrate(database); err != nil {
		return nil, err
	}
	return database, nil
}

// migrate adds columns introduced after the first release. CREATE TABLE
// IF NOT EXISTS in the schema does not alter tables that already exist,
// so databases created by older builds are upgraded here.
func migrate(database *sql.DB) error {
	rows, err := database.Query("PRAGMA table_info(entries)")
	if err != nil {
		return err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		cols[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, col := range []string{"bookmarked", "saved"} {
		if !cols[col] {
			if _, err := database.Exec("ALTER TABLE entries ADD COLUMN " + col + " INTEGER NOT NULL DEFAULT 0"); err != nil {
				return err
			}
		}
	}
	return nil
}

// Store is the application's data layer: a thin wrapper over the sqlc
// queries that converts between the generated row types and the Feed
// and Entry types used by the rest of the program. It is constructed
// once with NewStore and shared by the crawler and the web server.
// Every method takes a context from its caller — the HTTP request
// context in the web server, the command context in the CLI — so a
// cancelled request or command stops the underlying query too.
type Store struct {
	db *sql.DB
	q  *db.Queries
}

func NewStore(database *sql.DB) *Store {
	return &Store{db: database, q: db.New(database)}
}

// withTx runs fn inside a single transaction: every write fn makes
// through the Store it receives commits together, or rolls back
// together when fn returns an error. This is the transaction
// boundary for multi-statement operations — callers decide what
// belongs together, the Store guarantees it is atomic.
func (s *Store) withTx(ctx context.Context, fn func(tx *Store) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(&Store{db: s.db, q: s.q.WithTx(tx)}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListFeeds(ctx context.Context) ([]Feed, error) {
	rows, err := s.q.ListFeeds(ctx)
	if err != nil {
		return nil, err
	}
	feeds := make([]Feed, 0, len(rows))
	for _, r := range rows {
		feeds = append(feeds, Feed{
			ID:           r.ID,
			URL:          r.Url,
			Title:        r.Title,
			ETag:         r.Etag,
			LastModified: r.LastModified,
			LastFetched:  r.LastFetchedAt,
		})
	}
	return feeds, nil
}

func (s *Store) AddFeed(ctx context.Context, url string) error {
	return s.q.InsertFeed(ctx, url)
}

// DeleteFeed removes a feed and all of its entries, atomically: a
// failure halfway must not leave a feed without entries (or entries
// without a feed) behind.
func (s *Store) DeleteFeed(ctx context.Context, id int64) (bool, error) {
	removed := false
	err := s.withTx(ctx, func(tx *Store) error {
		if err := tx.q.DeleteEntriesByFeed(ctx, id); err != nil {
			return err
		}
		n, err := tx.q.DeleteFeed(ctx, id)
		if err != nil {
			return err
		}
		removed = n > 0
		return nil
	})
	return removed, err
}

// DeleteFeedByURL removes the feed with the given URL and its entries.
func (s *Store) DeleteFeedByURL(ctx context.Context, url string) (bool, error) {
	feeds, err := s.ListFeeds(ctx)
	if err != nil {
		return false, err
	}
	for _, f := range feeds {
		if f.URL == url {
			return s.DeleteFeed(ctx, f.ID)
		}
	}
	return false, nil
}

func (s *Store) InsertEntry(ctx context.Context, feedID int64, guid, url, title, desc string, published *time.Time) (bool, error) {
	var pub sql.NullTime
	if published != nil {
		pub = sql.NullTime{Time: *published, Valid: true}
	}
	n, err := s.q.InsertEntry(ctx, db.InsertEntryParams{
		FeedID:      feedID,
		Guid:        guid,
		Url:         url,
		Title:       title,
		Description: desc,
		PublishedAt: pub,
	})
	return n > 0, err
}

func (s *Store) UpdateFeedAfterFetch(ctx context.Context, f Feed, title, etag, lastMod string) error {
	return s.q.UpdateFeedAfterFetch(ctx, db.UpdateFeedAfterFetchParams{
		Title:        title,
		Etag:         etag,
		LastModified: lastMod,
		ID:           f.ID,
	})
}

// CrawlEntry is one entry parsed from a fetched feed, ready to store.
type CrawlEntry struct {
	GUID        string
	URL         string
	Title       string
	Description string
	PublishedAt *time.Time
}

// SaveCrawlResult stores one feed's crawl outcome atomically: the new
// entries and the feed's fetch metadata (title, ETag, Last-Modified,
// last-fetched time) commit together. Without the transaction, a
// failure between the two would either re-import the same entries on
// the next crawl or, worse, advance the date cutoff past entries
// that were never stored. Returns how many entries were new.
func (s *Store) SaveCrawlResult(ctx context.Context, f Feed, title, etag, lastMod string, entries []CrawlEntry) (int, error) {
	newCount := 0
	err := s.withTx(ctx, func(tx *Store) error {
		for _, e := range entries {
			inserted, err := tx.InsertEntry(ctx, f.ID, e.GUID, e.URL, e.Title, e.Description, e.PublishedAt)
			if err != nil {
				return err
			}
			if inserted {
				newCount++
			}
		}
		return tx.UpdateFeedAfterFetch(ctx, f, title, etag, lastMod)
	})
	if err != nil {
		return 0, err
	}
	return newCount, nil
}

func rowToEntry(r db.LatestEntriesRow) Entry {
	return Entry{
		ID:          r.ID,
		FeedID:      r.FeedID,
		FeedTitle:   r.FeedTitle,
		GUID:        r.Guid,
		URL:         r.Url,
		Title:       r.Title,
		Description: r.Description,
		PublishedAt: r.PublishedAt,
		Read:        r.Read != 0,
		Bookmarked:  r.Bookmarked != 0,
		Saved:       r.Saved != 0,
	}
}

func (s *Store) LatestEntries(ctx context.Context, limit, offset int) ([]Entry, error) {
	rows, err := s.q.LatestEntries(ctx, db.LatestEntriesParams{
		Limit:  int64(limit),
		Offset: int64(offset),
	})
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(rows))
	for _, r := range rows {
		entries = append(entries, rowToEntry(r))
	}
	return entries, nil
}

func (s *Store) SavedEntries(ctx context.Context, limit, offset int) ([]Entry, error) {
	rows, err := s.q.SavedEntries(ctx, db.SavedEntriesParams{
		Limit:  int64(limit),
		Offset: int64(offset),
	})
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(rows))
	for _, r := range rows {
		// SavedEntriesRow and LatestEntriesRow have identical fields.
		entries = append(entries, rowToEntry(db.LatestEntriesRow(r)))
	}
	return entries, nil
}

// LatestEntriesByFeed is LatestEntries restricted to one feed.
func (s *Store) LatestEntriesByFeed(ctx context.Context, feedID int64, limit, offset int) ([]Entry, error) {
	rows, err := s.q.LatestEntriesByFeed(ctx, db.LatestEntriesByFeedParams{
		FeedID: feedID,
		Limit:  int64(limit),
		Offset: int64(offset),
	})
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(rows))
	for _, r := range rows {
		// LatestEntriesByFeedRow and LatestEntriesRow have identical fields.
		entries = append(entries, rowToEntry(db.LatestEntriesRow(r)))
	}
	return entries, nil
}

// SavedEntriesByFeed is SavedEntries restricted to one feed.
func (s *Store) SavedEntriesByFeed(ctx context.Context, feedID int64, limit, offset int) ([]Entry, error) {
	rows, err := s.q.SavedEntriesByFeed(ctx, db.SavedEntriesByFeedParams{
		FeedID: feedID,
		Limit:  int64(limit),
		Offset: int64(offset),
	})
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(rows))
	for _, r := range rows {
		// SavedEntriesByFeedRow and LatestEntriesRow have identical fields.
		entries = append(entries, rowToEntry(db.LatestEntriesRow(r)))
	}
	return entries, nil
}

func (s *Store) GetEntry(ctx context.Context, id int64) (Entry, error) {
	r, err := s.q.EntryByID(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	return Entry{
		ID:          r.ID,
		FeedID:      r.FeedID,
		FeedTitle:   r.FeedTitle,
		GUID:        r.Guid,
		URL:         r.Url,
		Title:       r.Title,
		Description: r.Description,
		PublishedAt: r.PublishedAt,
		Read:        r.Read != 0,
		Bookmarked:  r.Bookmarked != 0,
		Saved:       r.Saved != 0,
	}, nil
}

func (s *Store) MarkRead(ctx context.Context, id int64) error {
	return s.q.MarkRead(ctx, id)
}

func (s *Store) SetBookmarked(ctx context.Context, id int64, on bool) error {
	v := int64(0)
	if on {
		v = 1
	}
	return s.q.SetBookmarked(ctx, db.SetBookmarkedParams{
		Bookmarked: v,
		ID:         id,
	})
}

func (s *Store) SetSaved(ctx context.Context, id int64, on bool) error {
	v := int64(0)
	if on {
		v = 1
	}
	return s.q.SetSaved(ctx, db.SetSavedParams{
		Saved: v,
		ID:    id,
	})
}

func (s *Store) UnreadCount(ctx context.Context) (int, error) {
	n, err := s.q.UnreadCount(ctx)
	return int(n), err
}

func (s *Store) SavedCount(ctx context.Context) (int, error) {
	n, err := s.q.SavedCount(ctx)
	return int(n), err
}
