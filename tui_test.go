package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	done := cmd().(crawlDoneMsg)
	if done.err != nil {
		t.Fatalf("crawl: %v", done.err)
	}
	updated, cmd = m.Update(done)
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
