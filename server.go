package main

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.uber.org/dig"
)

//go:embed static
var staticFS embed.FS

const pageSize = 50

type pageData struct {
	Entries    []Entry
	Feeds      []Feed
	Unread     int
	HasMore    bool
	NextOffset int
	Lang       Lang
	Msg        Messages
	Theme      Theme
	Filter     string
	SavedCount int
	Notion     bool
}

type fragData struct {
	Entries    []Entry
	HasMore    bool
	NextOffset int
	Msg        Messages
	Filter     string
	Notion     bool
}

// entriesURL builds the load-more fragment URL, preserving the filter.
func entriesURL(offset int, filter string) string {
	u := "/entries?offset=" + strconv.Itoa(offset)
	if filter == "saved" {
		u += "&filter=saved"
	}
	return u
}

// bookmarkTitle is the bookmark button tooltip: the action label, or the
// error text when the last Notion request failed.
func bookmarkTitle(msg Messages, errText string) string {
	if errText != "" {
		return errText
	}
	return msg.SaveToNotion + " (b)"
}

func formatTime(t sql.NullTime) string {
	if !t.Valid {
		return ""
	}
	return t.Time.Local().Format("01/02 15:04")
}

func shortText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// server holds the web UI's dependencies. bookmarks is nil when the
// Notion bookmark feature is not configured; the bookmark button is
// hidden and the /bookmark endpoint rejects requests in that case.
type server struct {
	store     *Store
	bookmarks Bookmarker
	log       *slog.Logger
}

// serverDeps is the dig parameter struct for newServer. Bookmarks is
// optional: the container only provides it when the Notion feature is
// configured through environment variables.
type serverDeps struct {
	dig.In

	Store     *Store
	Bookmarks Bookmarker `optional:"true"`
	Log       *slog.Logger
}

func newServer(deps serverDeps) *server {
	log := deps.Log
	if log == nil {
		// Direct construction (tests) gets a quiet logger; the
		// container always provides the real one.
		log = slog.New(slog.DiscardHandler)
	}
	return &server{store: deps.Store, bookmarks: deps.Bookmarks, log: log}
}

