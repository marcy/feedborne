package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mmcdole/gofeed"
)

// seedTUIEntries registers one feed with n unread entries and returns
// the store.
func seedTUIEntries(t *testing.T, n int) *Store {
	t.Helper()
	store := testStore(t)
	ctx := context.Background()
	if err := store.AddFeed(ctx, "https://example.com/feed.rss"); err != nil {
		t.Fatalf("AddFeed: %v", err)
	}
	feeds, err := store.ListFeeds(ctx)
	if err != nil || len(feeds) != 1 {
		t.Fatalf("ListFeeds: %v (%d feeds)", err, len(feeds))
	}
	for i := 0; i < n; i++ {
		_, err := store.InsertEntry(ctx, feeds[0].ID,
			fmt.Sprintf("guid-%d", i),
			fmt.Sprintf("https://example.com/%d", i),
			fmt.Sprintf("Entry %d", i), "desc", nil)
		if err != nil {
			t.Fatalf("InsertEntry: %v", err)
		}
	}
	return store
}

func loadedModel(t *testing.T, store *Store, n int) tuiModel {
	t.Helper()
	m := newTuiModel(newTUIApp(tuiDeps{Store: store}))
	msg := m.loadEntries()()
	updated, _ := m.Update(msg)
	model := updated.(tuiModel)
	if len(model.entries) != n {
		t.Fatalf("loaded %d entries, want %d", len(model.entries), n)
	}
	return model
}

func keyMsg(s string) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func TestTUILoadMarksFirstEntryRead(t *testing.T) {
	store := seedTUIEntries(t, 3)
	m := loadedModel(t, store, 3)

	if !m.entries[0].Read {
		t.Error("first entry should be marked read on focus")
	}
	if m.entries[1].Read || m.entries[2].Read {
		t.Error("unfocused entries should stay unread")
	}
	if m.unread != 2 {
		t.Errorf("unread = %d, want 2", m.unread)
	}
}

func TestTUIMoveClampsAndMarksRead(t *testing.T) {
	store := seedTUIEntries(t, 3)
	m := loadedModel(t, store, 3)

	updated, _ := m.Update(keyMsg("j"))
	m = updated.(tuiModel)
	if m.cursor != 1 {
		t.Fatalf("cursor = %d, want 1", m.cursor)
	}
	if !m.entries[1].Read {
		t.Error("entry under cursor should be marked read")
	}

	// Moving past the end clamps to the last entry.
	for i := 0; i < 5; i++ {
		updated, _ = m.Update(keyMsg("j"))
		m = updated.(tuiModel)
	}
	if m.cursor != 2 {
		t.Errorf("cursor = %d, want 2 (clamped)", m.cursor)
	}
	if m.unread != 0 {
		t.Errorf("unread = %d, want 0", m.unread)
	}

	// Moving up past the start clamps to 0.
	for i := 0; i < 5; i++ {
		updated, _ = m.Update(keyMsg("k"))
		m = updated.(tuiModel)
	}
	if m.cursor != 0 {
		t.Errorf("cursor = %d, want 0 (clamped)", m.cursor)
	}
}

// The entry below the cursor stays in view while moving down, so
// the cursor never sits on the last visible row unless it is on
// the last entry.
func TestTUIKeepNextEntryVisible(t *testing.T) {
	store := seedTUIEntries(t, 10)
	m := loadedModel(t, store, 10)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 13})
	m = updated.(tuiModel)
	if ve := m.visibleEntries(); ve != 5 {
		t.Fatalf("visibleEntries = %d, want 5", ve)
	}

	for step := 0; step < 12; step++ {
		ve := m.visibleEntries()
		if m.cursor < m.top || m.cursor >= m.top+ve {
			t.Fatalf("step %d: cursor %d outside view [%d, %d)",
				step, m.cursor, m.top, m.top+ve)
		}
		if m.cursor+1 < len(m.entries) && m.cursor+1 >= m.top+ve {
			t.Fatalf("step %d: entry below cursor %d not visible, view [%d, %d)",
				step, m.cursor, m.top, m.top+ve)
		}
		updated, _ = m.Update(keyMsg("j"))
		m = updated.(tuiModel)
	}
	if m.cursor != 9 {
		t.Errorf("cursor = %d, want 9 (last entry)", m.cursor)
	}
	if m.top != 5 {
		t.Errorf("top = %d, want 5 (last page)", m.top)
	}
}

