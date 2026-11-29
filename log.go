package main

import (
	"log/slog"
	"os"
)

// newLogger builds the application logger. All diagnostics go through
// slog as text records on stdout, so log lines stay in order with the
// commands' own output and a plain redirect captures both.
func newLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stdout, nil))
}
