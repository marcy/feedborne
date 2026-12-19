# feedborne

[![CI](https://github.com/marcy/feedborne/actions/workflows/ci.yml/badge.svg)](https://github.com/marcy/feedborne/actions/workflows/ci.yml)

A small RSS reader written in Go.

- Single binary with subcommands: `crawl` fetches feeds, `serve` runs the web UI
- Storage: SQLite (pure-Go driver, no cgo)
- Frontend: server-rendered HTML with templ (type-safe, compiled to Go) + htmx (vendored, no CDN) for partial updates and a pinch of vanilla JS for the keyboard UI.
- Keyboard-driven reading: `j` / `k` move the selection, `o` opens the entry in a new tab, `s` saves it for later, `l` switches between all entries and the read-later view, `b` bookmarks it to Notion (when configured). An entry is marked read as soon as it receives the selection

## Development

All the toolchains are pinned with [mise](https://mise.jdx.dev) in `mise.toml` (Go, sqlc, templ and Task):

```sh
mise install   # install every pinned tool
task build     # generate + build with the mise-managed tools
```

## Usage

Common workflows are in the Taskfile:

```sh
task build   # sqlc + templ generate, then go build
task test    # run the tests
task crawl   # fetch all registered feeds
task serve   # run the web UI (http://127.0.0.1:8080)
task dev     # crawl, then serve
```

Or drive the binary directly:

```sh
go build -o feedborne .

# register a feed (nothing is registered by default)
./feedborne feed add https://example.com/feed.rss
./feedborne feed list
./feedborne feed remove https://example.com/feed.rss

# fetch all registered feeds
./feedborne crawl

# read
./feedborne serve -addr 127.0.0.1:8080
# or read in the terminal
./feedborne tui
```

Configuration is resolved in one place (`config.go`) with the
precedence flag > environment variable > default:

| Setting | Flag | Environment | Default |
| --- | --- | --- | --- |
| Database path | `-db` | `FEEDBORNE_DB` | `feedborne.db` |
| Listen address (`serve`) | `-addr` | `FEEDBORNE_ADDR` | `127.0.0.1:8080` |
| Parallel feed fetches (`crawl`, `tui`) | `-concurrency` | `FEEDBORNE_CRAWL_CONCURRENCY` | `4` |

`serve` shuts down gracefully on SIGINT/SIGTERM: in-flight requests
are given up to 10 seconds to finish.

## Terminal UI

`feedborne tui` reads the same database in the terminal, with the
same keys as the web UI plus a few of its own:

| Key | Action |
| --- | --- |
| `j` / `k` | move selection (focusing an entry marks it read) |
| `Enter` | read the entry in place (description as plain text) |
| `o` | open in the system browser |
| `s` | toggle read later (★) |
| `l` | switch between all entries and read later |
| `b` | bookmark to Notion (only when configured, like the web UI) |
| `r` | crawl all feeds now (a spinner runs in the status line) |
| `a` | add a feed by URL (followed by one crawl) |
| `Tab` | switch focus between the feed pane and the entry pane |
| `?` | show the help overlay listing all keys |
| `q` | quit (in the reader: back to the list) |

Each entry takes two lines: the title, then the feed name, date and
a one-line snippet of the description. On terminals at least 100
columns wide the list splits into two panes — feeds on the left,
entries on the right — and selecting a feed filters the entries
(the read-later view keeps the filter). Narrower terminals fall
back to the single entry list. Press `?` at any time for the full
key list.

The UI language follows the locale environment (`LANG` / `LC_ALL`),
English or Japanese.

## Docker

Run feedborne in a container, without installing the Go toolchain:

```sh
docker compose up -d --build   # build the image and start the web UI
```

Then open http://localhost:32615. The SQLite database is stored in the
`feedborne-data` named volume, so your feeds and entries survive image
rebuilds and container recreation.

The other subcommands run as one-off containers against the same
volume (the `-db` path is the database inside the container):

```sh
docker compose run --rm feedborne feed add -db /data/feedborne.db https://example.com/feed.rss
docker compose run --rm feedborne crawl -db /data/feedborne.db
docker compose logs -f         # follow the web UI logs
docker compose down            # stop (the data volume is kept)
```

To enable the Notion bookmark button, set `FEEDBORNE_NOTION_TOKEN` and
`FEEDBORNE_NOTION_DATA_SOURCE_ID` in the shell or in a `.env` file
before `docker compose up`; compose passes them through.

### Updating a local Docker deployment

When the repository on origin has new commits, update the running
container with:

```sh
git pull
docker compose up -d --build
```

`git pull` updates the source, and `--build` rebuilds the image;
compose then recreates the container only because the image changed.
The named volume is not touched, so no data migration is needed. If
the pull changed nothing, the command is a no-op.

## Dependency updates

Renovate checks the Go modules, the GitHub Actions and the Docker
base images every Monday morning (see `renovate.json`). Minor and
patch updates are grouped and merged automatically once the CI build
passes; major updates are left for a manual review and merge.

## Read later & Notion bookmarks

Press `s` (or the ★ button) to save an entry for later. Saved entries are
collected under "Read later" in the sidebar; press `l` to switch between
all entries and the read-later view.

Entries can also be bookmarked straight into a Notion database (a "My
Links" style database with a `Name` title property and a `userDefined:URL`
url property). To enable the Notion button (`b` key):

1. Create an internal integration at https://www.notion.so/my-integrations
   and share the target database with it.
2. Start `serve` with both environment variables set:

```sh
FEEDBORNE_NOTION_TOKEN=ntn_... \
FEEDBORNE_NOTION_DATA_SOURCE_ID=<data source id> \
./feedborne serve
```

Without the variables the button is hidden and the feature is off. The
token is only read from the environment; it is never stored.

## Layout

- `main.go` — subcommand dispatch
- `config.go` — configuration (flag > env > default), resolved once
- `middleware.go` — HTTP middleware (access log, panic recovery)
- `crawl.go` — fetching (ETag / Last-Modified aware) and parsing via gofeed
- `store.go` — thin wrapper over the sqlc-generated queries
- `server.go` — HTTP handlers (full page, htmx fragments, static files)
- `tui.go` — the terminal UI (Bubble Tea), same Store and keys as the web UI
- `notion.go` — optional Notion bookmark client (env-configured)
- `views.templ` — templ components (page, entry, sidebar, load-more); `views_templ.go` is generated
- `static/` — htmx 2.x (vendored), stylesheet and the keyboard script, embedded in the binary
- `db/schema.sql`, `db/queries.sql` — SQL sources for sqlc
- `internal/db/` — code generated by sqlc (do not edit by hand)
- `*_test.go` — tests for the store, the crawler and the HTTP handlers

## Regenerating code

```sh
task generate   # sqlc (internal/db/) + templ (views_templ.go)
```
