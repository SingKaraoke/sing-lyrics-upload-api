// Package lines keeps the Meilisearch "lines" index: one document per lyric
// line, so a song can be found from a line someone remembers (API-08).
package lines

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type Client struct {
	url, key string
	http     *http.Client
}

func New(url, key string) *Client {
	return &Client{url: strings.TrimRight(url, "/"), key: key, http: &http.Client{Timeout: 10 * time.Second}}
}

type Doc struct {
	ID      string `json:"id"`
	TrackID string `json:"trackId"`
	ISRC    string `json:"isrc,omitempty"`
	Title   string `json:"title"`
	Artist  string `json:"artist"`
	Line    int    `json:"line"`
	Text    string `json:"text"`
}

// Replace swaps every line of a track for the new version's lines.
func (c *Client) Replace(ctx context.Context, trackID string, docs []Doc) error {
	filter, _ := json.Marshal(map[string]string{"filter": fmt.Sprintf("trackId = %q", trackID)})
	if err := c.do(ctx, http.MethodPost, "/indexes/lines/documents/delete", filter); err != nil {
		return err
	}
	if len(docs) == 0 {
		return nil
	}
	body, _ := json.Marshal(docs)
	return c.do(ctx, http.MethodPost, "/indexes/lines/documents?primaryKey=id", body)
}

// EnsureIndex makes trackId filterable; safe to call on every start.
func (c *Client) EnsureIndex(ctx context.Context) error {
	body, _ := json.Marshal([]string{"trackId"})
	return c.do(ctx, http.MethodPut, "/indexes/lines/settings/filterable-attributes", body)
}

func (c *Client) do(ctx context.Context, method, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("meilisearch %s %s: %d", method, path, resp.StatusCode)
	}
	return nil
}

// Split turns ExtractText's plain text into indexable lines.
func Split(plain string) []string {
	var out []string
	for _, l := range strings.Split(plain, "\n") {
		if t := strings.TrimSpace(l); len([]rune(t)) >= 3 {
			out = append(out, t)
		}
	}
	return out
}
