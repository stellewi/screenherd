package main

import (
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

//go:embed web/templates/*.html web/static
var webFS embed.FS

// Hub wakes every waiting long-poll whenever something an admin did may have
// changed what a device should show.
type Hub struct {
	mu sync.Mutex
	ch chan struct{}
}

func (h *Hub) Wait() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ch == nil {
		h.ch = make(chan struct{})
	}
	return h.ch
}

func (h *Hub) Notify() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ch != nil {
		close(h.ch)
		h.ch = nil
	}
}

type App struct {
	store     *Store
	dataDir   string
	maxUpload int64 // bytes one media upload may have
	hub       Hub
	streams   *Streams // camera walls and server-side browsers
	updater   *Updater // looks for newer releases and asks for the update
	pages     map[string]*template.Template
	clock     chan struct{} // wakes the schedules' clock when something changed

	mu       sync.Mutex
	regTimes map[string][]time.Time // registrations per address
	logins   map[string][]time.Time // failed logins per address
	scans    map[int64]*scanResult  // what the last look at each recorder found

	scanRun sync.Mutex // one recorder is asked at a time
}

func NewApp(store *Store, dataDir string, maxUpload int64, streams *Streams, updater *Updater) (*App, error) {
	a := &App{store: store, dataDir: dataDir, maxUpload: maxUpload, streams: streams, updater: updater, pages: map[string]*template.Template{},
		regTimes: map[string][]time.Time{}, logins: map[string][]time.Time{}, clock: make(chan struct{}, 1)}
	funcs := template.FuncMap{"version": func() string { return version }, "date": func(ts int64) string { return time.Unix(ts, 0).Format("2006-01-02") }, "ago": ago, "asset": asset, "inc": func(i int) int { return i + 1 },
		// row packs what one playlist line needs: the page, the entry and where it stands.
		"row": func(v View, it Item, i, n int) map[string]any {
			return map[string]any{"V": v, "It": it, "I": i, "First": i == 0, "Last": i == n-1}
		},
		"ints": func(v ...int) []int { return v },
		// sound hands the page and what a schedule says about sound to the "sound" template.
		"sound": func(v View, n soundNote) map[string]any { return map[string]any{"V": v, "N": n} },
		// pack hands the page and one recorder to the connection form.
		"pack": func(v View, rc *Recorder) map[string]any { return map[string]any{"V": v, "R": rc} },
		"seq": func(from, to int) (out []int) {
			for i := from; i <= to; i++ {
				out = append(out, i)
			}
			return
		}}
	for page, layout := range map[string]string{
		"dashboard": "layout", "devices": "layout", "device": "layout", "groups": "layout", "contents": "layout",
		"content": "layout", "media": "layout", "cameras": "layout", "recorder": "layout", "wall": "layout", "browser": "layout", "schedule": "layout", "schedules": "layout", "audio": "layout", "users": "layout", "account": "layout", "update": "layout",
		"login": "auth", "setup": "auth",
	} {
		t, err := template.New(layout+".html").Funcs(funcs).ParseFS(webFS, "web/templates/"+layout+".html", "web/templates/"+page+".html")
		if err != nil {
			return nil, err
		}
		a.pages[page] = t
	}
	return a, nil
}

