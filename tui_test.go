package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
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
