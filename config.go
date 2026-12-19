package main

import (
	"flag"
	"os"
	"strconv"
)

// Config is the application's configuration, resolved in one place
// instead of being read ad hoc by each command. Precedence, highest
// first: command-line flag, environment variable, built-in default.
//
//	FEEDBORNE_DB                 SQLite database path   (flag: -db)
//	FEEDBORNE_ADDR               listen address         (flag: -addr, serve only)
//	FEEDBORNE_CRAWL_CONCURRENCY  parallel feed fetches  (flag: -concurrency, crawl only)
//	FEEDBORNE_NOTION_*           see notion.go
type Config struct {
	DBPath           string
	Addr             string
	CrawlConcurrency int
	Notion           notionConfig
	NotionEnabled    bool
}

const (
	defaultDBPath           = "feedborne.db"
	defaultAddr             = "127.0.0.1:8080"
	defaultCrawlConcurrency = 4
)

// configFromEnv builds the base configuration from environment
// variables, falling back to the built-in defaults. getenv is a
// parameter so tests can supply a fake environment.
func configFromEnv(getenv func(string) string) Config {
	cfg := Config{
		DBPath:           defaultDBPath,
		Addr:             defaultAddr,
		CrawlConcurrency: defaultCrawlConcurrency,
	}
	if v := getenv("FEEDBORNE_DB"); v != "" {
		cfg.DBPath = v
	}
	if v := getenv("FEEDBORNE_ADDR"); v != "" {
		cfg.Addr = v
	}
	if v := getenv("FEEDBORNE_CRAWL_CONCURRENCY"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.CrawlConcurrency = n
		}
	}
	cfg.Notion, cfg.NotionEnabled = notionFromEnv(getenv)
	return cfg
}

// loadConfig is configFromEnv against the real environment.
func loadConfig() Config {
	return configFromEnv(os.Getenv)
}

// bindFlags registers the command's flags on fs, using the current
// (environment-derived) values as defaults. Parsing the flags then
// applies the flag-over-environment precedence for free: a flag the
// user passes replaces the environment value, an omitted flag keeps
// it.
func (c *Config) bindFlags(fs *flag.FlagSet, withAddr, withConcurrency bool) {
	fs.StringVar(&c.DBPath, "db", c.DBPath, "SQLite database path")
	if withAddr {
		fs.StringVar(&c.Addr, "addr", c.Addr, "listen address")
	}
	if withConcurrency {
		fs.IntVar(&c.CrawlConcurrency, "concurrency", c.CrawlConcurrency, "maximum feeds fetched in parallel")
	}
}

// normalize clamps values that flags could have set to nonsense.
func (c *Config) normalize() {
	if c.CrawlConcurrency < 1 {
		c.CrawlConcurrency = 1
	}
}