func (s *server) renderEntries(ctx context.Context, offset int, msg Messages, filter string) (fragData, error) {
	var entries []Entry
	var err error
	if filter == "saved" {
		entries, err = s.store.SavedEntries(ctx, pageSize, offset)
	} else {
		entries, err = s.store.LatestEntries(ctx, pageSize, offset)
	}
	if err != nil {
		return fragData{}, err
	}
	return fragData{
		Entries:    entries,
		HasMore:    len(entries) == pageSize,
		NextOffset: offset + len(entries),
		Msg:        msg,
		Filter:     filter,
		Notion:     s.bookmarks != nil,
	}, nil
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.FileServerFS(staticFS))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		lang := detectLang(r)
		filter := r.URL.Query().Get("filter")
		if filter != "saved" {
			filter = "all"
		}
		frag, err := s.renderEntries(r.Context(), 0, messages(lang), filter)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		feeds, err := s.store.ListFeeds(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		unread, err := s.store.UnreadCount(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		saved, err := s.store.SavedCount(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		data := pageData{
			Entries:    frag.Entries,
			Feeds:      feeds,
			Unread:     unread,
			HasMore:    frag.HasMore,
			NextOffset: frag.NextOffset,
			Lang:       lang,
			Msg:        messages(lang),
			Theme:      detectTheme(r),
			Filter:     filter,
			SavedCount: saved,
			Notion:     s.bookmarks != nil,
		}
		if err := IndexPage(data).Render(r.Context(), w); err != nil {
			s.log.Error("render index", "err", err)
		}
	})
	mux.HandleFunc("GET /entries", func(w http.ResponseWriter, r *http.Request) {
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		if offset < 0 {
			offset = 0
		}
		filter := r.URL.Query().Get("filter")
		if filter != "saved" {
			filter = "all"
		}
		frag, err := s.renderEntries(r.Context(), offset, messages(detectLang(r)), filter)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := EntriesFrag(frag).Render(r.Context(), w); err != nil {
			s.log.Error("render entries", "err", err)
		}
	})
	mux.HandleFunc("POST /read", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "bad id", http.StatusBadRequest)
			return
		}
		if err := s.store.MarkRead(r.Context(), id); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		unread, err := s.store.UnreadCount(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, messages(detectLang(r)).UnreadText(unread))
	})
	mux.HandleFunc("POST /save", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "bad id", http.StatusBadRequest)
			return
		}
		entry, err := s.store.GetEntry(r.Context(), id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := s.store.SetSaved(r.Context(), id, !entry.Saved); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		entry.Saved = !entry.Saved
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := SaveButton(entry, messages(detectLang(r))).Render(r.Context(), w); err != nil {
			s.log.Error("render save button", "err", err)
		}
	})
	mux.HandleFunc("POST /bookmark", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "bad id", http.StatusBadRequest)
			return
		}
		if s.bookmarks == nil {
			http.Error(w, "notion bookmark is not configured", http.StatusBadRequest)
			return
		}
		entry, err := s.store.GetEntry(r.Context(), id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		msg := messages(detectLang(r))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if entry.Bookmarked {
			if err := BookmarkButton(entry, msg, "").Render(r.Context(), w); err != nil {
				s.log.Error("render bookmark button", "err", err)
			}
			return
		}
		if err := s.bookmarks.CreateBookmarkPage(r.Context(), entry.Title, entry.URL); err != nil {
			s.log.Error("bookmark entry", "id", id, "err", err)
			if rerr := BookmarkButton(entry, msg, err.Error()).Render(r.Context(), w); rerr != nil {
				s.log.Error("render bookmark button", "err", rerr)
			}
			return
		}
		if err := s.store.SetBookmarked(r.Context(), id, true); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		entry.Bookmarked = true
		if err := BookmarkButton(entry, msg, "").Render(r.Context(), w); err != nil {
			s.log.Error("render bookmark button", "err", err)
		}
	})
	mux.HandleFunc("POST /feeds", func(w http.ResponseWriter, r *http.Request) {
		url := strings.TrimSpace(r.FormValue("url"))
		if url != "" {
			if err := s.store.AddFeed(r.Context(), url); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if r.Header.Get("HX-Request") != "true" {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		feeds, err := s.store.ListFeeds(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		saved, err := s.store.SavedCount(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		filter := r.FormValue("filter")
		if filter != "saved" {
			filter = "all"
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := FeedsSidebar(feeds, messages(detectLang(r)), filter, saved, s.bookmarks != nil).Render(r.Context(), w); err != nil {
			s.log.Error("render feeds sidebar", "err", err)
		}
	})
	mux.HandleFunc("POST /feeds/delete", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid feed id", http.StatusBadRequest)
			return
		}
		if _, err := s.store.DeleteFeed(r.Context(), id); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if r.Header.Get("HX-Request") != "true" {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		feeds, err := s.store.ListFeeds(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		saved, err := s.store.SavedCount(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		filter := r.FormValue("filter")
		if filter != "saved" {
			filter = "all"
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := FeedsSidebar(feeds, messages(detectLang(r)), filter, saved, s.bookmarks != nil).Render(r.Context(), w); err != nil {
			s.log.Error("render feeds sidebar", "err", err)
		}
	})
	mux.HandleFunc("GET /lang", func(w http.ResponseWriter, r *http.Request) {
		lang := Lang(r.URL.Query().Get("set"))
		if lang != LangEN && lang != LangJA {
			lang = LangEN
		}
		http.SetCookie(w, &http.Cookie{
			Name:   "lang",
			Value:  string(lang),
			Path:   "/",
			MaxAge: 365 * 24 * 60 * 60,
		})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /theme", func(w http.ResponseWriter, r *http.Request) {
		theme := Theme(r.URL.Query().Get("set"))
		if !theme.valid() {
			theme = ThemeDark
		}
		http.SetCookie(w, &http.Cookie{
			Name:   "theme",
			Value:  string(theme),
			Path:   "/",
			MaxAge: 365 * 24 * 60 * 60,
		})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	// Middleware wraps every route: panic recovery outermost, then
	// the access log, then the mux itself.
	return chain(mux, recoverPanics(s.log), logRequests(s.log))
}

// shutdownTimeout bounds how long graceful shutdown waits for
// in-flight requests to finish before giving up.
const shutdownTimeout = 10 * time.Second

// runServe serves until ctx is cancelled (SIGINT/SIGTERM in main),
// then shuts down gracefully: the listener closes immediately, but
// requests already in flight are given up to shutdownTimeout to
// complete instead of being cut off.
func runServe(ctx context.Context, s *server, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second}
	s.log.Info("serving", "addr", addr, "url", "http://"+addr)
	return serve(ctx, srv, ln, s.log)
}

// serve runs srv on ln until ctx is cancelled or serving fails. A
// clean shutdown after cancellation is not an error.
func serve(ctx context.Context, srv *http.Server, ln net.Listener, log *slog.Logger) error {
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down", "timeout", shutdownTimeout.String())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("shutdown complete")
	return nil
}
