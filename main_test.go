package main

import (
	"path/filepath"
	"testing"
)

// TestNewContainerWiring checks that the dig container resolves the
// component graph: the server and the store are provided, and the
// optional Bookmarker stays nil while the Notion feature is not
// configured through environment variables.
func TestNewContainerWiring(t *testing.T) {
	c, err := newContainer(filepath.Join(t.TempDir(), "test.db"))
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
