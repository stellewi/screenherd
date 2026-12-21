package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	maxPlaylistItems  = 200
	defaultPicSeconds = 10
)

// mediaType is what an upload may be. The extension picks the entry and the
// first bytes of the file must agree with it.
type mediaType struct {
	kind, mime, ext string
	magic           func(h []byte) bool
}

func isFtyp(h []byte) bool { return len(h) >= 12 && string(h[4:8]) == "ftyp" }
func isEBML(h []byte) bool { return bytes.HasPrefix(h, []byte{0x1A, 0x45, 0xDF, 0xA3}) }
func isRIFF(tag string) func([]byte) bool {
	return func(h []byte) bool { return len(h) >= 12 && string(h[:4]) == "RIFF" && string(h[8:12]) == tag }
}
func hasPrefix(p string) func([]byte) bool {
	return func(h []byte) bool { return bytes.HasPrefix(h, []byte(p)) }
}

var mediaTypes = map[string]mediaType{
	"mp4":  {"video", "video/mp4", "mp4", isFtyp},
	"m4v":  {"video", "video/mp4", "mp4", isFtyp},
	"mov":  {"video", "video/quicktime", "mov", isFtyp},
	"webm": {"video", "video/webm", "webm", isEBML},
	"mkv":  {"video", "video/x-matroska", "mkv", isEBML},
	"jpg":  {"image", "image/jpeg", "jpg", hasPrefix("\xFF\xD8\xFF")},
	"jpeg": {"image", "image/jpeg", "jpg", hasPrefix("\xFF\xD8\xFF")},
	"png":  {"image", "image/png", "png", hasPrefix("\x89PNG\r\n\x1a\n")},
	"webp": {"image", "image/webp", "webp", isRIFF("WEBP")},
	"mp3": {"audio", "audio/mpeg", "mp3", func(h []byte) bool {
		return bytes.HasPrefix(h, []byte("ID3")) || (len(h) >= 2 && h[0] == 0xFF && h[1]&0xE0 == 0xE0)
	}},
	"m4a":  {"audio", "audio/mp4", "m4a", isFtyp},
	"aac":  {"audio", "audio/aac", "aac", func(h []byte) bool { return len(h) >= 2 && h[0] == 0xFF && h[1]&0xF6 == 0xF0 }},
	"ogg":  {"audio", "audio/ogg", "ogg", hasPrefix("OggS")},
	"oga":  {"audio", "audio/ogg", "ogg", hasPrefix("OggS")},
	"opus": {"audio", "audio/ogg", "opus", hasPrefix("OggS")},
	"flac": {"audio", "audio/flac", "flac", hasPrefix("fLaC")},
	"wav":  {"audio", "audio/wav", "wav", isRIFF("WAVE")},
}

// uploadError carries the translation key shown to the administrator.
type uploadError string

func (e uploadError) Error() string { return string(e) }

const (
	errMediaType   = uploadError("media_type")
	errMediaDup    = uploadError("media_dup")
	errMediaBig    = uploadError("media_big")
	errMediaUpload = uploadError("media_upload")
)

func (a *App) mediaDir() string { return filepath.Join(a.dataDir, "media") }

// saveMedia stores one uploaded file in the library. The file is hashed while
// it is written; its name on disk is that hash, so the same file is kept once.
func (a *App) saveMedia(src io.Reader, filename string) (*Media, error) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	typ, known := mediaTypes[ext]
	if !known {
		return nil, errMediaType
	}
	tmp, err := os.CreateTemp(a.mediaDir(), ".upload-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		tmp.Close()
		os.Remove(tmp.Name()) // a no-op once the file has been renamed into place
	}()
	head := make([]byte, 16)
	n, _ := io.ReadFull(src, head)
	head = head[:n]
	if !typ.magic(head) {
		return nil, errMediaType
	}
	sum := sha256.New()
	dst := io.MultiWriter(tmp, sum)
	if _, err := dst.Write(head); err != nil {
		return nil, err
	}
	size, err := io.Copy(dst, src)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return nil, errMediaBig
		}
		return nil, errMediaUpload
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	m := &Media{Name: clip(strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename)), 120), Kind: typ.kind,
		Mime: typ.mime, Ext: typ.ext, Size: size + int64(n), SHA256: hex.EncodeToString(sum.Sum(nil))}
	if m.Name == "" {
		m.Name = typ.kind
	}
	if _, err := a.store.MediaBySHA(m.SHA256); err == nil {
		return nil, errMediaDup
	}
	path := filepath.Join(a.mediaDir(), m.File())
	if err := os.Rename(tmp.Name(), path); err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0o640)
	m.DurationMs, m.Width, m.Height = probeMedia(path, m.Kind)
	if err := a.store.CreateMedia(m); err != nil {
		os.Remove(path)
		return nil, err
	}
	return m, nil
}

