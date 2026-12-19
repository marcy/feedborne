package main

import (
	"path/filepath"
	"testing"
)

// TestNewContainerWiring checks that the dig container resolves the
// component graph: the server and the store are provided, and the
// optional Bookmarker stays nil while the Notion feature is not
// configured through environment variables. The variables are cleared
// explicitly so the test does not depend on the environment it runs in.
// testConfig is loadConfig pointed at a throwaway database.
func testConfig(t *testing.T) Config {
	t.Helper()
	cfg := loadConfig()
	cfg.DBPath = filepath.Join(t.TempDir(), "test.db")
	return cfg
}

func TestNewContainerWiring(t *testing.T) {
	t.Setenv("FEEDBORNE_NOTION_TOKEN", "")
	t.Setenv("FEEDBORNE_NOTION_DATA_SOURCE_ID", "")
	c, err := newContainer(testConfig(t), newLogger())
	if err != nil {
		t.Fatalf("newContainer: %v", err)
	}
	err = c.Invoke(func(store *Store, s *server) {
		if store == nil || s == nil {
			t.Fatal("container should provide the store and the server")
		}
		if s.store != store {
			t.Error("server should share the container's store")
		}
		if s.bookmarks != nil {
			t.Error("bookmarks should be nil without Notion env configuration")
		}
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
}

// TestNewContainerWiringWithNotion checks the other half of the
// conditional wiring: with the Notion variables set, the container
// provides a Bookmarker to the server.
func TestNewContainerWiringWithNotion(t *testing.T) {
	t.Setenv("FEEDBORNE_NOTION_TOKEN", "tok")
	t.Setenv("FEEDBORNE_NOTION_DATA_SOURCE_ID", "ds-1")
	c, err := newContainer(testConfig(t), newLogger())
	if err != nil {
		t.Fatalf("newContainer: %v", err)
	}
	err = c.Invoke(func(s *server) {
		if s.bookmarks == nil {
			t.Error("bookmarks should be provided when the Notion env is set")
		}
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
}
