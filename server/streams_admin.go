package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	maxCameras    = 256
	maxCamsAtOnce = 64
)

// Masked is the camera's address with its password and query left out, for display.
func (c Camera) Masked() string {
	u, err := url.Parse(c.URL)
	if err != nil || u.Host == "" {
		return "…"
	}
	out := u.Scheme + "://"
	if u.User != nil {
		out += u.User.Username()
		if _, has := u.User.Password(); has {
			out += ":***"
		}
		out += "@"
	}
	out += u.Host + u.EscapedPath()
	if u.RawQuery != "" {
		out += "?…"
	}
	return out
}

// validCameraURL accepts the kinds of source the relay can pull.
func validCameraURL(raw string) bool {
	if len(raw) > 500 || strings.ContainsAny(raw, " \t\r\n\"'\\") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "rtsp", "rtsps", "rtmp", "rtmps", "http", "https":
		return true
	}
	return false
}

// parseNumbers reads "1-8, 10, 12" into the numbers it names, in order.
func parseNumbers(s string) ([]int, bool) {
	var out []int
	seen := map[int]bool{}
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		from, to, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(from)
		b := a
		if isRange && err == nil {
			b, err = strconv.Atoi(to)
		}
		if err != nil || a < 0 || b < a || b > 9999 || b-a >= maxCamsAtOnce {
			return nil, false
		}
		for n := a; n <= b; n++ {
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return out, len(out) > 0 && len(out) <= maxCamsAtOnce
}

// changed tells screens and the stream helpers that what should be shown may have changed.
func (a *App) changed() {
	a.hub.Notify()
	a.streams.Kick()
	select {
	case a.clock <- struct{}{}: // a schedule may have new times to wake up for
	default:
	}
}

// streamContent is what a screen is told for a wall or a server-side browser:
// an ordinary stream, so a player needs to know nothing about either.
func (a *App) streamContent(r *http.Request, c *Content) map[string]any {
	prefix, ok := "w", a.streams.WallsOK()
	if c.Type == "browser" {
		prefix, ok = "b", a.streams.BrowsersOK()
	}
	if !ok {
		return map[string]any{"type": "blank"}
	}
	return map[string]any{"type": "stream", "title": c.Name, "url": a.streams.PublicURL(r, prefix+strconv.FormatInt(c.ID, 10))}
}

// ---- cameras

func (a *App) handleCameras(w http.ResponseWriter, r *http.Request, v View) {
	l, err := a.load()
	if err != nil {
		a.fail(w, err)
		return
	}
	v.Active, v.D = "cameras", l
	a.render(w, r, "cameras", v)
}

func (a *App) handleCameraSave(w http.ResponseWriter, r *http.Request, v View) {
	name, address := clip(r.FormValue("name"), 60), strings.TrimSpace(r.FormValue("url"))
	if id := formID(r, "id"); id.Valid { // an existing camera: an empty address keeps the one it has
		c, err := a.store.Camera(id.Int64)
		if err != nil {
			back(w, r, "/cameras", "err", "generic")
			return
		}
		if name == "" {
			back(w, r, "/cameras", "err", "name")
			return
		}
		if address != "" {
			if !validCameraURL(address) {
				back(w, r, "/cameras", "err", "cam_url")
				return
			}
			c.URL, c.RecorderID, c.Channel, c.Stream = address, sql.NullInt64{}, 0, "" // no longer follows its recorder
		} else if want := r.FormValue("stream"); c.RecorderID.Valid && (want == "main" || want == "sub") {
			// the other stream of the same channel, still following the recorder
			if rc, err := a.store.Recorder(c.RecorderID.Int64); err == nil && rc.Stream() != "" {
				if want == rc.Stream() {
					want = ""
				}
				c.Stream, c.URL = want, rc.URLFor(c.Channel, want)
			}
		}
		c.Name, c.Enabled = name, r.FormValue("enabled") != ""
		if err := a.store.SaveCamera(c); err != nil {
			a.fail(w, err)
			return
		}
		a.changed()
		back(w, r, "/cameras", "ok", "saved")
		return
	}
	if name == "" {
		back(w, r, "/cameras", "err", "name")
		return
	}
	// one camera, or several at once: {n} in the address stands for each number given
	numbers := []int{-1}
	if strings.Contains(address, "{n}") {
		var ok bool
		if numbers, ok = parseNumbers(r.FormValue("numbers")); !ok {
			back(w, r, "/cameras", "err", "cam_numbers")
			return
		}
	}
	if !validCameraURL(strings.ReplaceAll(address, "{n}", "1")) {
		back(w, r, "/cameras", "err", "cam_url")
		return
	}
	if n, err := a.store.CameraCount(); err != nil || n+len(numbers) > maxCameras {
		back(w, r, "/cameras", "err", "cam_limit")
		return
	}
	for _, n := range numbers {
		c := &Camera{Name: name, URL: address, Enabled: true}
		if n >= 0 {
			c.Name = clip(name+" "+strconv.Itoa(n), 60)
			c.URL = strings.ReplaceAll(address, "{n}", strconv.Itoa(n))
		}
		if err := a.store.SaveCamera(c); err != nil {
			a.fail(w, err)
			return
		}
	}
	a.changed()
	back(w, r, "/cameras", "ok", "saved")
}

func (a *App) handleCameraDelete(w http.ResponseWriter, r *http.Request, v View) {
	id := pathID(r)
	if err := a.store.DeleteCamera(id); err != nil {
		a.fail(w, err)
		return
	}
	// its cells in the walls become empty
	if contents, err := a.store.Contents(); err == nil {
		for _, c := range contents {
			if c.Type != "wall" {
				continue
			}
			cfg, hit := parseWall(c.Config), false
			for i, cam := range cfg.Cams {
				if cam == id {
					cfg.Cams[i], hit = 0, true
				}
			}
			if hit {
				raw, _ := json.Marshal(cfg)
				_ = a.store.SetContentConfig(c.ID, string(raw))
			}
		}
	}
	a.changed()
	back(w, r, "/cameras", "ok", "removed")
}

func serveJPEG(w http.ResponseWriter, data []byte) {
	if data == nil {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (a *App) handleCameraSnapshot(w http.ResponseWriter, r *http.Request, v View) {
	c, err := a.store.Camera(pathID(r))
	if err != nil || !c.Enabled {
		http.NotFound(w, r)
		return
	}
	serveJPEG(w, a.streams.Snapshot("c"+strconv.FormatInt(c.ID, 10), 640))
}

// ---- content pages of their own: playlist, camera wall, server-side browser, schedule

func (a *App) handleContentPage(w http.ResponseWriter, r *http.Request, v View) {
	c, err := a.store.Content(pathID(r))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch c.Type {
	case "playlist":
		a.handlePlaylist(w, r, v)
	case "wall", "browser":
		l, err := a.load()
		if err != nil {
			a.fail(w, err)
			return
		}
		l.Content = c
		if c.Type == "wall" {
			cfg := parseWall(c.Config)
			l.Wall = &cfg
		} else {
			cfg := parseBrowser(c.Config)
			l.Browser = &cfg
		}
		v.Active, v.D = "contents", l
		a.render(w, r, c.Type, v)
	case "audio":
		l, err := a.load()
		if err != nil {
			a.fail(w, err)
			return
		}
		if l.Items, err = a.store.Items(c.ID); err != nil {
			a.fail(w, err)
			return
		}
		cfg := parseAudio(c.Config)
		l.Content, l.Sound = c, &cfg
		v.Active, v.D = "contents", l
		a.render(w, r, "audio", v)
	case "schedule":
		l, err := a.load()
		if err != nil {
			a.fail(w, err)
			return
		}
		l.Content, l.Schedule = c, a.scheduleView(c, l.Contents)
		v.Active, v.D = "schedules", l
		a.render(w, r, "schedule", v)
	default:
		http.NotFound(w, r)
	}
}

// contentOf fetches the content of the wanted type that a request is about.
func (a *App) contentOf(w http.ResponseWriter, r *http.Request, typ string) (*Content, string, bool) {
	c, err := a.store.Content(pathID(r))
	if err != nil || c.Type != typ {
		http.NotFound(w, r)
		return nil, "", false
	}
	return c, "/contents/" + strconv.FormatInt(c.ID, 10), true
}

// fillWall puts the enabled cameras into the cells in the order of the camera list.
func fillWall(cfg *WallConfig, cams []Camera) {
	cfg.Cams = nil
	for _, c := range cams {
		if c.Enabled && len(cfg.Cams) < cfg.Grid*cfg.Grid {
			cfg.Cams = append(cfg.Cams, c.ID)
		}
	}
	cfg.normalize()
}

// newWall is the wall a new content starts as: all cameras, in the smallest grid that holds them.
func newWall(cams []Camera) string {
	n := 0
	for _, c := range cams {
		if c.Enabled {
			n++
		}
	}
	cfg := WallConfig{Grid: 2}
	for cfg.Grid < 4 && cfg.Grid*cfg.Grid < n {
		cfg.Grid++
	}
	fillWall(&cfg, cams)
	raw, _ := json.Marshal(cfg)
	return string(raw)
}

func (a *App) handleWallSave(w http.ResponseWriter, r *http.Request, v View) {
	c, self, ok := a.contentOf(w, r, "wall")
	if !ok {
		return
	}
	cams, err := a.store.Cameras()
	if err != nil {
		a.fail(w, err)
		return
	}
	known := map[int64]bool{}
	for _, cam := range cams {
		known[cam.ID] = true
	}
	cfg := WallConfig{}
	cfg.Grid, _ = strconv.Atoi(r.FormValue("grid"))
	cfg.FPS, _ = strconv.Atoi(r.FormValue("fps"))
	cfg.Kbps, _ = strconv.Atoi(r.FormValue("kbps"))
	for _, raw := range r.Form["cam"] {
		id, _ := strconv.ParseInt(raw, 10, 64)
		if !known[id] {
			id = 0
		}
		cfg.Cams = append(cfg.Cams, id)
	}
	cfg.normalize()
	if r.FormValue("fill") != "" {
		fillWall(&cfg, cams)
	}
	raw, _ := json.Marshal(cfg)
	if err := a.store.SetContentConfig(c.ID, string(raw)); err != nil {
		a.fail(w, err)
		return
	}
	a.changed()
	back(w, r, self, "ok", "saved")
}

func (a *App) handleBrowserSave(w http.ResponseWriter, r *http.Request, v View) {
	c, self, ok := a.contentOf(w, r, "browser")
	if !ok {
		return
	}
	fps, _ := strconv.Atoi(r.FormValue("fps"))
	raw, _ := json.Marshal(parseBrowser(`{"fps":` + strconv.Itoa(fps) + `}`))
	if err := a.store.SetContentConfig(c.ID, string(raw)); err != nil {
		a.fail(w, err)
		return
	}
	a.changed()
	back(w, r, self, "ok", "saved")
}

func (a *App) handleContentPreview(w http.ResponseWriter, r *http.Request, v View) {
	c, err := a.store.Content(pathID(r))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	id := strconv.FormatInt(c.ID, 10)
	switch c.Type {
	case "wall":
		if _, running := a.streams.Status().Walls[id]; !running {
			serveJPEG(w, nil)
			return
		}
		serveJPEG(w, a.streams.Snapshot("w"+id, 960))
	case "browser":
		serveJPEG(w, a.streams.BrowserShot(c.ID))
	default:
		http.NotFound(w, r)
	}
}

// handleBrowserInput passes a click, a key or typed text on to a server-side browser.
func (a *App) handleBrowserInput(w http.ResponseWriter, r *http.Request, v View) {
	c, _, ok := a.contentOf(w, r, "browser")
	if !ok {
		return
	}
	num := func(name string) int {
		n, _ := strconv.Atoi(r.FormValue(name))
		return n
	}
	in := BrowserInput{Type: r.FormValue("type"), X: num("x"), Y: num("y"), Button: num("button"), DY: num("dy"),
		Text: r.FormValue("text"), Key: r.FormValue("key"), URL: strings.TrimSpace(r.FormValue("url")),
		Ctrl: r.FormValue("ctrl") != "", Alt: r.FormValue("alt") != "", Shift: r.FormValue("shift") != ""}
	switch err := a.streams.Input(c.ID, in); err {
	case nil:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case errBadInput:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": v.T("err.br_input")})
	case errNoBrowser:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": v.T("br.state.off")})
	default:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": v.T("err.generic")})
	}
}

// handleStreamsJSON feeds the status badges of cameras, walls and browsers, already in the panel's language.
func (a *App) handleStreamsJSON(w http.ResponseWriter, r *http.Request, v View) {
	st := a.streams.Status()
	type line struct {
		State string `json:"state"`
		Text  string `json:"text"`
		URL   string `json:"url,omitempty"`
	}
	out := map[string]map[string]line{"cameras": {}, "walls": {}, "browsers": {}}
	for id, state := range st.Cameras {
		out["cameras"][id] = line{State: state, Text: v.T("cam.state." + state)}
	}
	for id, raw := range st.Walls {
		m := raw.(map[string]any)
		state := m["state"].(string)
		text := v.T("wall.state." + state)
		if state == "running" {
			text += " · " + strconv.FormatFloat(m["fps"].(float64), 'f', 0, 64) + " fps"
		}
		text += " · " + strconv.Itoa(m["live"].(int)) + " " + v.T("wall.cams")
		if n := m["missing"].(int); n > 0 {
			text += ", " + strconv.Itoa(n) + " " + v.T("wall.missing")
		}
		if note := m["note"].(string); note != "" && state != "running" {
			text += " · " + note
		}
		out["walls"][id] = line{State: state, Text: text}
	}
	for id, state := range st.Browsers {
		out["browsers"][id] = line{State: state, Text: v.T("br.state." + state), URL: st.Pages[id]}
	}
	writeJSON(w, http.StatusOK, map[string]any{"relay": st.Relay, "cameras": out["cameras"], "walls": out["walls"], "browsers": out["browsers"]})
}