// probeMedia reads duration and picture size. It uses ffprobe when that is
// installed and otherwise only knows the size of JPEG and PNG pictures; the
// numbers are shown in the panel and nothing depends on them.
func probeMedia(path, kind string) (durationMs int64, width, height int) {
	if bin, err := exec.LookPath("ffprobe"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, bin, "-v", "error", "-show_entries",
			"format=duration:stream=codec_type,width,height", "-of", "json", path).Output()
		var info struct {
			Streams []struct {
				CodecType string `json:"codec_type"`
				Width     int    `json:"width"`
				Height    int    `json:"height"`
			} `json:"streams"`
			Format struct {
				Duration string `json:"duration"`
			} `json:"format"`
		}
		if err == nil && json.Unmarshal(out, &info) == nil {
			for _, s := range info.Streams {
				if s.CodecType == "video" && s.Width > 0 && width == 0 {
					width, height = s.Width, s.Height
				}
			}
			if sec, err := strconv.ParseFloat(info.Format.Duration, 64); err == nil && kind != "image" && sec > 0 {
				durationMs = int64(sec * 1000)
			}
			if width > 0 || durationMs > 0 {
				return
			}
		}
	}
	if kind == "image" {
		if f, err := os.Open(path); err == nil {
			defer f.Close()
			if cfg, _, err := image.DecodeConfig(f); err == nil {
				width, height = cfg.Width, cfg.Height
			}
		}
	}
	return
}

// cleanUploads removes what an interrupted upload left behind.
func (a *App) cleanUploads() {
	left, _ := filepath.Glob(filepath.Join(a.mediaDir(), ".upload-*"))
	for _, f := range left {
		os.Remove(f)
	}
}

func (a *App) serveMedia(w http.ResponseWriter, r *http.Request, m *Media) {
	f, err := os.Open(filepath.Join(a.mediaDir(), m.File()))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", m.Mime)
	w.Header().Set("ETag", `"`+m.SHA256+`"`)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeContent(w, r, "", time.Unix(m.CreatedAt, 0), f) // answers Range requests, so a download can resume
}

// ---- device side

// handleDeviceMedia lets an adopted screen download a library file.
func (a *App) handleDeviceMedia(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) != 64 {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing token"})
		return
	}
	d, err := a.store.DeviceByToken(hashToken(token))
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown device"})
		return
	}
	if d.Status != "adopted" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "this screen has not been adopted"})
		return
	}
	m, err := a.store.Media(pathID(r))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a.serveMedia(w, r, m)
}

// playlistContent is the "content" object a screen gets for a playlist.
func (a *App) playlistContent(c *Content) (map[string]any, error) {
	items, err := a.store.Items(c.ID)
	if err != nil {
		return nil, err
	}
	visual, audio := []map[string]any{}, []map[string]any{}
	for _, it := range items {
		e := map[string]any{"kind": it.Media.Kind, "name": it.Media.Name, "size": it.Media.Size, "sha256": it.Media.SHA256,
			"url": "/api/v1/device/media/" + strconv.FormatInt(it.Media.ID, 10)}
		if it.Role == "audio" {
			audio = append(audio, e)
			continue
		}
		if it.Media.Kind == "image" {
			e["seconds"] = it.Seconds
		}
		visual = append(visual, e)
	}
	return map[string]any{"type": "playlist", "title": c.Name, "items": visual, "audio": audio}, nil
}

// ---- panel: media library

func (a *App) handleMedia(w http.ResponseWriter, r *http.Request, v View) {
	l, err := a.load()
	if err != nil {
		a.fail(w, err)
		return
	}
	v.Active, v.D = "media", l
	a.render(w, r, "media", v)
}

func (a *App) handleMediaFile(w http.ResponseWriter, r *http.Request, v View) {
	m, err := a.store.Media(pathID(r))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a.serveMedia(w, r, m)
}

// handleMediaUpload takes one or more files. The body is read as a stream, so
// a large video never sits in memory; the CSRF field must come before the files.
func (a *App) handleMediaUpload(w http.ResponseWriter, r *http.Request) {
	user, csrf, ok := a.sessionOf(r)
	if !ok {
		a.needLogin(w, r)
		return
	}
	wantJSON := strings.Contains(r.Header.Get("Accept"), "application/json")
	lang := langOf(r)
	done := func(status int, kind, key string) {
		if wantJSON {
			out := map[string]string{kind: translate(lang, kind+"."+key)}
			writeJSON(w, status, out)
			return
		}
		back(w, r, "/media", kind, key)
	}
	r.Body = http.MaxBytesReader(w, r.Body, a.maxUpload)
	mr, err := r.MultipartReader()
	if err != nil {
		done(http.StatusBadRequest, "err", "media_upload")
		return
	}
	csrfOK, saved := false, 0
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			key := "media_upload"
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				key = "media_big"
			}
			done(http.StatusBadRequest, "err", key)
			return
		}
		switch p.FormName() {
		case "csrf":
			b, _ := io.ReadAll(io.LimitReader(p, 128))
			csrfOK = subtle.ConstantTimeCompare(b, []byte(csrf)) == 1
		case "file":
			if !csrfOK {
				http.Error(w, "invalid or missing CSRF token; reload the page and try again", http.StatusForbidden)
				return
			}
			if p.FileName() == "" {
				continue
			}
			m, err := a.saveMedia(p, p.FileName())
			if err != nil {
				// Take in the rest of the request first: a browser only reads the
				// answer once it has finished sending.
				_, _ = io.Copy(io.Discard, r.Body)
				var ue uploadError
				if errors.As(err, &ue) {
					done(http.StatusBadRequest, "err", string(ue))
					return
				}
				log.Printf("media upload: %v", err)
				done(http.StatusInternalServerError, "err", "media_upload")
				return
			}
			saved++
			log.Printf("media %d (%s, %s, %d bytes) uploaded by %s", m.ID, m.Name, m.Kind, m.Size, user)
		}
	}
	if saved == 0 {
		done(http.StatusBadRequest, "err", "media_none")
		return
	}
	done(http.StatusOK, "ok", "uploaded")
}

