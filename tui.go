package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
	"runtime"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mmcdole/gofeed"
	"go.uber.org/dig"
)

// tuiDeps is the dig parameter struct for newTUIApp. Bookmarks is
// optional: the container only provides it when the Notion feature is
// configured through environment variables.
type tuiDeps struct {
	dig.In

	Store     *Store
	Client    *http.Client
	Parser    *gofeed.Parser
	Log       *slog.Logger
	Bookmarks Bookmarker `optional:"true"`
}

// tuiApp holds the terminal UI's dependencies. bookmarks is nil when
// the Notion bookmark feature is not configured; the b key is hidden
// and does nothing in that case.
type tuiApp struct {
	store     *Store
	client    *http.Client
	parser    *gofeed.Parser
	log       *slog.Logger
	bookmarks Bookmarker
}

func newTUIApp(deps tuiDeps) *tuiApp {
	log := deps.Log
	if log == nil {
		// Direct construction (tests) gets a quiet logger; the
		// container always provides the real one.
		log = slog.New(slog.DiscardHandler)
	}
	return &tuiApp{
		store:     deps.Store,
		client:    deps.Client,
		parser:    deps.Parser,
		log:       log,
		bookmarks: deps.Bookmarks,
	}
}

// run starts the terminal UI and blocks until the user quits.
func (a *tuiApp) run(ctx context.Context) error {
	p := tea.NewProgram(newTuiModel(a), tea.WithAltScreen(), tea.WithContext(ctx))
	_, err := p.Run()
	return err
}

// tuiPageSize is how many entries the TUI loads at once. Unlike the
// web UI there is no "load more" yet; 200 covers typical use.
const tuiPageSize = 200

type tuiViewMode int

const (
	tuiViewAll tuiViewMode = iota
	tuiViewSaved
)

// entriesLoadedMsg carries the result of an entry list reload.
type entriesLoadedMsg struct {
	entries []Entry
	unread  int
	err     error
}

// crawlDoneMsg carries the result of a background crawl started
// with the r key.
type crawlDoneMsg struct {
	err error
}

// addFeedDoneMsg carries the result of registering a feed from the
// add-feed prompt (registration plus one crawl).
type addFeedDoneMsg struct {
	url string
	err error
}

type tuiMode int

const (
	tuiModeList tuiMode = iota
	tuiModeAdd
)

type tuiModel struct {
	app      *tuiApp
	entries  []Entry
	cursor   int
	top      int // index of the first visible row
	width    int
	height   int
	view     tuiViewMode
	mode     tuiMode
	unread   int
	status   string
	loadErr  error
	crawling bool
	input    string // add-feed URL being typed
}

func newTuiModel(app *tuiApp) tuiModel {
	return tuiModel{app: app, width: 80, height: 24}
}

func (m tuiModel) Init() tea.Cmd {
	return m.loadEntries()
}

// loadEntries reloads the entry list for the current view.
func (m tuiModel) loadEntries() tea.Cmd {
	app, view := m.app, m.view
	return func() tea.Msg {
		ctx := context.Background()
		var (
			entries []Entry
			err     error
		)
		if view == tuiViewSaved {
			entries, err = app.store.SavedEntries(ctx, tuiPageSize, 0)
		} else {
			entries, err = app.store.LatestEntries(ctx, tuiPageSize, 0)
		}
		if err != nil {
			return entriesLoadedMsg{err: err}
		}
		unread, err := app.store.UnreadCount(ctx)
		if err != nil {
			return entriesLoadedMsg{err: err}
		}
		return entriesLoadedMsg{entries: entries, unread: unread}
	}
}

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clampScroll()
		return m, nil
	case entriesLoadedMsg:
		if msg.err != nil {
			m.loadErr = msg.err
			m.status = msg.err.Error()
			return m, nil
		}
		m.loadErr = nil
		m.entries = msg.entries
		m.unread = msg.unread
		m.cursor, m.top = 0, 0
		m.markFocusedRead()
		return m, nil
	case crawlDoneMsg:
		m.crawling = false
		if msg.err != nil {
			m.status = "Crawl failed: " + msg.err.Error()
			return m, nil
		}
		m.status = "Crawl complete"
		return m, m.loadEntries()
	case addFeedDoneMsg:
		m.mode = tuiModeList
		m.input = ""
		if msg.err != nil {
			m.status = "Add feed failed: " + msg.err.Error()
			return m, nil
		}
		m.status = "Added feed: " + msg.url
		return m, m.loadEntries()
	case tea.KeyMsg:
		if m.mode == tuiModeAdd {
			return m.handleAddKey(msg)
		}
		return m.handleKey(msg)
	}
	return m, nil
}