func TestTUIQuitKey(t *testing.T) {
	store := seedTUIEntries(t, 1)
	m := loadedModel(t, store, 1)

	_, cmd := m.Update(keyMsg("q"))
	if cmd == nil {
		t.Fatal("q should return a quit command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Errorf("q command produced %T, want tea.QuitMsg", cmd())
	}
}

func TestTUIToggleSaved(t *testing.T) {
	store := seedTUIEntries(t, 2)
	m := loadedModel(t, store, 2)

	updated, _ := m.Update(keyMsg("s"))
	m = updated.(tuiModel)
	if !m.entries[0].Saved {
		t.Fatal("entry should be saved after s")
	}
	saved, err := store.SavedEntries(context.Background(), 10, 0)
	if err != nil || len(saved) != 1 {
		t.Fatalf("SavedEntries = %d, %v; want 1 saved", len(saved), err)
	}

	updated, _ = m.Update(keyMsg("s"))
	m = updated.(tuiModel)
	if m.entries[0].Saved {
		t.Error("entry should be unsaved after second s")
	}
}

func TestTUISwitchToSavedView(t *testing.T) {
	store := seedTUIEntries(t, 3)
	m := loadedModel(t, store, 3)

	// Save the first entry, then switch to the saved view.
	updated, _ := m.Update(keyMsg("s"))
	m = updated.(tuiModel)
	updated, cmd := m.Update(keyMsg("l"))
	m = updated.(tuiModel)
	if cmd == nil {
		t.Fatal("l should reload entries")
	}
	updated, _ = m.Update(cmd())
	m = updated.(tuiModel)
	if m.view != tuiViewSaved {
		t.Fatalf("view = %d, want saved", m.view)
	}
	if len(m.entries) != 1 {
		t.Fatalf("saved view has %d entries, want 1", len(m.entries))
	}

	// Unsaving in the saved view removes the row.
	updated, _ = m.Update(keyMsg("s"))
	m = updated.(tuiModel)
	if len(m.entries) != 0 {
		t.Errorf("saved view has %d entries after unsave, want 0", len(m.entries))
	}
}

func TestTUIOpenUsesOpener(t *testing.T) {
	store := seedTUIEntries(t, 1)
	m := loadedModel(t, store, 1)

	var opened string
	orig := openURL
	openURL = func(url string) error { opened = url; return nil }
	defer func() { openURL = orig }()

	m.Update(keyMsg("o"))
	if opened != "https://example.com/0" {
		t.Errorf("opened = %q, want the focused entry URL", opened)
	}
}

func TestTUIAddFeedFlow(t *testing.T) {
	// A local RSS server keeps the post-add crawl hermetic.
	rss := `<?xml version="1.0"?><rss version="2.0"><channel>
<title>Example</title><link>https://example.com</link><description>d</description>
<item><title>Hello</title><link>https://example.com/a</link><guid>g1</guid></item>
</channel></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, rss)
	}))
	defer srv.Close()

	store := testStore(t)
	app := newTUIApp(tuiDeps{Store: store, Client: srv.Client(), Parser: gofeed.NewParser()})
	m := newTuiModel(app)

	// Open the prompt and type the URL.
	updated, _ := m.Update(keyMsg("a"))
	m = updated.(tuiModel)
	if m.mode != tuiModeAdd {
		t.Fatal("a should open the add-feed prompt")
	}
	for _, r := range srv.URL {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = updated.(tuiModel)
	}
	if m.input != srv.URL {
		t.Fatalf("input = %q, want %q", m.input, srv.URL)
	}

	// Enter submits; the returned command registers and crawls.
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(tuiModel)
	if cmd == nil {
		t.Fatal("enter should start the add-feed command")
	}
	done := cmd().(addFeedDoneMsg)
	if done.err != nil {
		t.Fatalf("add feed: %v", done.err)
	}
	updated, cmd = m.Update(done)
	m = updated.(tuiModel)
	if m.mode != tuiModeList {
		t.Error("should return to list mode after add")
	}
	// The follow-up reload shows the crawled entry.
	updated, _ = m.Update(cmd())
	m = updated.(tuiModel)
	if len(m.entries) != 1 || m.entries[0].Title != "Hello" {
		t.Errorf("entries after add = %+v, want the crawled Hello entry", m.entries)
	}
}

func TestTUICrawlKeyReloads(t *testing.T) {
	store := seedTUIEntries(t, 1)
	app := newTUIApp(tuiDeps{Store: store, Client: http.DefaultClient, Parser: gofeed.NewParser()})
	m := newTuiModel(app)
	updated, _ := m.Update(m.loadEntries()())
	m = updated.(tuiModel)

	updated, cmd := m.Update(keyMsg("r"))
	m = updated.(tuiModel)
	if !m.crawling {
		t.Fatal("r should set crawling")
	}
	if cmd == nil {
		t.Fatal("r should start a crawl command")
	}
	// The crawl runs batched with the spinner tick: the batch
	// carries both commands, so run them and keep the crawl result
	// (the tick just returns a spinner message after ~100ms).
	var done *crawlDoneMsg
	for _, sub := range cmd().(tea.BatchMsg) {
		if sub == nil {
			continue
		}
		if dm, ok := sub().(crawlDoneMsg); ok {
			d := dm
			done = &d
		}
	}
	if done == nil {
		t.Fatal("r should batch a crawl command")
	}
	if done.err != nil {
		t.Fatalf("crawl: %v", done.err)
	}
	updated, cmd = m.Update(*done)
	m = updated.(tuiModel)
	if m.crawling {
		t.Error("crawling should clear when the crawl finishes")
	}
	if cmd == nil {
		t.Error("finished crawl should reload entries")
	}
}

func TestTUIReaderFlow(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if err := store.AddFeed(ctx, "https://example.com/feed.rss"); err != nil {
		t.Fatal(err)
	}
	feeds, _ := store.ListFeeds(ctx)
	if _, err := store.InsertEntry(ctx, feeds[0].ID, "g1", "https://example.com/a",
		"Deep Dive", "<p>First paragraph.</p><p>Second <b>paragraph</b>.</p>", nil); err != nil {
		t.Fatal(err)
	}
	m := loadedModel(t, store, 1)

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(tuiModel)
	if m.mode != tuiModeRead {
		t.Fatal("enter should open the reader")
	}
	joined := strings.Join(m.readLines, "\n")
	for _, want := range []string{"Deep Dive", "First paragraph.", "Second paragraph."} {
		if !strings.Contains(joined, want) {
			t.Errorf("reader lines missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "<p>") {
		t.Errorf("reader lines should have HTML stripped:\n%s", joined)
	}

	// q returns to the list.
	updated, _ = m.Update(keyMsg("q"))
	m = updated.(tuiModel)
	if m.mode != tuiModeList {
		t.Error("q should return from reader to list")
	}
}

func TestTUIBookmarkFlow(t *testing.T) {
	store := seedTUIEntries(t, 1)
	fake := &fakeBookmarker{}
	app := newTUIApp(tuiDeps{Store: store, Bookmarks: fake})
	m := newTuiModel(app)
	updated, _ := m.Update(m.loadEntries()())
	m = updated.(tuiModel)

	updated, cmd := m.Update(keyMsg("b"))
	m = updated.(tuiModel)
	if cmd == nil {
		t.Fatal("b should start a bookmark command when configured")
	}
	done := cmd().(bookmarkDoneMsg)
	if done.err != nil {
		t.Fatalf("bookmark: %v", done.err)
	}
	if fake.calls != 1 || fake.url != "https://example.com/0" {
		t.Fatalf("bookmarker calls = %d (%q), want one call for the entry URL", fake.calls, fake.url)
	}
	updated, _ = m.Update(done)
	m = updated.(tuiModel)
	if !m.entries[0].Bookmarked {
		t.Error("entry should be flagged bookmarked")
	}

	// Pressing b again reports it is already bookmarked.
	updated, cmd = m.Update(keyMsg("b"))
	m = updated.(tuiModel)
	if cmd != nil {
		t.Error("second b should not call the bookmarker again")
	}
	if fake.calls != 1 {
		t.Errorf("bookmarker called %d times, want 1", fake.calls)
	}
}

func TestTUIBookmarkNotConfigured(t *testing.T) {
	store := seedTUIEntries(t, 1)
	m := loadedModel(t, store, 1) // no Bookmarker in deps

	updated, cmd := m.Update(keyMsg("b"))
	m = updated.(tuiModel)
	if cmd != nil {
		t.Error("b without configuration should not start a command")
	}
	if m.status == "" {
		t.Error("b without configuration should explain itself in the status line")
	}
}

// seedTUIFeeds registers len(counts) feeds titled "Feed A", "Feed
// B", ... with counts[i] entries each, and returns the store and
// the feeds in registration order.
func seedTUIFeeds(t *testing.T, counts ...int) (*Store, []Feed) {
	t.Helper()
	store := testStore(t)
	ctx := context.Background()
	var feeds []Feed
	for i, n := range counts {
		url := fmt.Sprintf("https://example.com/feed-%d.rss", i)
		if err := store.AddFeed(ctx, url); err != nil {
			t.Fatalf("AddFeed: %v", err)
		}
		all, err := store.ListFeeds(ctx)
		if err != nil || len(all) == 0 {
			t.Fatalf("ListFeeds: %v", err)
		}
		f := all[len(all)-1] // ListFeeds is ordered by id
		title := fmt.Sprintf("Feed %c", 'A'+i)
		if err := store.UpdateFeedAfterFetch(ctx, f, title, "", ""); err != nil {
			t.Fatalf("UpdateFeedAfterFetch: %v", err)
		}
		f.Title = title
		feeds = append(feeds, f)
		for j := 0; j < n; j++ {
			_, err := store.InsertEntry(ctx, f.ID,
				fmt.Sprintf("guid-%d-%d", i, j),
				fmt.Sprintf("https://example.com/%d/%d", i, j),
				fmt.Sprintf("%s entry %d", title, j), "desc", nil)
			if err != nil {
				t.Fatalf("InsertEntry: %v", err)
			}
		}
	}
	return store, feeds
}

func TestTUIFeedFilter(t *testing.T) {
	store, feeds := seedTUIFeeds(t, 2, 3)
	m := loadedModel(t, store, 5)

	// Widen the terminal so the feed pane appears.
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	m = updated.(tuiModel)
	if !m.twoPane() {
		t.Fatal("width 120 should enable the two-pane layout")
	}
	view := m.View()
	for _, want := range []string{"All feeds", "Feed A", "Feed B"} {
		if !strings.Contains(view, want) {
			t.Errorf("feed pane missing %q:\n%s", want, view)
		}
	}

	// Tab focuses the feed pane; j moves from "all feeds" through
	// Feed A to Feed B, and the returned command reloads only the
	// newly selected feed's entries.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(tuiModel)
	if !m.focusFeed {
		t.Fatal("tab should focus the feed pane")
	}
	updated, cmd := m.Update(keyMsg("j"))
	m = updated.(tuiModel)
	if cmd == nil {
		t.Fatal("changing the feed should reload entries")
	}
	updated, _ = m.Update(cmd())
	m = updated.(tuiModel)
	updated, cmd = m.Update(keyMsg("j"))
	m = updated.(tuiModel)
	if m.feedCursor != 2 {
		t.Fatalf("feedCursor = %d, want 2 (Feed B)", m.feedCursor)
	}
	if cmd == nil {
		t.Fatal("changing the feed should reload entries")
	}
	updated, _ = m.Update(cmd())
	m = updated.(tuiModel)
	if len(m.entries) != 3 {
		t.Fatalf("filtered list has %d entries, want 3", len(m.entries))
	}
	for _, e := range m.entries {
		if e.FeedID != feeds[1].ID {
			t.Errorf("entry %q belongs to feed %d, want feed %d", e.Title, e.FeedID, feeds[1].ID)
		}
	}

	// The saved view respects the same filter: save one entry here,
	// switch views, and only it shows.
	updated, _ = m.Update(keyMsg("s"))
	m = updated.(tuiModel)
	updated, cmd = m.Update(keyMsg("l"))
	m = updated.(tuiModel)
	if cmd == nil {
		t.Fatal("l should reload entries")
	}
	updated, _ = m.Update(cmd())
	m = updated.(tuiModel)
	if m.view != tuiViewSaved {
		t.Fatal("l should switch to the saved view")
	}
	if len(m.entries) != 1 || m.entries[0].FeedID != feeds[1].ID {
		t.Errorf("saved view under the filter has %d entries, want the one saved entry of Feed B", len(m.entries))
	}
}

func TestTUITwoLineRows(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if err := store.AddFeed(ctx, "https://example.com/feed.rss"); err != nil {
		t.Fatal(err)
	}
	feeds, _ := store.ListFeeds(ctx)
	if err := store.UpdateFeedAfterFetch(ctx, feeds[0], "My Feed", "", ""); err != nil {
		t.Fatal(err)
	}
	newer := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	older := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if _, err := store.InsertEntry(ctx, feeds[0].ID, "g1", "https://example.com/a",
		"First Entry", "first description", &newer); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertEntry(ctx, feeds[0].ID, "g2", "https://example.com/b",
		"Second Entry", "<p>Hello <b>snippet</b>   world</p>", &older); err != nil {
		t.Fatal(err)
	}
	m := loadedModel(t, store, 2)

	lines := strings.Split(m.View(), "\n")
	titleIdx := -1
	for i, line := range lines {
		if strings.Contains(line, "Second Entry") {
			titleIdx = i
			break
		}
	}
	if titleIdx < 0 {
		t.Fatalf("second entry title line not found:\n%s", m.View())
	}
	// The still-unread second entry carries the ● indicator.
	if !strings.Contains(lines[titleIdx], "●") {
		t.Errorf("unread entry should show ●: %q", lines[titleIdx])
	}
	// The line right below holds feed, date and the snippet.
	meta := lines[titleIdx+1]
	for _, want := range []string{"My Feed", "·", "Hello snippet world"} {
		if !strings.Contains(meta, want) {
			t.Errorf("second row missing %q: %q", want, meta)
		}
	}
	if strings.Contains(meta, "<b>") {
		t.Errorf("second row should have HTML stripped: %q", meta)
	}
}

func TestTUIHelpOverlay(t *testing.T) {
	store := seedTUIEntries(t, 1)
	m := loadedModel(t, store, 1)

	updated, _ := m.Update(keyMsg("?"))
	m = updated.(tuiModel)
	if !m.showHelp {
		t.Fatal("? should open the help overlay")
	}
	view := m.View()
	for _, want := range []string{"switch pane", "first/last", "read later", "quit"} {
		if !strings.Contains(view, want) {
			t.Errorf("help view missing %q:\n%s", want, view)
		}
	}

	// q closes the overlay instead of quitting.
	updated, cmd := m.Update(keyMsg("q"))
	m = updated.(tuiModel)
	if m.showHelp {
		t.Error("q should close the help overlay")
	}
	if cmd != nil {
		t.Error("q in the help overlay should not quit")
	}

	// Esc closes it too.
	updated, _ = m.Update(keyMsg("?"))
	m = updated.(tuiModel)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(tuiModel)
	if m.showHelp {
		t.Error("esc should close the help overlay")
	}
}

func TestTUISpinnerTicksWhileCrawling(t *testing.T) {
	store := seedTUIEntries(t, 1)
	m := loadedModel(t, store, 1)
	m.crawling = true
	m.status = m.msg.Crawling

	updated, cmd := m.Update(spinTickMsg{})
	m = updated.(tuiModel)
	if m.spinFrame != 1 {
		t.Errorf("spinFrame = %d, want 1", m.spinFrame)
	}
	if cmd == nil {
		t.Error("spinner should keep ticking while crawling")
	}
	if !strings.Contains(m.View(), tuiSpinFrames[1]) {
		t.Errorf("status line should show the spinner frame:\n%s", m.View())
	}

	// Once the crawl is done the ticking stops.
	m.crawling = false
	_, cmd = m.Update(spinTickMsg{})
	if cmd != nil {
		t.Error("spinner should stop when no crawl is running")
	}
}

func TestTUIViewRendersEntries(t *testing.T) {
	store := seedTUIEntries(t, 2)
	m := loadedModel(t, store, 2)

	view := m.View()
	for _, want := range []string{"feedborne", "Entry 0", "Entry 1", "1 unread"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
}