func (a *App) Routes() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web/static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", cacheStatic(http.FileServerFS(static))))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok\n")) })

	// device protocol, see docs/protocol.md
	mux.HandleFunc("POST /api/v1/devices/register", a.handleRegister)
	mux.HandleFunc("POST /api/v1/device/sync", a.handleSync)
	mux.HandleFunc("GET /api/v1/device/media/{id}", a.handleDeviceMedia)
	// asked by the stream relay on this host, see streams.go
	mux.HandleFunc("POST /internal/stream-auth", a.streams.handleAuth)

	// admin panel
	mux.HandleFunc("GET /setup", a.handleSetup)
	mux.HandleFunc("POST /setup", a.handleSetup)
	mux.HandleFunc("GET /login", a.handleLogin)
	mux.HandleFunc("POST /login", a.handleLogin)
	mux.HandleFunc("GET /lang/{lang}", a.handleLang)
	mux.Handle("POST /logout", a.admin(a.handleLogout))
	mux.Handle("GET /{$}", a.admin(a.handleDashboard))
	mux.Handle("GET /users", a.admin(a.handleUsers))
	mux.Handle("POST /users", a.admin(a.handleUserAdd))
	mux.Handle("POST /users/{id}/password", a.admin(a.handleUserPassword))
	mux.Handle("POST /users/{id}/delete", a.admin(a.handleUserDelete))
	mux.Handle("GET /account", a.admin(a.handleAccount))
	mux.Handle("GET /update", a.admin(a.handleUpdate))
	mux.Handle("POST /update/check", a.admin(a.handleUpdateCheck))
	mux.Handle("POST /update/apply", a.admin(a.handleUpdateApply))
	mux.Handle("GET /api/admin/update", a.admin(a.handleUpdateState))
	mux.Handle("POST /account", a.admin(a.handleAccount))
	mux.Handle("GET /devices", a.admin(a.handleDevices))
	mux.Handle("GET /devices/{id}", a.admin(a.handleDevice))
	mux.Handle("POST /devices/{id}", a.admin(a.handleDeviceSave))
	mux.Handle("POST /devices/{id}/adopt", a.admin(a.handleAdopt))
	mux.Handle("POST /devices/{id}/delete", a.admin(a.handleDeviceDelete))
	mux.Handle("POST /devices/{id}/reject", a.admin(a.handleTurnAway("rejected")))
	mux.Handle("POST /devices/{id}/block", a.admin(a.handleTurnAway("blocked")))
	mux.Handle("GET /groups", a.admin(a.handleGroups))
	mux.Handle("POST /groups", a.admin(a.handleGroupSave))
	mux.Handle("POST /groups/{id}/delete", a.admin(a.handleGroupDelete))
	mux.Handle("GET /contents", a.admin(a.handleContents))
	mux.Handle("GET /schedules", a.admin(a.handleSchedules))
	mux.Handle("POST /contents", a.admin(a.handleContentSave))
	mux.Handle("POST /contents/{id}/delete", a.admin(a.handleContentDelete))
	mux.Handle("GET /contents/{id}", a.admin(a.handleContentPage))
	mux.Handle("POST /contents/{id}/wall", a.admin(a.handleWallSave))
	mux.Handle("POST /contents/{id}/browser", a.admin(a.handleBrowserSave))
	mux.Handle("POST /contents/{id}/schedule", a.admin(a.handleScheduleSave))
	mux.Handle("POST /contents/{id}/audio", a.admin(a.handleAudioSave))
	mux.Handle("POST /contents/{id}/input", a.admin(a.handleBrowserInput))
	mux.Handle("GET /contents/{id}/preview.jpg", a.admin(a.handleContentPreview))
	mux.Handle("GET /cameras", a.admin(a.handleCameras))
	mux.Handle("POST /cameras", a.admin(a.handleCameraSave))
	mux.Handle("POST /cameras/{id}/delete", a.admin(a.handleCameraDelete))
	mux.Handle("GET /cameras/{id}/snapshot.jpg", a.admin(a.handleCameraSnapshot))
	mux.Handle("POST /recorders", a.admin(a.handleRecorderSave))
	mux.Handle("GET /recorders/{id}", a.admin(a.handleRecorderPage))
	mux.Handle("POST /recorders/{id}/cameras", a.admin(a.handleRecorderCameras))
	mux.Handle("POST /recorders/{id}/delete", a.admin(a.handleRecorderDelete))
	mux.Handle("GET /recorders/{id}/channel/{n}/snapshot.jpg", a.admin(a.handleRecorderPicture))
	mux.Handle("GET /api/admin/streams", a.admin(a.handleStreamsJSON))
	mux.Handle("POST /contents/{id}/items", a.admin(a.handleItemAdd))
	mux.Handle("POST /contents/{id}/items/{item}", a.admin(a.handleItemChange))
	mux.Handle("GET /media", a.admin(a.handleMedia))
	mux.HandleFunc("POST /media", a.handleMediaUpload) // streams its body; checks the session itself
	mux.Handle("GET /media/{id}/file", a.admin(a.handleMediaFile))
	mux.Handle("POST /media/{id}", a.admin(a.handleMediaRename))
	mux.Handle("POST /media/{id}/delete", a.admin(a.handleMediaDelete))
	mux.Handle("GET /uploads/{file}", a.admin(a.handleUpload))
	mux.Handle("GET /api/admin/devices", a.admin(a.handleDevicesJSON))
	return securityHeaders(mux)
}

// Janitor removes pending devices that went away and expired sessions.
func (a *App) Janitor() {
	for range time.Tick(10 * time.Minute) {
		if n, err := a.store.PurgeStalePending(24 * time.Hour); err == nil && n > 0 {
			log.Printf("removed %d pending device(s) not seen for a day", n)
		}
		a.store.PurgeSessions()
	}
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; media-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func cacheStatic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		next.ServeHTTP(w, r)
	})
}

// ---- small helpers

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func hashToken(t string) string {
	s := sha256.Sum256([]byte(t))
	return hex.EncodeToString(s[:])
}

// pairingAlphabet leaves out characters that are easy to confuse on a TV screen.
const pairingAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func newPairingCode() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = pairingAlphabet[int(b[i])%len(pairingAlphabet)]
	}
	return string(b)
}

func normalizeCode(s string) string {
	s = strings.ToUpper(s)
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(pairingAlphabet, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// allow reports whether another event from key fits in max per window, and records it.
func (a *App) allow(m map[string][]time.Time, key string, max int, window time.Duration) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	cut := time.Now().Add(-window)
	kept := m[key][:0]
	for _, t := range m[key] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= max {
		m[key] = kept
		return false
	}
	m[key] = append(kept, time.Now())
	return true
}

func (a *App) count(m map[string][]time.Time, key string, window time.Duration) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n, cut := 0, time.Now().Add(-window)
	for _, t := range m[key] {
		if t.After(cut) {
			n++
		}
	}
	return n
}

func ago(ts int64) int64 {
	if ts == 0 {
		return -1
	}
	return time.Now().Unix() - ts
}

// asset is the address of a file of the panel itself, with a mark of its
// contents: after an upgrade a browser then fetches the new file instead of
// running the copy it kept.
func asset(name string) string {
	if v, ok := assets.Load(name); ok {
		return v.(string)
	}
	address := "/static/" + name
	if raw, err := webFS.ReadFile("web/static/" + name); err == nil {
		sum := sha256.Sum256(raw)
		address += "?v=" + hex.EncodeToString(sum[:5])
	}
	assets.Store(name, address)
	return address
}

var assets sync.Map