func (m tuiModel) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "j", "down":
		m.move(1)
	case "k", "up":
		m.move(-1)
	case "g":
		m.cursor = 0
		m.afterMove()
	case "G":
		m.cursor = len(m.entries) - 1
		if m.cursor < 0 {
			m.cursor = 0
		}
		m.afterMove()
	case "s":
		m.toggleSaved()
	case "l":
		if m.view == tuiViewAll {
			m.view = tuiViewSaved
		} else {
			m.view = tuiViewAll
		}
		m.status = ""
		return m, m.loadEntries()
	case "o":
		m.openFocused()
	case "r":
		if !m.crawling {
			m.crawling = true
			m.status = "Crawling…"
			return m, m.startCrawl()
		}
	case "a":
		m.mode = tuiModeAdd
		m.input = ""
		m.status = ""
	}
	return m, nil
}

// handleAddKey handles keys while the add-feed URL prompt is open.
func (m tuiModel) handleAddKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc, tea.KeyCtrlC:
		m.mode = tuiModeList
		m.input = ""
		m.status = ""
		return m, nil
	case tea.KeyEnter:
		url := strings.TrimSpace(m.input)
		if url == "" {
			m.mode = tuiModeList
			return m, nil
		}
		m.status = "Adding feed…"
		return m, m.startAddFeed(url)
	case tea.KeyBackspace, tea.KeyDelete:
		r := []rune(m.input)
		if len(r) > 0 {
			m.input = string(r[:len(r)-1])
		}
		return m, nil
	case tea.KeyRunes, tea.KeySpace:
		m.input += msg.String()
		return m, nil
	}
	return m, nil
}

// startCrawl runs one full crawl in the background.
func (m tuiModel) startCrawl() tea.Cmd {
	app := m.app
	return func() tea.Msg {
		err := crawlFeeds(context.Background(), app.store, app.client, app.parser, app.log)
		return crawlDoneMsg{err: err}
	}
}

// startAddFeed registers a feed and crawls once so its entries show
// up right away.
func (m tuiModel) startAddFeed(url string) tea.Cmd {
	app := m.app
	return func() tea.Msg {
		ctx := context.Background()
		if err := app.store.AddFeed(ctx, url); err != nil {
			return addFeedDoneMsg{url: url, err: err}
		}
		if err := crawlFeeds(ctx, app.store, app.client, app.parser, app.log); err != nil {
			return addFeedDoneMsg{url: url, err: err}
		}
		return addFeedDoneMsg{url: url}
	}
}

// toggleSaved flips the focused entry's read-later flag.
func (m *tuiModel) toggleSaved() {
	if m.cursor < 0 || m.cursor >= len(m.entries) {
		return
	}
	e := &m.entries[m.cursor]
	next := !e.Saved
	if err := m.app.store.SetSaved(context.Background(), e.ID, next); err != nil {
		m.status = "Save failed: " + err.Error()
		return
	}
	e.Saved = next
	if m.view == tuiViewSaved && !next {
		// The entry leaves the saved view immediately.
		m.entries = append(m.entries[:m.cursor], m.entries[m.cursor+1:]...)
		if m.cursor >= len(m.entries) && m.cursor > 0 {
			m.cursor--
		}
		m.clampScroll()
		m.markFocusedRead()
	}
}

