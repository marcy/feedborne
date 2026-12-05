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
	tuiModeRead
)

// bookmarkDoneMsg carries the result of saving an entry to Notion.
type bookmarkDoneMsg struct {
	id  int64
	err error
}

type tuiModel struct {
	app      *tuiApp
	msg      Messages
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

	reading    *Entry // entry open in the reader pane
	readLines  []string
	readScroll int
}

func newTuiModel(app *tuiApp) tuiModel {
	return tuiModel{app: app, msg: messages(detectLangEnv()), width: 80, height: 24}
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
		if m.mode == tuiModeRead && m.reading != nil {
			m.buildReadLines()
		}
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
		m.status = m.msg.CrawlDone
		return m, m.loadEntries()
	case addFeedDoneMsg:
		m.mode = tuiModeList
		m.input = ""
		if msg.err != nil {
			m.status = "Add feed failed: " + msg.err.Error()
			return m, nil
		}
		m.status = fmt.Sprintf(m.msg.AddedFeedFormat, msg.url)
		return m, m.loadEntries()
	case bookmarkDoneMsg:
		if msg.err != nil {
			m.status = "Bookmark failed: " + msg.err.Error()
			return m, nil
		}
		for i := range m.entries {
			if m.entries[i].ID == msg.id {
				m.entries[i].Bookmarked = true
			}
		}
		if m.reading != nil && m.reading.ID == msg.id {
			m.reading.Bookmarked = true
		}
		m.status = m.msg.Bookmarked
		return m, nil
	case tea.KeyMsg:
		switch m.mode {
		case tuiModeAdd:
			return m.handleAddKey(msg)
		case tuiModeRead:
			return m.handleReadKey(msg)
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
	case "enter":
		m.openReader()
	case "s":
		m.toggleSaved()
	case "b":
		return m, m.startBookmark()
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
			m.status = m.msg.Crawling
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

// openReader opens the focused entry in the reader pane.
func (m *tuiModel) openReader() {
	if m.cursor < 0 || m.cursor >= len(m.entries) {
		return
	}
	entry, err := m.app.store.GetEntry(context.Background(), m.entries[m.cursor].ID)
	if err != nil {
		m.status = "Load failed: " + err.Error()
		return
	}
	m.reading = &entry
	m.readScroll = 0
	m.mode = tuiModeRead
	m.buildReadLines()
}

// buildReadLines lays out the reader content for the current width:
// title, meta line, URL, then the description as plain text.
func (m *tuiModel) buildReadLines() {
	if m.reading == nil {
		return
	}
	e := m.reading
	var lines []string
	lines = append(lines, wrapText(e.Title, m.width)...)
	meta := fmt.Sprintf("%s · %s", e.FeedTitle, formatTime(e.PublishedAt))
	lines = append(lines, meta, e.URL, "")
	body := stripHTML(e.Description)
	if body != "" {
		lines = append(lines, wrapText(body, m.width)...)
	}
	m.readLines = lines
	if m.readScroll > len(lines)-1 {
		m.readScroll = len(lines) - 1
	}
	if m.readScroll < 0 {
		m.readScroll = 0
	}
}

// handleReadKey handles keys while the reader pane is open.
func (m tuiModel) handleReadKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "esc":
		m.mode = tuiModeList
		m.reading = nil
		m.readLines = nil
		m.readScroll = 0
		return m, nil
	case "ctrl+c":
		return m, tea.Quit
	case "j", "down":
		if m.readScroll < len(m.readLines)-1 {
			m.readScroll++
		}
	case "k", "up":
		if m.readScroll > 0 {
			m.readScroll--
		}
	case "g":
		m.readScroll = 0
	case "G":
		m.readScroll = len(m.readLines) - 1
		if m.readScroll < 0 {
			m.readScroll = 0
		}
	case "o":
		if m.reading != nil {
			if err := openURL(m.reading.URL); err != nil {
				m.status = "Open failed: " + err.Error()
			} else {
				m.status = "Opened: " + m.reading.URL
			}
		}
	case "b":
		return m, m.startBookmark()
	}
	return m, nil
}

