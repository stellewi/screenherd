package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	errUnauthorized = errors.New("the server does not know this device")
	errBlocked      = errors.New("the server has blocked this device")
)

// Client speaks the Screenherd device protocol, version 1.
type Client struct {
	base string
	http *http.Client
}

func newClient(base string) *Client {
	return &Client{base: base, http: &http.Client{}}
}

// normalize accepts "10.0.0.5:8088", "tv.example.com" or a full URL and
// returns the server's base URL.
func normalize(input string) (string, bool) {
	s := strings.TrimRight(strings.TrimSpace(input), "/")
	if s == "" || strings.ContainsAny(s, " \t") {
		return "", false
	}
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", false
	}
	return s, true
}

// isScreenherd tells whether a Screenherd server answers at the base URL.
func (c *Client) isScreenherd(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/healthz", nil)
	res, err := c.http.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64))
	return res.StatusCode == 200 && strings.TrimSpace(string(body)) == "ok"
}

func (c *Client) post(ctx context.Context, path, token string, body, out any) error {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		return errUnauthorized
	case res.StatusCode == http.StatusForbidden && token == "": // only registering is answered so
		return errBlocked
	case res.StatusCode != http.StatusOK:
		return fmt.Errorf("the server answered %d", res.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(out); err != nil {
		return fmt.Errorf("unexpected answer from the server: %w", err)
	}
	return nil
}

// register makes the device known to the server and returns its uid and token.
func (c *Client) register(ctx context.Context, info map[string]string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var out struct {
		UID   string `json:"device_uid"`
		Token string `json:"token"`
	}
	if err := c.post(ctx, "/api/v1/devices/register", "", info, &out); err != nil {
		return "", "", err
	}
	if out.Token == "" {
		return "", "", errors.New("the server gave no token")
	}
	return out.UID, out.Token, nil
}

// MediaRef is a file from the server's library.
type MediaRef struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
	URL     string `json:"url"`
	Seconds int    `json:"seconds"`
}

// Content is what a screen shows.
type Content struct {
	Type  string     `json:"type"`
	URL   string     `json:"url"`
	Title string     `json:"title"`
	Items []MediaRef `json:"items"`
	Audio []MediaRef `json:"audio"`
}

// Audio is what a screen plays besides its picture.
type Audio struct {
	Title   string     `json:"title"`
	Shuffle bool       `json:"shuffle"`
	Items   []MediaRef `json:"items"`
	URL     string     `json:"url"`
}

// State is the server's answer to a sync.
type State struct {
	Rev         string   `json:"rev"`
	Status      string   `json:"status"`
	PairingCode string   `json:"pairing_code"`
	Name        string   `json:"name"`
	Content     *Content `json:"content"`
	Audio       *Audio   `json:"audio"`
	Volume      *int     `json:"volume"`
}

// sync reports what the player is doing and waits for a state other than rev.
func (c *Client) sync(ctx context.Context, token, rev string, wait int, state, detail string) (*State, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(wait+15)*time.Second)
	defer cancel()
	if len(detail) > 200 {
		detail = detail[:200]
	}
	var raw json.RawMessage
	err := c.post(ctx, "/api/v1/device/sync", token, map[string]any{"rev": rev, "wait": wait, "app_version": version,
		"status": map[string]string{"state": state, "detail": detail}}, &raw)
	if err != nil {
		return nil, nil, err
	}
	st := &State{}
	if err := json.Unmarshal(raw, st); err != nil {
		return nil, nil, fmt.Errorf("unexpected answer from the server: %w", err)
	}
	return st, raw, nil
}