// openURL opens a URL in the system browser. It is a variable so
// tests can stub it.
var openURL = func(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

// openFocused opens the focused entry in the system browser.
func (m *tuiModel) openFocused() {
	if m.cursor < 0 || m.cursor >= len(m.entries) {
		return
	}
	url := m.entries[m.cursor].URL
	if err := openURL(url); err != nil {
		m.status = "Open failed: " + err.Error()
		return
	}
	m.status = "Opened: " + url
}

// move shifts the cursor by delta, clamped to the entry list.
func (m *tuiModel) move(delta int) {
	if len(m.entries) == 0 {
		return
	}
	m.cursor += delta
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor >= len(m.entries) {
		m.cursor = len(m.entries) - 1
	}
	m.afterMove()
}

func (m *tuiModel) afterMove() {
	m.clampScroll()
	m.markFocusedRead()
}

// markFocusedRead marks the focused entry as read, mirroring the web
// UI's focus-marks-read behavior.
func (m *tuiModel) markFocusedRead() {
	if m.cursor < 0 || m.cursor >= len(m.entries) {
		return
	}
	e := &m.entries[m.cursor]
	if e.Read {
		return
	}
	if err := m.app.store.MarkRead(context.Background(), e.ID); err != nil {
		m.app.log.Warn("tui: mark read failed", "entry_id", e.ID, "err", err)
		return
	}
	e.Read = true
	if m.unread > 0 {
		m.unread--
	}
}

// bodyHeight is the number of rows available for the entry list:
// total height minus header, status and help lines.
func (m tuiModel) bodyHeight() int {
	h := m.height - 3
	if h < 1 {
		return 1
	}
	return h
}

func (m *tuiModel) clampScroll() {
	bh := m.bodyHeight()
	if m.cursor < m.top {
		m.top = m.cursor
	}
	if m.cursor >= m.top+bh {
		m.top = m.cursor - bh + 1
	}
	if m.top < 0 {
		m.top = 0
	}
}

var (
	tuiTitleStyle  = lipgloss.NewStyle().Bold(true)
	tuiUnreadStyle = lipgloss.NewStyle().Bold(true)
	tuiDimStyle    = lipgloss.NewStyle().Faint(true)
	tuiCursorStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("2"))
)

func (m tuiModel) View() string {
	var b strings.Builder

	viewLabel := "All entries"
	if m.view == tuiViewSaved {
		viewLabel = "Read later"
	}
	header := fmt.Sprintf("feedborne — %s · %d unread", viewLabel, m.unread)
	b.WriteString(tuiTitleStyle.Render(header))
	b.WriteByte('\n')

	bh := m.bodyHeight()
	if m.loadErr != nil {
		b.WriteString(m.loadErr.Error())
		b.WriteByte('\n')
	} else if len(m.entries) == 0 {
		b.WriteString("No entries yet.")
		b.WriteByte('\n')
	} else {
		end := m.top + bh
		if end > len(m.entries) {
			end = len(m.entries)
		}
		for i := m.top; i < end; i++ {
			b.WriteString(m.renderRow(i))
			b.WriteByte('\n')
		}
		for i := end - m.top; i < bh; i++ {
			b.WriteByte('\n')
		}
	}

	if m.mode == tuiModeAdd {
		b.WriteString("Add feed URL: " + m.input + "▌")
	} else {
		b.WriteString(tuiDimStyle.Render(m.status))
	}
	b.WriteByte('\n')
	help := "j/k move · o open · s read later · l view · r crawl · a add feed · q quit"
	if m.mode == tuiModeAdd {
		help = "enter add · esc cancel"
	}
	b.WriteString(tuiDimStyle.Render(help))
	return b.String()
}

// renderRow renders one entry line for the list view.
func (m tuiModel) renderRow(i int) string {
	e := m.entries[i]
	cursor := "  "
	if i == m.cursor {
		cursor = tuiCursorStyle.Render("❯ ")
	}
	saved := "  "
	if e.Saved {
		saved = "★ "
	}
	meta := fmt.Sprintf("%s · %s", e.FeedTitle, formatTime(e.PublishedAt))
	// Budget: cursor(2) + saved(2) + title + two spaces + meta.
	titleWidth := m.width - 4 - len([]rune(meta)) - 2
	if titleWidth < 10 {
		titleWidth = 10
	}
	title := shortText(e.Title, titleWidth)
	line := fmt.Sprintf("%s%s%s  %s", cursor, saved, title, tuiDimStyle.Render(meta))
	if !e.Read {
		line = fmt.Sprintf("%s%s%s  %s", cursor, saved, tuiUnreadStyle.Render(title), tuiDimStyle.Render(meta))
	}
	return line
}