func (a *App) handleMediaRename(w http.ResponseWriter, r *http.Request, v View) {
	name := clip(r.FormValue("name"), 120)
	if name == "" {
		back(w, r, "/media", "err", "name")
		return
	}
	if err := a.store.RenameMedia(pathID(r), name); err != nil {
		a.fail(w, err)
		return
	}
	a.changed()
	back(w, r, "/media", "ok", "saved")
}

func (a *App) handleMediaDelete(w http.ResponseWriter, r *http.Request, v View) {
	m, err := a.store.Media(pathID(r))
	if err != nil {
		back(w, r, "/media", "err", "generic")
		return
	}
	if err := a.store.DeleteMedia(m.ID); err != nil {
		a.fail(w, err)
		return
	}
	_ = os.Remove(filepath.Join(a.mediaDir(), m.File()))
	log.Printf("media %d (%s) removed by %s", m.ID, m.Name, v.User)
	a.changed() // playlists that used it just became shorter
	back(w, r, "/media", "ok", "removed")
}

// ---- panel: playlist editor

func (a *App) playlistOf(w http.ResponseWriter, r *http.Request) (*Content, string, bool) {
	c, err := a.store.Content(pathID(r))
	if err != nil || c.Type != "playlist" && c.Type != "audio" { // an audio content keeps its tracks the same way
		http.NotFound(w, r)
		return nil, "", false
	}
	return c, "/contents/" + strconv.FormatInt(c.ID, 10), true
}

func (a *App) handlePlaylist(w http.ResponseWriter, r *http.Request, v View) {
	c, _, ok := a.playlistOf(w, r)
	if !ok {
		return
	}
	l, err := a.load()
	if err != nil {
		a.fail(w, err)
		return
	}
	if l.Items, err = a.store.Items(c.ID); err != nil {
		a.fail(w, err)
		return
	}
	l.Content = c
	v.Active, v.D = "contents", l
	a.render(w, r, "content", v)
}

func (a *App) handleItemAdd(w http.ResponseWriter, r *http.Request, v View) {
	c, self, ok := a.playlistOf(w, r)
	if !ok {
		return
	}
	role := r.FormValue("role")
	if role != "visual" && role != "audio" || c.Type == "audio" && role != "audio" {
		http.Error(w, "bad role", http.StatusBadRequest)
		return
	}
	seconds, _ := strconv.Atoi(r.FormValue("seconds"))
	if seconds == 0 {
		seconds = defaultPicSeconds
	}
	seconds = min(max(seconds, 3), 3600)
	have, err := a.store.ItemCount(c.ID)
	if err != nil {
		a.fail(w, err)
		return
	}
	added := 0
	for _, raw := range r.Form["media_id"] {
		id, _ := strconv.ParseInt(raw, 10, 64)
		m, err := a.store.Media(id)
		if err != nil {
			continue
		}
		if (role == "audio") != (m.Kind == "audio") { // music goes with music, pictures and video with the screen
			continue
		}
		if have+added >= maxPlaylistItems {
			back(w, r, self, "err", "playlist_full")
			return
		}
		if err := a.store.AddItem(c.ID, m.ID, role, seconds); err != nil {
			a.fail(w, err)
			return
		}
		added++
	}
	if added == 0 {
		back(w, r, self, "err", "pick_media")
		return
	}
	a.changed()
	back(w, r, self, "ok", "saved")
}

func itemID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("item"), 10, 64)
	return id
}

func (a *App) handleItemChange(w http.ResponseWriter, r *http.Request, v View) {
	c, self, ok := a.playlistOf(w, r)
	if !ok {
		return
	}
	var err error
	switch r.FormValue("do") {
	case "up":
		err = a.store.MoveItem(c.ID, itemID(r), true)
	case "down":
		err = a.store.MoveItem(c.ID, itemID(r), false)
	case "seconds":
		n, _ := strconv.Atoi(r.FormValue("seconds"))
		err = a.store.SetItemSeconds(c.ID, itemID(r), min(max(n, 3), 3600))
	case "remove":
		err = a.store.DeleteItem(c.ID, itemID(r))
	default:
		http.Error(w, "bad action", http.StatusBadRequest)
		return
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
		a.fail(w, err)
		return
	}
	a.changed()
	back(w, r, self, "ok", "saved")
}
