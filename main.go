package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/mmcdole/gofeed"
	"go.uber.org/dig"
)

// newContainer builds the dig container that wires the application's
// dependencies for one command invocation. The database handle is
// created by the container on first use and shared by every component
// that needs it; the invoking function receives it too and closes it
// when the command finishes.
func newContainer(dbPath string, logger *slog.Logger) (*dig.Container, error) {
	c := dig.New()
	providers := []any{
		func() (*sql.DB, error) { return openDB(dbPath) },
		func() *slog.Logger { return logger },
		NewStore,
		func() *http.Client { return &http.Client{Timeout: 30 * time.Second} },
		gofeed.NewParser,
		newServer,
		newTUIApp,
	}
	for _, p := range providers {
		if err := c.Provide(p); err != nil {
			return nil, err
		}
	}
	// The Notion Bookmarker is provided only when the feature is
	// configured; the server's dependency on it is optional and stays
	// nil otherwise, which hides the bookmark button.
	if cfg, ok := notionFromEnv(); ok {
		if err := c.Provide(func() Bookmarker { return cfg }); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func main() {
	logger := newLogger()
	fatal := func(err error) {
		logger.Error("command failed", "err", err)
		os.Exit(1)
	}
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	// SIGINT/SIGTERM cancel the command context: serve shuts down
	// gracefully, crawl stops starting new fetches.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch os.Args[1] {
	case "crawl":
		fs := flag.NewFlagSet("crawl", flag.ExitOnError)
		dbPath := fs.String("db", "feedborne.db", "SQLite database path")
		concurrency := fs.Int("concurrency", defaultCrawlConcurrency, "maximum feeds fetched in parallel")
		fs.Parse(os.Args[2:])
		c, err := newContainer(*dbPath, logger)
		if err != nil {
			fatal(err)
		}
		err = c.Invoke(func(db *sql.DB, store *Store, client *http.Client, parser *gofeed.Parser, logger *slog.Logger) error {
			defer db.Close()
			return crawlFeeds(ctx, store, client, parser, logger, *concurrency)
		})
		if err != nil {
			fatal(err)
		}
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		dbPath := fs.String("db", "feedborne.db", "SQLite database path")
		addr := fs.String("addr", "127.0.0.1:8080", "listen address")
		fs.Parse(os.Args[2:])
		c, err := newContainer(*dbPath, logger)
		if err != nil {
			fatal(err)
		}
		err = c.Invoke(func(db *sql.DB, s *server) error {
			defer db.Close()
			return runServe(ctx, s, *addr)
		})
		if err != nil {
			fatal(err)
		}
	case "tui":
		fs := flag.NewFlagSet("tui", flag.ExitOnError)
		dbPath := fs.String("db", "feedborne.db", "SQLite database path")
		concurrency := fs.Int("concurrency", defaultCrawlConcurrency, "maximum feeds fetched in parallel")
		fs.Parse(os.Args[2:])
		// The TUI owns the terminal: crawl logs written to stdout would
		// corrupt the display, so the in-TUI crawl runs with a discard
		// logger. Command failures are still reported via fatal after
		// the program exits.
		c, err := newContainer(*dbPath, slog.New(slog.DiscardHandler))
		if err != nil {
			fatal(err)
		}
		err = c.Invoke(func(db *sql.DB, app *tuiApp) error {
			defer db.Close()
			app.concurrency = *concurrency
			return app.run(context.Background())
		})
		if err != nil {
			fatal(err)
		}
	case "feed":
		if len(os.Args) < 3 {
			usage()
			os.Exit(2)
		}
		fs := flag.NewFlagSet("feed", flag.ExitOnError)
		dbPath := fs.String("db", "feedborne.db", "SQLite database path")
		switch os.Args[2] {
		case "add":
			fs.Parse(os.Args[3:])
			if fs.NArg() != 1 {
				fmt.Fprintln(os.Stderr, "usage: feedborne feed add [-db path] <feed-url>")
				os.Exit(1)
			}
			c, err := newContainer(*dbPath, logger)
			if err != nil {
				fatal(err)
			}
			err = c.Invoke(func(db *sql.DB, store *Store) error {
				defer db.Close()
				return feedAdd(context.Background(), store, fs.Arg(0))
			})
			if err != nil {
				fatal(err)
			}
		case "remove":
			fs.Parse(os.Args[3:])
			if fs.NArg() != 1 {
				fmt.Fprintln(os.Stderr, "usage: feedborne feed remove [-db path] <feed-url>")
				os.Exit(1)
			}
			c, err := newContainer(*dbPath, logger)
			if err != nil {
				fatal(err)
			}
			err = c.Invoke(func(db *sql.DB, store *Store) error {
				defer db.Close()
				return feedRemove(context.Background(), store, fs.Arg(0))
			})
			if err != nil {
				fatal(err)
			}
		case "list":
			fs.Parse(os.Args[3:])
			c, err := newContainer(*dbPath, logger)
			if err != nil {
				fatal(err)
			}
			err = c.Invoke(func(db *sql.DB, store *Store) error {
				defer db.Close()
				return feedList(context.Background(), store)
			})
			if err != nil {
				fatal(err)
			}
		default:
			usage()
			os.Exit(2)
		}
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `feedborne - a small RSS reader

usage:
  feedborne crawl [-db feedborne.db] [-concurrency 4]
                                              fetch all feeds into SQLite
  feedborne serve [-db feedborne.db] [-addr 127.0.0.1:8080]
  feedborne tui [-db feedborne.db] [-concurrency 4]
                                              read in the terminal
  feedborne feed add [-db feedborne.db] <url> register a feed
  feedborne feed list [-db feedborne.db]      list registered feeds
  feedborne feed remove [-db feedborne.db] <url> remove a feed and its entries

web ui keys: j/k move selection, o open in new tab, s read later, l switch view, b bookmark to Notion
tui keys: same as web, plus enter read in place, r crawl, a add feed, tab switch pane (wide terminals), ? help, q quit

optional: set FEEDBORNE_NOTION_TOKEN and FEEDBORNE_NOTION_DATA_SOURCE_ID
to enable the "bookmark to Notion" button (b key)`)
}
