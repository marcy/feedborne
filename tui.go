package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"time"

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
	Config    Config     `optional:"true"`
	Bookmarks Bookmarker `optional:"true"`
}

// tuiApp holds the terminal UI's dependencies. bookmarks is nil when
// the Notion bookmark feature is not configured; the b key is hidden
// and does nothing in that case.
type tuiApp struct {
	store       *Store
	client      *http.Client
	parser      *gofeed.Parser
	log         *slog.Logger
	bookmarks   Bookmarker
	concurrency int
}

func newTUIApp(deps tuiDeps) *tuiApp {
	log := deps.Log
	if log == nil {
		// Direct construction (tests) gets a quiet logger; the
		// container always provides the real one.
		log = slog.New(slog.DiscardHandler)
	}
	concurrency := deps.Config.CrawlConcurrency
	if concurrency < 1 {
		concurrency = defaultCrawlConcurrency
	}
	return &tuiApp{
		store:       deps.Store,
		client:      deps.Client,
		parser:      deps.Parser,
		log:         log,
		bookmarks:   deps.Bookmarks,
		concurrency: concurrency,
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

// tuiTwoPaneMinWidth is the terminal width at which the list view
// splits into a feed pane and an entry pane. Below it the layout
// falls back to the single entry list.
const tuiTwoPaneMinWidth = 100

// tuiFeedPaneWidth is the width of the feed pane in two-pane mode,
// not counting the one-column separator.
const tuiFeedPaneWidth = 28

type tuiViewMode int

const (
	tuiViewAll tuiViewMode = iota
	tuiViewSaved
)

// entriesLoadedMsg carries the result of an entry list reload,
// including the feed list the feed pane is rendered from.
type entriesLoadedMsg struct {
	entries []Entry
	feeds   []Feed
	unread  int
	err     error
}

// spinTickMsg advances the crawl spinner animation.
type spinTickMsg struct{}

// spinTick schedules the next spinner frame.
func spinTick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return spinTickMsg{} })
}

// tuiSpinFrames are the spinner animation frames shown in the
// status line while a crawl is running.
var tuiSpinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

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
	feeds    []Feed
	cursor   int
	top      int // index of the first visible entry
	width    int
	height   int
	view     tuiViewMode
	mode     tuiMode
	unread   int
	status   string
	loadErr  error
	crawling bool
	input    string // add-feed URL being typed

	// Feed pane state (two-pane layout). feedCursor is the selected
	// row in the feed pane: 0 means "all feeds", n selects feeds[n-1].
	feedCursor int
	feedTop    int // index of the first visible feed pane row
	focusFeed  bool
	showHelp   bool
	spinFrame  int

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

// feedID returns the ID of the feed selected in the feed pane, or
// 0 when "all feeds" is selected (or the selection is stale).
func (m tuiModel) feedID() int64 {
	if m.feedCursor <= 0 || m.feedCursor-1 >= len(m.feeds) {
		return 0
	}
	return m.feeds[m.feedCursor-1].ID
}

// feedLabel is the display name of a feed: its title once a crawl
// has filled it in, the URL before that.
func feedLabel(f Feed) string {
	if f.Title != "" {
		return f.Title
	}
	return f.URL
}

