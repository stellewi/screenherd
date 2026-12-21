package main

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	sessionCookie = "sf_session"
	sessionTTL    = 14 * 24 * time.Hour
	maxPhotoBytes = 5 << 20
)

// View is what every template gets.
type View struct {
	Lang   string
	User   string
	CSRF   string
	Active string
	Notice string // translation key of a success message
	Err    string // translation key of an error message
	D      any

	Update      *UpdateInfo // a newer version, shown at the bottom of the menu
	Downloads   []Download  // players to download, on the dashboard
	ReleasesURL string
}

func (v View) T(key string) string { return translate(v.Lang, key) }

// Ago turns a number of seconds into "42 s ago" in the panel language.
func (v View) Ago(sec int64) string {
	switch {
	case sec < 0:
		return v.T("dev.never")
	case sec < 90:
		return strconv.FormatInt(sec, 10) + " " + v.T("dev.sec_ago")
	case sec < 5400:
		return strconv.FormatInt(sec/60, 10) + " " + v.T("dev.min_ago")
	case sec < 172800:
		return strconv.FormatInt(sec/3600, 10) + " " + v.T("dev.hours_ago")
	}
	return strconv.FormatInt(sec/86400, 10) + " " + v.T("dev.days_ago")
}

// Status is the one-line description under a screen's online badge.
func (v View) Status(d deviceRow) string {
	if !d.Online {
		return v.T("dev.seen") + " " + v.Ago(d.SeenAgo)
	}
	s := d.State
	if s != "" {
		s = v.T("state." + s)
	}
	if d.Detail != "" {
		if s != "" {
			s += " · "
		}
		s += d.Detail
	}
	return s
}

// Size writes a number of bytes the way people read it.
func (v View) Size(n int64) string {
	switch {
	case n >= 1<<30:
		return strconv.FormatFloat(float64(n)/(1<<30), 'f', 2, 64) + " GB"
	case n >= 1<<20:
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MB"
	case n >= 1<<10:
		return strconv.FormatInt(n>>10, 10) + " kB"
	}
	return strconv.FormatInt(n, 10) + " B"
}

// Length writes a duration in milliseconds as m:ss, or nothing when unknown.
func (v View) Length(ms int64) string {
	if ms <= 0 {
		return ""
	}
	sec := (ms + 500) / 1000
	s := strconv.FormatInt(sec%60, 10)
	if len(s) < 2 {
		s = "0" + s
	}
	return strconv.FormatInt(sec/60, 10) + ":" + s
}

func (v View) Date(ts int64) string {
	if ts == 0 {
		return "—"
	}
	return time.Unix(ts, 0).Format("2006-01-02 15:04")
}

func (a *App) render(w http.ResponseWriter, r *http.Request, page string, v View) {
	if v.Lang == "" {
		v.Lang = langOf(r)
	}
	if n := r.URL.Query().Get("ok"); n != "" && v.Notice == "" {
		v.Notice = "ok." + n
	}
	if e := r.URL.Query().Get("err"); e != "" && v.Err == "" {
		v.Err = "err." + e
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := a.pages[page].Execute(w, v); err != nil {
		log.Printf("render %s: %v", page, err)
	}
}

// admin wraps a handler that needs a signed-in administrator. POSTs must carry
// the session's CSRF token.
func (a *App) admin(h func(http.ResponseWriter, *http.Request, View)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n, _ := a.store.UserCount(); n == 0 {
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		user, csrf, ok := a.sessionOf(r)
		if !ok {
			a.needLogin(w, r)
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, maxPhotoBytes+(1<<20))
			var got string
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					http.Error(w, "upload too large or malformed", http.StatusBadRequest)
					return
				}
			}
			got = r.FormValue("csrf")
			if subtle.ConstantTimeCompare([]byte(got), []byte(csrf)) != 1 {
				http.Error(w, "invalid or missing CSRF token; reload the page and try again", http.StatusForbidden)
				return
			}
		}
		h(w, r, View{Lang: langOf(r), User: user, CSRF: csrf, Update: a.updater.Available()})
	})
}

