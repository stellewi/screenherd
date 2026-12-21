package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

// Cache keeps the media a screen plays on its own disk, each file under the
// SHA-256 of what is in it, so that it plays without the network.
type Cache struct {
	dir string
	mu  sync.Mutex // one download at a time: a small device has neither the line nor the disk for more
}

var hexName = regexp.MustCompile(`^[0-9a-f]{64}$`)

func newCache(dir string) *Cache {
	_ = os.MkdirAll(dir, 0o700)
	return &Cache{dir: dir}
}

func (c *Cache) path(sum string) string { return filepath.Join(c.dir, sum) }

// has tells whether the file is there in full.
func (c *Cache) has(m MediaRef) bool {
	st, err := os.Stat(c.path(m.SHA256))
	return err == nil && (m.Size <= 0 || st.Size() == m.Size)
}

// ensure returns where the file is on disk, downloading it first when it is
// not there yet. A download that was cut short goes on where it stopped.
func (c *Cache) ensure(ctx context.Context, cl *Client, token string, m MediaRef) (string, error) {
	if !hexName.MatchString(m.SHA256) {
		return "", errors.New("the server named no valid checksum for " + m.Name)
	}
	final := c.path(m.SHA256)
	if c.has(m) {
		return final, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.has(m) {
		return final, nil
	}
	part := final + ".part"
	for attempt := 0; attempt < 2; attempt++ {
		if err := c.fetch(ctx, cl, token, m, part); err != nil {
			return "", err
		}
		sum, err := fileSum(part)
		if err != nil {
			return "", err
		}
		if sum == m.SHA256 {
			return final, os.Rename(part, final)
		}
		_ = os.Remove(part) // not what the server promised: once more from the start
	}
	return "", errors.New("the download of " + m.Name + " does not match its checksum")
}

func (c *Cache) fetch(ctx context.Context, cl *Client, token string, m MediaRef, part string) error {
	var have int64
	if st, err := os.Stat(part); err == nil {
		have = st.Size()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cl.base+m.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	res, err := cl.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY
	switch res.StatusCode {
	case http.StatusPartialContent:
		flags |= os.O_APPEND
	case http.StatusOK:
		flags |= os.O_TRUNC
	case http.StatusRequestedRangeNotSatisfiable:
		return nil // everything is there already; the checksum decides
	default:
		return fmt.Errorf("the server answered %d for %s", res.StatusCode, m.Name)
	}
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, res.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// prune removes every file the screen has no use for any more.
func (c *Cache) prune(keep map[string]bool) {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if len(name) >= 64 && !keep[name[:64]] {
			_ = os.Remove(filepath.Join(c.dir, name))
		}
	}
}