// loadEntries reloads the entry list for the current view and feed
// filter, together with the feed list itself.
func (m tuiModel) loadEntries() tea.Cmd {
	app, view, feedID := m.app, m.view, m.feedID()
	return func() tea.Msg {
		ctx := context.Background()
		feeds, err := app.store.ListFeeds(ctx)
		if err != nil {
			return entriesLoadedMsg{err: err}
		}
		var entries []Entry
		switch {
		case view == tuiViewSaved && feedID > 0:
			entries, err = app.store.SavedEntriesByFeed(ctx, feedID, tuiPageSize, 0)
		case view == tuiViewSaved:
			entries, err = app.store.SavedEntries(ctx, tuiPageSize, 0)
		case feedID > 0:
			entries, err = app.store.LatestEntriesByFeed(ctx, feedID, tuiPageSize, 0)
		default:
			entries, err = app.store.LatestEntries(ctx, tuiPageSize, 0)
		}
		if err != nil {
			return entriesLoadedMsg{err: err}
		}
		unread, err := app.store.UnreadCount(ctx)
		if err != nil {
			return entriesLoadedMsg{err: err}
		}
		return entriesLoadedMsg{entries: entries, feeds: feeds, unread: unread}
	}
}

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clampScroll()
		m.clampFeedScroll()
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
		m.feeds = msg.feeds
		m.unread = msg.unread
		if m.feedCursor > len(m.feeds) {
			m.feedCursor = len(m.feeds)
		}
		m.clampFeedScroll()
		m.cursor, m.top = 0, 0
		m.markFocusedRead()
		return m, nil
	case spinTickMsg:
		if !m.crawling {
			// The crawl finished; let the animation stop.
			return m, nil
		}
		m.spinFrame++
		return m, spinTick()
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
	if m.showHelp {
		// In the help overlay only the closing keys act; q closes
		// the overlay instead of quitting.
		switch msg.String() {
		case "?", "esc", "q":
			m.showHelp = false
		}
		return m, nil
	}
	// feedFocused reports whether j/k and friends drive the feed
	// pane. Below the two-pane threshold there is no feed pane, so
	// focus always stays with the entries.
	feedFocused := m.twoPane() && m.focusFeed
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "?":
		m.showHelp = true
	case "tab":
		if m.twoPane() {
			m.focusFeed = !m.focusFeed
		}
	case "left":
		if m.twoPane() {
			m.focusFeed = true
		}
	case "right":
		if m.twoPane() {
			m.focusFeed = false
		}
	case "j", "down":
		if feedFocused {
			return m, m.moveFeed(1)
		}
		m.move(1)
	case "k", "up":
		if feedFocused {
			return m, m.moveFeed(-1)
		}
		m.move(-1)
	case "g":
		if feedFocused {
			return m, m.jumpFeed(false)
		}
		m.cursor = 0
		m.afterMove()
	case "G":
		if feedFocused {
			return m, m.jumpFeed(true)
		}
		m.cursor = len(m.entries) - 1
		if m.cursor < 0 {
			m.cursor = 0
		}
		m.afterMove()
	case "enter":
		if feedFocused {
			// Enter on a feed moves focus to its entries.
			m.focusFeed = false
		} else {
			m.openReader()
		}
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
			m.spinFrame = 0
			m.status = m.msg.Crawling
			return m, tea.Batch(m.startCrawl(), spinTick())
		}
	case "a":
		m.mode = tuiModeAdd
		m.input = ""
		m.status = ""
	}
	return m, nil
}

// moveFeed moves the feed pane selection by delta and reloads the
// entries for the newly selected feed. It returns nil when the
// selection did not change.
func (m *tuiModel) moveFeed(delta int) tea.Cmd {
	next := m.feedCursor + delta
	if next < 0 {
		next = 0
	}
	if next > len(m.feeds) {
		next = len(m.feeds)
	}
	if next == m.feedCursor {
		return nil
	}
	m.feedCursor = next
	m.clampFeedScroll()
	return m.loadEntries()
}