// sessionOf returns the signed-in administrator and the session's CSRF token.
func (a *App) sessionOf(r *http.Request) (user, csrf string, ok bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return "", "", false
	}
	user, csrf, err = a.store.Session(hashToken(c.Value))
	return user, csrf, err == nil
}

func (a *App) needLogin(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *App) startSession(w http.ResponseWriter, r *http.Request, userID int64) error {
	token := randomHex(32)
	if err := a.store.CreateSession(hashToken(token), userID, randomHex(16), sessionTTL); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil, MaxAge: int(sessionTTL.Seconds())})
	return nil
}

var usernameRE = regexp.MustCompile(`^[a-zA-Z0-9._-]{3,32}$`)

// handleSetup creates the first administrator. It only works while there are no users.
func (a *App) handleSetup(w http.ResponseWriter, r *http.Request) {
	if n, _ := a.store.UserCount(); n > 0 {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	v := View{}
	if r.Method == http.MethodPost {
		user, pass := strings.TrimSpace(r.FormValue("username")), r.FormValue("password")
		switch {
		case !usernameRE.MatchString(user):
			v.Err = "err.username"
		case checkPassword(pass, r.FormValue("password2")) != "":
			v.Err = checkPassword(pass, r.FormValue("password2"))
		default:
			hash, err := hashPassword(pass)
			if err == nil {
				err = a.store.CreateUser(user, hash)
			}
			if err != nil {
				v.Err = "err.generic"
				break
			}
			id, _, _ := a.store.UserByName(user)
			_ = a.startSession(w, r, id)
			log.Printf("first administrator %q created from %s", user, clientIP(r))
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
	}
	a.render(w, r, "setup", v)
}

func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	if n, _ := a.store.UserCount(); n == 0 {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	v := View{}
	if r.Method == http.MethodPost {
		ip := clientIP(r)
		if a.count(a.logins, ip, 15*time.Minute) >= 10 {
			v.Err = "err.too_many_logins"
		} else {
			id, hash, err := a.store.UserByName(strings.TrimSpace(r.FormValue("username")))
			if err != nil { // keep timing similar whether or not the user exists
				hash = "$2a$10$7EqJtq98hPqEX7fNZaFWoOhi5BX7QGLQQuZbFv1G7mK0bXvA9W0XG"
			}
			if bcrypt.CompareHashAndPassword([]byte(hash), []byte(r.FormValue("password"))) == nil && err == nil {
				_ = a.startSession(w, r, id)
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
			a.allow(a.logins, ip, 1000, 15*time.Minute)
			v.Err = "err.login"
		}
	}
	a.render(w, r, "login", v)
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request, v View) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		a.store.DeleteSession(hashToken(c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *App) handleLang(w http.ResponseWriter, r *http.Request) {
	if l := r.PathValue("lang"); l == "en" || l == "id" {
		http.SetCookie(w, &http.Cookie{Name: "sf_lang", Value: l, Path: "/", MaxAge: 365 * 86400, SameSite: http.SameSiteLaxMode})
	}
	back := "/"
	if u, err := url.Parse(r.Referer()); err == nil && u.Path != "" && strings.HasPrefix(u.Path, "/") && !strings.HasPrefix(u.Path, "//") {
		back = u.Path
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// ---- view models

type deviceRow struct {
	*Device
	Online      bool
	SeenAgo     int64
	GroupName   string
	ContentName string // what it actually shows
	Inherited   bool   // content comes from the group
	AudioName   string // what it actually plays besides
	AudioGroup  bool   // audio comes from the group
	AudioSched  bool   // audio or volume come from the schedule it shows
	Loudness    int    // its volume or its group's; -1 where nobody set one
	OldPlayer   bool   // its player is too old to play audio or set the volume
}

type lists struct {
	Devices    []deviceRow
	Pending    []deviceRow
	Blocked    []deviceRow // turned away for good; listed so that it can be undone
	Groups     []Group
	Contents   []Content
	Device     *deviceRow
	Online     int
	Media      []Media
	MediaBytes int64
	MaxUpload  int64         // bytes one upload may have
	Counts     map[int64]int // playlist id to its number of visual entries
	Content    *Content      // the playlist, wall or browser being edited
	Items      []Item        // a playlist's entries
	Cameras    []Camera
	Recorders  []Recorder     // NVRs and IP cameras whose channels the server can look up
	NewRec     *Recorder      // what the form for a new one starts with
	Wall       *WallConfig    // the wall being edited
	Browser    *BrowserConfig // the browser being worked
	Schedule   *scheduleView  // the schedule being edited
	Schedules  []schedRow     // the list of schedules
	Sound      *AudioConfig   // the audio being edited
	WallsOK    bool           // the helpers for camera walls are installed
	BrowsersOK bool           // and those for server-side browsers
	Missing    string         // helper programs that are not installed
	MaxGrid    int
}

// Visual and Audio split the edited playlist's entries; OfKind filters the library.
func (l *lists) Visual() []Item { return l.itemsOf("visual") }
func (l *lists) Audio() []Item  { return l.itemsOf("audio") }

func (l *lists) itemsOf(role string) (out []Item) {
	for _, it := range l.Items {
		if it.Role == role {
			out = append(out, it)
		}
	}
	return
}

func (l *lists) Screenable() (out []Media) {
	for _, m := range l.Media {
		if m.Kind != "audio" {
			out = append(out, m)
		}
	}
	return
}

func (l *lists) Music() (out []Media) {
	for _, m := range l.Media {
		if m.Kind == "audio" {
			out = append(out, m)
		}
	}
	return
}

// RecName is the name of the recorder a camera was found on.
func (l *lists) RecName(id sql.NullInt64) string {
	for _, rc := range l.Recorders {
		if id.Valid && rc.ID == id.Int64 {
			return rc.Name
		}
	}
	return ""
}

// StreamOf tells which stream of its recorder a camera is taken from, "main" or
// "sub"; empty where there is no choice to offer.
func (l *lists) StreamOf(c Camera) string {
	if !c.RecorderID.Valid {
		return ""
	}
	for _, rc := range l.Recorders {
		if rc.ID == c.RecorderID.Int64 {
			if rc.Stream() == "" || c.Stream == "" {
				return rc.Stream()
			}
			return c.Stream
		}
	}
	return ""
}

// RecCams counts the cameras that were found on a recorder.
func (l *lists) RecCams(id int64) (n int) {
	for _, c := range l.Cameras {
		if c.RecorderID.Valid && c.RecorderID.Int64 == id {
			n++
		}
	}
	return
}

func (a *App) load() (*lists, error) {
	devs, err := a.store.Devices()
	if err != nil {
		return nil, err
	}
	groups, err := a.store.Groups()
	if err != nil {
		return nil, err
	}
	contents, err := a.store.Contents()
	if err != nil {
		return nil, err
	}
	gname, gcontent, cname := map[int64]string{}, map[int64]sql.NullInt64{}, map[int64]string{}
	gsound := map[int64]Group{}
	for _, g := range groups {
		gname[g.ID], gcontent[g.ID], gsound[g.ID] = g.Name, g.ContentID, g
	}
	for _, c := range contents {
		cname[c.ID] = c.Name
	}
	media, err := a.store.MediaList()
	if err != nil {
		return nil, err
	}
	counts, err := a.store.ItemCounts()
	if err != nil {
		return nil, err
	}
	cams, err := a.store.Cameras()
	if err != nil {
		return nil, err
	}
	recs, err := a.store.Recorders()
	if err != nil {
		return nil, err
	}
	l := &lists{Groups: groups, Contents: contents, Media: media, Counts: counts, MaxUpload: a.maxUpload, Cameras: cams,
		Recorders: recs, NewRec: &Recorder{Port: 554, Path: hikvisionSub, Channels: defaultChanSet},
		WallsOK: a.streams.WallsOK(), BrowsersOK: a.streams.BrowsersOK(), Missing: strings.Join(a.streams.Missing(), ", "),
		MaxGrid: maxGrid}
	for _, m := range media {
		l.MediaBytes += m.Size
	}
	sched, asound := map[int64]string{}, map[int64]string{} // schedules' settings, and the audio contents by name
	for _, c := range contents {
		switch c.Type {
		case "schedule":
			sched[c.ID] = c.Config
		case "audio":
			asound[c.ID] = c.Name
		}
	}
	for _, d := range devs {
		row := deviceRow{Device: d, SeenAgo: ago(d.LastSeen)}
		row.Online = row.SeenAgo >= 0 && row.SeenAgo <= onlineWindow
		if d.GroupID.Valid {
			row.GroupName = gname[d.GroupID.Int64]
		}
		if d.ContentID.Valid {
			row.ContentName = cname[d.ContentID.Int64]
		} else if d.GroupID.Valid && gcontent[d.GroupID.Int64].Valid {
			row.ContentName, row.Inherited = cname[gcontent[d.GroupID.Int64].Int64], true
		}
		row.Loudness = d.Volume
		if d.AudioID.Valid {
			row.AudioName = cname[d.AudioID.Int64]
		} else if g, ok := gsound[d.GroupID.Int64]; ok && d.GroupID.Valid && g.AudioID.Valid {
			row.AudioName, row.AudioGroup = cname[g.AudioID.Int64], true
		}
		if g, ok := gsound[d.GroupID.Int64]; ok && d.GroupID.Valid && row.Loudness < 0 {
			row.Loudness = g.Volume
		}
		shown := d.ContentID
		if !shown.Valid && d.GroupID.Valid {
			shown = gcontent[d.GroupID.Int64]
		}
		if raw, ok := sched[shown.Int64]; ok && shown.Valid {
			audio, level := parseSchedule(raw).SoundAt(time.Now())
			if level >= 0 {
				row.Loudness, row.AudioSched = level, true
			}
			if audio == silence {
				row.AudioName, row.AudioGroup, row.AudioSched = "", false, true
			} else if name, ok := asound[audio]; ok {
				row.AudioName, row.AudioGroup, row.AudioSched = name, false, true
			}
		}
		row.OldPlayer = (row.AudioName != "" || row.Loudness >= 0) && !hasSound(d.HW["app_version"])
		switch d.Status {
		case "pending":
			l.Pending = append(l.Pending, row)
			continue
		case "blocked":
			l.Blocked = append(l.Blocked, row)
			continue
		case "rejected": // gone as far as the panel is concerned
			continue
		}
		if row.Online {
			l.Online++
		}
		l.Devices = append(l.Devices, row)
	}
	return l, nil
}

func (a *App) fail(w http.ResponseWriter, err error) {
	log.Printf("error: %v", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func formID(r *http.Request, name string) sql.NullInt64 {
	id, err := strconv.ParseInt(r.FormValue(name), 10, 64)
	return sql.NullInt64{Int64: id, Valid: err == nil && id > 0}
}

func back(w http.ResponseWriter, r *http.Request, to, kind, key string) {
	http.Redirect(w, r, to+"?"+kind+"="+key, http.StatusSeeOther)
}

// ---- pages

func (a *App) handleDashboard(w http.ResponseWriter, r *http.Request, v View) {
	l, err := a.load()
	if err != nil {
		a.fail(w, err)
		return
	}
	v.Active, v.D = "dashboard", l
	v.Downloads, v.ReleasesURL = a.updater.Downloads(), releasesPage
	a.render(w, r, "dashboard", v)
}

func (a *App) handleDevices(w http.ResponseWriter, r *http.Request, v View) {
	l, err := a.load()
	if err != nil {
		a.fail(w, err)
		return
	}
	v.Active, v.D = "devices", l
	a.render(w, r, "devices", v)
}

func (a *App) handleDevicesJSON(w http.ResponseWriter, r *http.Request, v View) {
	l, err := a.load()
	if err != nil {
		a.fail(w, err)
		return
	}
	type item struct {
		ID     int64  `json:"id"`
		Online bool   `json:"online"`
		Badge  string `json:"badge"`
		Info   string `json:"info"`
	}
	out := struct {
		Devices []item `json:"devices"`
		Pending int    `json:"pending"`
	}{Devices: []item{}, Pending: len(l.Pending)}
	for _, d := range l.Devices {
		badge := v.T("dev.offline")
		if d.Online {
			badge = v.T("dev.online")
		}
		out.Devices = append(out.Devices, item{d.ID, d.Online, badge, v.Status(d)})
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *App) handleDevice(w http.ResponseWriter, r *http.Request, v View) {
	l, err := a.load()
	if err != nil {
		a.fail(w, err)
		return
	}
	id := pathID(r)
	for i := range l.Devices {
		if l.Devices[i].ID == id {
			l.Device = &l.Devices[i]
		}
	}
	if l.Device == nil {
		http.NotFound(w, r)
		return
	}
	v.Active, v.D = "devices", l
	a.render(w, r, "device", v)
}

func (a *App) handleAdopt(w http.ResponseWriter, r *http.Request, v View) {
	d, err := a.store.Device(pathID(r))
	if err != nil || d.Status != "pending" {
		back(w, r, "/devices", "err", "gone")
		return
	}
	name := clip(r.FormValue("name"), 60)
	if name == "" {
		back(w, r, "/devices", "err", "name")
		return
	}
	code := normalizeCode(r.FormValue("code"))
	if subtle.ConstantTimeCompare([]byte(code), []byte(d.PairingCode)) != 1 {
		a.store.WrongCode(d.ID, newPairingCode())
		a.changed() // the screen shows a new code if it was replaced
		back(w, r, "/devices", "err", "code")
		return
	}
	if err := a.store.Adopt(d.ID, name, clip(r.FormValue("location"), 120), formID(r, "group_id")); err != nil {
		a.fail(w, err)
		return
	}
	log.Printf("device %s adopted as %q by %s", d.UID, name, v.User)
	a.changed()
	http.Redirect(w, r, "/devices/"+strconv.FormatInt(d.ID, 10)+"?ok=adopted", http.StatusSeeOther)
}

func (a *App) handleDeviceSave(w http.ResponseWriter, r *http.Request, v View) {
	d, err := a.store.Device(pathID(r))
	if err != nil || d.Status != "adopted" {
		http.NotFound(w, r)
		return
	}
	self := "/devices/" + strconv.FormatInt(d.ID, 10)
	if name := clip(r.FormValue("name"), 60); name != "" {
		d.Name = name
	}
	d.Location = clip(r.FormValue("location"), 120)
	d.Notes = clip(r.FormValue("notes"), 1000)
	d.GroupID, d.ContentID = formID(r, "group_id"), a.visualID(r, "content_id")
	d.AudioID, d.Volume = a.audioID(r, "audio_id"), formVolume(r, "volume")
	oldPhoto := d.Photo
	if r.FormValue("remove_photo") == "1" {
		d.Photo = ""
	}
	if f, _, err := r.FormFile("photo"); err == nil {
		defer f.Close()
		name, err := a.savePhoto(f, d.ID)
		if err != nil {
			back(w, r, self, "err", "photo")
			return
		}
		d.Photo = name
	}
	if err := a.store.UpdateDevice(d); err != nil {
		a.fail(w, err)
		return
	}
	if oldPhoto != "" && oldPhoto != d.Photo {
		_ = os.Remove(filepath.Join(a.dataDir, "uploads", oldPhoto))
	}
	a.changed()
	back(w, r, self, "ok", "saved")
}

// savePhoto stores an uploaded JPEG, PNG or WebP image, judged by its content.
func (a *App) savePhoto(f io.Reader, deviceID int64) (string, error) {
	data, err := io.ReadAll(io.LimitReader(f, maxPhotoBytes+1))
	if err != nil || len(data) > maxPhotoBytes {
		return "", errors.New("photo too large")
	}
	ext := map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp"}[http.DetectContentType(data)]
	if ext == "" {
		return "", errors.New("not a supported image")
	}
	name := "device-" + strconv.FormatInt(deviceID, 10) + "-" + randomHex(6) + ext
	return name, os.WriteFile(filepath.Join(a.dataDir, "uploads", name), data, 0o640)
}

var uploadRE = regexp.MustCompile(`^device-\d+-[0-9a-f]{12}\.(jpg|png|webp)$`)

func (a *App) handleUpload(w http.ResponseWriter, r *http.Request, v View) {
	name := r.PathValue("file")
	if !uploadRE.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, filepath.Join(a.dataDir, "uploads", name))
}

// handleTurnAway rejects or blocks a screen that waits for adoption. Removing
// it would not do: its player would register again and wait once more.
func (a *App) handleTurnAway(status string) func(http.ResponseWriter, *http.Request, View) {
	return func(w http.ResponseWriter, r *http.Request, v View) {
		d, err := a.store.Device(pathID(r))
		if err != nil || d.Status != "pending" {
			back(w, r, "/devices", "err", "gone")
			return
		}
		if err := a.store.TurnAway(d.ID, status); err != nil {
			a.fail(w, err)
			return
		}
		log.Printf("device %s %s by %s", d.UID, status, v.User)
		a.changed()
		back(w, r, "/devices", "ok", status)
	}
}

func (a *App) handleDeviceDelete(w http.ResponseWriter, r *http.Request, v View) {
	d, err := a.store.Device(pathID(r))
	if err != nil {
		back(w, r, "/devices", "err", "gone")
		return
	}
	if err := a.store.DeleteDevice(d.ID); err != nil {
		a.fail(w, err)
		return
	}
	if d.Photo != "" {
		_ = os.Remove(filepath.Join(a.dataDir, "uploads", d.Photo))
	}
	log.Printf("device %s (%q) removed by %s", d.UID, d.Name, v.User)
	a.changed()
	if d.Status == "blocked" {
		back(w, r, "/devices", "ok", "unblocked")
		return
	}
	back(w, r, "/devices", "ok", "removed")
}

func (a *App) handleGroups(w http.ResponseWriter, r *http.Request, v View) {
	l, err := a.load()
	if err != nil {
		a.fail(w, err)
		return
	}
	v.Active, v.D = "groups", l
	a.render(w, r, "groups", v)
}

func (a *App) handleGroupSave(w http.ResponseWriter, r *http.Request, v View) {
	g := &Group{ID: formID(r, "id").Int64, Name: clip(r.FormValue("name"), 60),
		Description: clip(r.FormValue("description"), 200), ContentID: a.visualID(r, "content_id"),
		AudioID: a.audioID(r, "audio_id"), Volume: formVolume(r, "volume")}
	if g.Name == "" {
		back(w, r, "/groups", "err", "name")
		return
	}
	if err := a.store.SaveGroup(g); err != nil {
		back(w, r, "/groups", "err", "duplicate")
		return
	}
	a.changed()
	back(w, r, "/groups", "ok", "saved")
}

func (a *App) handleGroupDelete(w http.ResponseWriter, r *http.Request, v View) {
	if err := a.store.DeleteGroup(pathID(r)); err != nil {
		a.fail(w, err)
		return
	}
	a.changed()
	back(w, r, "/groups", "ok", "removed")
}

func (a *App) handleContents(w http.ResponseWriter, r *http.Request, v View) {
	l, err := a.load()
	if err != nil {
		a.fail(w, err)
		return
	}
	v.Active, v.D = "contents", l
	a.render(w, r, "contents", v)
}

// validContentURL checks the address for a content type; see docs/protocol.md.
func validContentURL(typ, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	switch typ {
	case "stream":
		return u.Scheme == "rtsp" || u.Scheme == "rtsps" || u.Scheme == "http" || u.Scheme == "https"
	case "web":
		return u.Scheme == "http" || u.Scheme == "https"
	}
	return false
}

// ownPage tells whether a content type is edited on a page of its own. Such
// content keeps its type: what it holds would mean nothing to another one.
func ownPage(typ string) bool {
	return typ == "playlist" || typ == "wall" || typ == "browser" || typ == "schedule" || typ == "audio"
}

// contentList is the page a change to content returns to: the list of
// schedules when it was made there, the list of all content otherwise.
func contentList(r *http.Request) string {
	if r.FormValue("list") == "schedules" {
		return "/schedules"
	}
	return "/contents"
}

func (a *App) handleContentSave(w http.ResponseWriter, r *http.Request, v View) {
	c := &Content{ID: formID(r, "id").Int64, Name: clip(r.FormValue("name"), 60), Type: r.FormValue("type"),
		URL: clip(r.FormValue("url"), 500)}
	isNew := c.ID == 0
	switch {
	case c.Name == "":
		back(w, r, contentList(r), "err", "name")
		return
	case c.Type == "blank" || c.Type == "playlist" || c.Type == "wall" || c.Type == "schedule" || c.Type == "audio":
		c.URL = ""
	case c.Type == "browser":
		if !validContentURL("web", c.URL) {
			back(w, r, contentList(r), "err", "url")
			return
		}
	case !validContentURL(c.Type, c.URL):
		back(w, r, contentList(r), "err", "url")
		return
	}
	if !isNew {
		old, err := a.store.Content(c.ID)
		if err != nil || (ownPage(old.Type) || ownPage(c.Type)) && old.Type != c.Type {
			back(w, r, contentList(r), "err", "generic")
			return
		}
		if c.Type == "audio" {
			c.URL = old.URL // its stream address is set on its own page
		}
	} else {
		switch c.Type {
		case "wall":
			if !a.streams.WallsOK() {
				back(w, r, contentList(r), "err", "no_helpers")
				return
			}
			cams, err := a.store.Cameras()
			if err != nil {
				a.fail(w, err)
				return
			}
			c.Config = newWall(cams)
		case "browser":
			if !a.streams.BrowsersOK() {
				back(w, r, contentList(r), "err", "no_helpers")
				return
			}
			all, err := a.store.Contents()
			if err != nil {
				a.fail(w, err)
				return
			}
			n := 0
			for _, other := range all {
				if other.Type == "browser" {
					n++
				}
			}
			if n >= a.streams.cfg.MaxBrowsers {
				back(w, r, contentList(r), "err", "browser_limit")
				return
			}
			c.Config = `{"fps":10}`
		case "schedule":
			c.Config = newSchedule(clip(r.FormValue("tz"), 64))
		}
	}
	if err := a.store.SaveContent(c); err != nil {
		a.fail(w, err)
		return
	}
	a.changed()
	if isNew && ownPage(c.Type) { // straight to its page, to fill it or sign in
		back(w, r, "/contents/"+strconv.FormatInt(c.ID, 10), "ok", "saved")
		return
	}
	back(w, r, contentList(r), "ok", "saved")
}

func (a *App) handleContentDelete(w http.ResponseWriter, r *http.Request, v View) {
	if err := a.store.DeleteContent(pathID(r)); err != nil {
		a.fail(w, err)
		return
	}
	a.changed()
	back(w, r, contentList(r), "ok", "removed")
}