// startBookmark saves the focused (or open) entry to Notion. It
// mirrors the web flow: create the Notion page first, then flag the
// entry as bookmarked.
func (m *tuiModel) startBookmark() tea.Cmd {
	if m.app.bookmarks == nil {
		m.status = m.msg.NotionNotConfigured
		return nil
	}
	var e *Entry
	if m.mode == tuiModeRead && m.reading != nil {
		e = m.reading
	} else if m.cursor >= 0 && m.cursor < len(m.entries) {
		e = &m.entries[m.cursor]
	}
	if e == nil {
		return nil
	}
	if e.Bookmarked {
		m.status = m.msg.AlreadyBookmarked
		return nil
	}
	app, entry := m.app, *e
	return func() tea.Msg {
		ctx := context.Background()
		if err := app.bookmarks.CreateBookmarkPage(ctx, entry.Title, entry.URL); err != nil {
			return bookmarkDoneMsg{id: entry.ID, err: err}
		}
		if err := app.store.SetBookmarked(ctx, entry.ID, true); err != nil {
			return bookmarkDoneMsg{id: entry.ID, err: err}
		}
		return bookmarkDoneMsg{id: entry.ID}
	}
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
	if m.mode == tuiModeRead {
		return m.readView()
	}
	var b strings.Builder

	viewLabel := m.msg.AllLabel
	if m.view == tuiViewSaved {
		viewLabel = m.msg.ReadLater
	}
	header := fmt.Sprintf("feedborne — %s · %s", viewLabel, m.msg.UnreadText(m.unread))
	b.WriteString(tuiTitleStyle.Render(header))
	b.WriteByte('\n')

	bh := m.bodyHeight()
	if m.loadErr != nil {
		b.WriteString(m.loadErr.Error())
		b.WriteByte('\n')
	} else if len(m.entries) == 0 {
		if m.view == tuiViewSaved {
			b.WriteString(m.msg.EmptySaved)
		} else {
			b.WriteString(m.msg.EmptyLead + "feedborne crawl" + m.msg.EmptyTail)
		}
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
		b.WriteString(m.msg.AddFeedPrompt + m.input + "▌")
	} else {
		b.WriteString(tuiDimStyle.Render(m.status))
	}
	b.WriteByte('\n')
	help := m.listHelp()
	if m.mode == tuiModeAdd {
		help = m.msg.AddFeedHint
	}
	b.WriteString(tuiDimStyle.Render(help))
	return b.String()
}

// listHelp builds the list-mode key help line from the message
// catalog. The b key is only shown when Notion bookmarking is
// configured.
func (m tuiModel) listHelp() string {
	msg := m.msg
	parts := []string{
		"j/k " + msg.KeyNext + "/" + msg.KeyPrev,
		"enter " + msg.KeyRead,
		"o " + msg.KeyOpenBrowser,
		"s " + msg.KeySave,
		"l " + msg.KeyView,
		"r " + msg.KeyCrawl,
		"a " + msg.AddFeed,
	}
	if m.app.bookmarks != nil {
		parts = append(parts, "b "+msg.KeyBookmark)
	}
	parts = append(parts, "q "+msg.KeyQuit)
	return strings.Join(parts, " · ")
}

// readView renders the reader pane.
func (m tuiModel) readView() string {
	var b strings.Builder
	b.WriteString(tuiTitleStyle.Render("feedborne — " + m.msg.KeyRead))
	b.WriteByte('\n')

	bh := m.bodyHeight()
	end := m.readScroll + bh
	if end > len(m.readLines) {
		end = len(m.readLines)
	}
	for i := m.readScroll; i < end; i++ {
		b.WriteString(m.readLines[i])
		b.WriteByte('\n')
	}
	for i := end - m.readScroll; i < bh; i++ {
		b.WriteByte('\n')
	}

	b.WriteString(tuiDimStyle.Render(m.status))
	b.WriteByte('\n')
	help := "j/k scroll · o " + m.msg.KeyOpenBrowser
	if m.app.bookmarks != nil {
		help += " · b " + m.msg.KeyBookmark
	}
	help += " · q " + m.msg.KeyBack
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