// jumpFeed moves the feed pane selection to the first (last=false)
// or last feed row and reloads the entries.
func (m *tuiModel) jumpFeed(last bool) tea.Cmd {
	next := 0
	if last {
		next = len(m.feeds)
	}
	if next == m.feedCursor {
		return nil
	}
	m.feedCursor = next
	m.clampFeedScroll()
	return m.loadEntries()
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
		err := crawlFeeds(context.Background(), app.store, app.client, app.parser, app.log, app.concurrency)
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
		if err := crawlFeeds(ctx, app.store, app.client, app.parser, app.log, app.concurrency); err != nil {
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

// visibleEntries is how many entries fit in the body: each entry
// occupies two lines (title line plus meta/snippet line).
func (m tuiModel) visibleEntries() int {
	n := m.bodyHeight() / 2
	if n < 1 {
		return 1
	}
	return n
}

// twoPane reports whether the terminal is wide enough for the feed
// pane next to the entry pane.
func (m tuiModel) twoPane() bool {
	return m.width >= tuiTwoPaneMinWidth
}

// entryWidth is the width available to entry rows: the full width,
// or what remains next to the feed pane and its separator.
func (m tuiModel) entryWidth() int {
	if m.twoPane() {
		return m.width - tuiFeedPaneWidth - 1
	}
	return m.width
}

// clampScroll keeps the cursor in view, and also the entry below
// it, so the next item is always visible while moving down the
// list (mirroring the web UI). The lookahead needs at least two
// visible rows; with a single row the cursor alone fills the body.
func (m *tuiModel) clampScroll() {
	ve := m.visibleEntries()
	if m.cursor < m.top {
		m.top = m.cursor
	}
	if m.cursor >= m.top+ve {
		m.top = m.cursor - ve + 1
	}
	if ve >= 2 && m.cursor+1 < len(m.entries) && m.cursor+1 >= m.top+ve {
		m.top = m.cursor - ve + 2
	}
	if m.top < 0 {
		m.top = 0
	}
}

// clampFeedScroll keeps the feed pane selection in view. Feed rows
// are one line each, so the whole body height is available.
func (m *tuiModel) clampFeedScroll() {
	bh := m.bodyHeight()
	if m.feedCursor < m.feedTop {
		m.feedTop = m.feedCursor
	}
	if m.feedCursor >= m.feedTop+bh {
		m.feedTop = m.feedCursor - bh + 1
	}
	if m.feedTop < 0 {
		m.feedTop = 0
	}
}

// statusText is the status line content, with the animated spinner
// prefixed while a crawl is running.
func (m tuiModel) statusText() string {
	if m.crawling {
		return tuiSpinFrames[m.spinFrame%len(tuiSpinFrames)] + " " + m.status
	}
	return m.status
}

var (
	tuiTitleStyle  = lipgloss.NewStyle().Bold(true)
	tuiUnreadStyle = lipgloss.NewStyle().Bold(true)
	tuiDimStyle    = lipgloss.NewStyle().Faint(true)
	tuiCursorStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("2"))
	tuiDotStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	// tuiSelBg is the background of the selected row. Segments of a
	// selected row are rendered with this background one by one (see
	// selStyle) so the color survives the style resets between them.
	tuiSelBg    = lipgloss.Color("237")
	tuiSelStyle = lipgloss.NewStyle().Background(tuiSelBg)
)

// selStyle returns base with the selection background added when
// sel is true, and base unchanged otherwise.
func selStyle(base lipgloss.Style, sel bool) lipgloss.Style {
	if sel {
		return base.Background(tuiSelBg)
	}
	return base
}

func (m tuiModel) View() string {
	if m.mode == tuiModeRead {
		return m.readView()
	}
	if m.showHelp {
		return m.helpView()
	}
	var b strings.Builder

	viewLabel := m.msg.AllLabel
	if m.view == tuiViewSaved {
		viewLabel = m.msg.ReadLater
	}
	header := "feedborne — " + viewLabel
	if m.feedID() > 0 {
		header += " · " + feedLabel(m.feeds[m.feedCursor-1])
	}
	header += " · " + m.msg.UnreadText(m.unread)
	b.WriteString(tuiTitleStyle.Render(header))
	b.WriteByte('\n')

	for _, line := range m.bodyLines() {
		b.WriteString(line)
		b.WriteByte('\n')
	}

	if m.mode == tuiModeAdd {
		b.WriteString(m.msg.AddFeedPrompt + m.input + "▌")
	} else {
		b.WriteString(tuiDimStyle.Render(m.statusText()))
	}
	b.WriteByte('\n')
	help := m.listHelp()
	if m.mode == tuiModeAdd {
		help = m.msg.AddFeedHint
	}
	b.WriteString(tuiDimStyle.Render(help))
	return b.String()
}

// bodyLines renders the list body as exactly bodyHeight lines: the
// entry rows alone, or joined with the feed pane in two-pane mode.
// A load error spans the full width instead of the panes.
func (m tuiModel) bodyLines() []string {
	right := m.entryLines()
	if !m.twoPane() || m.loadErr != nil {
		return right
	}
	left := m.feedLines()
	lines := make([]string, 0, m.bodyHeight())
	for i := range right {
		lines = append(lines, padRight(left[i], tuiFeedPaneWidth)+tuiDimStyle.Render("│")+right[i])
	}
	return lines
}

// entryLines renders the entry pane (or the error / empty state) as
// exactly bodyHeight lines.
func (m tuiModel) entryLines() []string {
	bh := m.bodyHeight()
	lines := make([]string, 0, bh)
	switch {
	case m.loadErr != nil:
		lines = append(lines, m.loadErr.Error())
	case len(m.entries) == 0:
		if m.view == tuiViewSaved {
			lines = append(lines, m.msg.EmptySaved)
		} else {
			lines = append(lines, m.msg.EmptyLead+"feedborne crawl"+m.msg.EmptyTail)
		}
	default:
		end := m.top + m.visibleEntries()
		if end > len(m.entries) {
			end = len(m.entries)
		}
		w := m.entryWidth()
		for i := m.top; i < end; i++ {
			l1, l2 := m.renderEntryLines(i, w)
			lines = append(lines, l1, l2)
		}
	}
	if len(lines) > bh {
		lines = lines[:bh]
	}
	for len(lines) < bh {
		lines = append(lines, "")
	}
	return lines
}

// feedLines renders the feed pane as exactly bodyHeight lines: an
// "all feeds" row followed by one row per feed. The selected row
// carries the highlight background while the pane has focus.
func (m tuiModel) feedLines() []string {
	bh := m.bodyHeight()
	lines := make([]string, 0, bh)
	end := m.feedTop + bh
	if end > len(m.feeds)+1 {
		end = len(m.feeds) + 1
	}
	for idx := m.feedTop; idx < end; idx++ {
		label := m.msg.AllFeeds
		if idx > 0 {
			label = feedLabel(m.feeds[idx-1])
		}
		sel := idx == m.feedCursor && m.focusFeed
		cursor := "  "
		cursorStyle := lipgloss.NewStyle()
		if idx == m.feedCursor {
			cursor = "❯ "
			cursorStyle = tuiCursorStyle
		}
		line := selStyle(cursorStyle, sel).Render(cursor) +
			selStyle(lipgloss.NewStyle(), sel).Render(shortText(label, tuiFeedPaneWidth-2))
		if sel {
			line = padSelRight(line, tuiFeedPaneWidth)
		}
		lines = append(lines, line)
	}
	for len(lines) < bh {
		lines = append(lines, "")
	}
	return lines
}

// helpView renders the help overlay listing every key.
func (m tuiModel) helpView() string {
	var b strings.Builder
	b.WriteString(tuiTitleStyle.Render("feedborne — " + m.msg.KeyHelp))
	b.WriteByte('\n')

	msg := m.msg
	rows := [][2]string{
		{"j / k", msg.KeyNext + " / " + msg.KeyPrev},
		{"g / G", msg.KeyFirstLast},
		{"tab", msg.KeySwitchPane},
		{"enter", msg.KeyRead},
		{"o", msg.KeyOpenBrowser},
		{"s", msg.KeySave},
		{"l", msg.KeyView},
	}
	if m.app.bookmarks != nil {
		rows = append(rows, [2]string{"b", msg.KeyBookmark})
	}
	rows = append(rows,
		[2]string{"r", msg.KeyCrawl},
		[2]string{"a", msg.AddFeed},
		[2]string{"?", msg.KeyHelp},
		[2]string{"q", msg.KeyQuit},
	)
	bh := m.bodyHeight()
	shown := len(rows)
	if shown > bh {
		shown = bh
	}
	for i := 0; i < shown; i++ {
		b.WriteString(fmt.Sprintf("%-7s %s", rows[i][0], rows[i][1]))
		b.WriteByte('\n')
	}
	for i := shown; i < bh; i++ {
		b.WriteByte('\n')
	}
	b.WriteString(tuiDimStyle.Render(m.statusText()))
	b.WriteByte('\n')
	b.WriteString(tuiDimStyle.Render("? / esc / q " + msg.KeyBack))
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
	parts = append(parts, "? "+msg.KeyHelp, "q "+msg.KeyQuit)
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

	b.WriteString(tuiDimStyle.Render(m.statusText()))
	b.WriteByte('\n')
	help := "j/k scroll · o " + m.msg.KeyOpenBrowser
	if m.app.bookmarks != nil {
		help += " · b " + m.msg.KeyBookmark
	}
	help += " · q " + m.msg.KeyBack
	b.WriteString(tuiDimStyle.Render(help))
	return b.String()
}

// snippetText flattens an entry description to a single line of
// plain text for the entry list's second row.
func snippetText(desc string) string {
	return strings.Join(strings.Fields(stripHTML(desc)), " ")
}

// padRight pads s with plain spaces to the given display width.
func padRight(s string, width int) string {
	if w := lipgloss.Width(s); w < width {
		return s + strings.Repeat(" ", width-w)
	}
	return s
}

// padSelRight pads a selected row with background-colored spaces
// so the highlight spans the full pane width.
func padSelRight(line string, width int) string {
	if w := lipgloss.Width(line); w < width {
		return line + tuiSelStyle.Render(strings.Repeat(" ", width-w))
	}
	return line
}

// renderEntryLines renders one entry as two lines of the given
// width: the title line (cursor, unread dot, saved star, title —
// bold while unread) and the meta line (feed, date and a one-line
// description snippet) indented under the title. When the entry is
// selected and the entry pane has focus, both lines carry the
// selection background across the full width.
func (m tuiModel) renderEntryLines(i int, width int) (string, string) {
	e := m.entries[i]
	sel := i == m.cursor && !(m.twoPane() && m.focusFeed)

	cursor := "  "
	cursorStyle := lipgloss.NewStyle()
	if i == m.cursor {
		cursor = "❯ "
		cursorStyle = tuiCursorStyle
	}
	dot := "  "
	if !e.Read {
		dot = "● "
	}
	saved := "  "
	if e.Saved {
		saved = "★ "
	}
	// Budget: cursor(2) + dot(2) + saved(2) + title.
	titleWidth := width - 6
	if titleWidth < 10 {
		titleWidth = 10
	}
	titleStyle := lipgloss.NewStyle()
	if !e.Read {
		titleStyle = tuiUnreadStyle
	}
	line1 := selStyle(cursorStyle, sel).Render(cursor) +
		selStyle(tuiDotStyle, sel).Render(dot) +
		selStyle(lipgloss.NewStyle(), sel).Render(saved) +
		selStyle(titleStyle, sel).Render(shortText(e.Title, titleWidth))

	contentWidth := width - 6 // the meta line is indented under the title
	if contentWidth < 1 {
		contentWidth = 1
	}
	meta := e.FeedTitle
	if d := formatTime(e.PublishedAt); d != "" {
		meta += " · " + d
	}
	content := meta
	if snippet := snippetText(e.Description); snippet != "" {
		if avail := contentWidth - len([]rune(meta)) - 3; avail > 0 {
			content = meta + " · " + shortText(snippet, avail)
		}
	}
	if len([]rune(content)) > contentWidth {
		content = shortText(content, contentWidth)
	}
	line2 := selStyle(tuiDimStyle, sel).Render("      " + content)

	if sel {
		line1 = padSelRight(line1, width)
		line2 = padSelRight(line2, width)
	}
	return line1, line2
}
