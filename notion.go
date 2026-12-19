package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Bookmarker is the dependency the web server needs from the Notion
// integration: create one bookmark page for an entry. Depending on the
// interface instead of the concrete client keeps the HTTP handlers
// testable with a fake.
type Bookmarker interface {
	CreateBookmarkPage(ctx context.Context, title, url string) error
}

// notionConfig holds the settings for the optional "bookmark to Notion"
// feature. It is configured entirely through environment variables so no
// credential ever lands in the database or the repository:
//
//	FEEDBORNE_NOTION_TOKEN           internal integration token (ntn_...)
//	FEEDBORNE_NOTION_DATA_SOURCE_ID  data source (database) ID of the
//	                                 bookmark database, e.g. a Notion
//	                                 "My Links" database shared with the
//	                                 integration
//	FEEDBORNE_NOTION_API_BASE        API base URL (testing only)
type notionConfig struct {
	token        string
	dataSourceID string
	apiBase      string
	client       *http.Client // nil means http.DefaultClient
}

// notionFromEnv returns the config and whether the feature is enabled
// (both the token and the data source ID are set). It is called from
// configFromEnv; getenv is injected for tests.
func notionFromEnv(getenv func(string) string) (notionConfig, bool) {
	cfg := notionConfig{
		token:        getenv("FEEDBORNE_NOTION_TOKEN"),
		dataSourceID: getenv("FEEDBORNE_NOTION_DATA_SOURCE_ID"),
		apiBase:      getenv("FEEDBORNE_NOTION_API_BASE"),
	}
	if cfg.apiBase == "" {
		cfg.apiBase = "https://api.notion.com"
	}
	return cfg, cfg.token != "" && cfg.dataSourceID != ""
}

// CreateBookmarkPage creates one page in the configured data source with
// the entry's title in the "Name" title property and its URL in the
// "userDefined:URL" url property, matching the My Links database schema.
func (c notionConfig) CreateBookmarkPage(ctx context.Context, title, url string) error {
	payload := map[string]any{
		"parent": map[string]any{
			"type":           "data_source_id",
			"data_source_id": c.dataSourceID,
		},
		"properties": map[string]any{
			"Name": map[string]any{
				"title": []any{
					map[string]any{"text": map[string]any{"content": title}},
				},
			},
			"userDefined:URL": map[string]any{"url": url},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.apiBase+"/v1/pages", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Notion-Version", "2025-09-03")
	req.Header.Set("Content-Type", "application/json")
	client := c.client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("notion api: %s: %s", resp.Status, string(msg))
	}
	return nil
}
