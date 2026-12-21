package main

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Recorders: an NVR, DVR or IP camera is entered once (address, RTSP port,
// account, stream path), the server asks it which channels carry video, and the
// administrator only names the cameras that were found.

const (
	maxRecorders   = 32
	hikvisionSub   = "/Streaming/Channels/{n}02"
	defaultChanSet = "1-32"
)

// PathFor is the stream path of channel n.
func (rc Recorder) PathFor(n int) string {
	return strings.ReplaceAll(rc.Path, "{n}", strconv.Itoa(n))
}

// Address is where the recorder listens for RTSP.
func (rc Recorder) Address() string { return net.JoinHostPort(rc.Host, strconv.Itoa(rc.Port)) }

// Many says whether the path names a channel, so the device can have several.
func (rc Recorder) Many() bool { return strings.Contains(rc.Path, "{n}") }

// URL is the full address of channel n, with the account in it.
func (rc Recorder) URL(n int) string { return rc.URLFor(n, "") }

// URLFor is the address of channel n on the stream asked for: "main", "sub",
// or "" for the one the recorder's path names. A path that follows no pattern
// the server knows has only the stream it names.
func (rc Recorder) URLFor(n int, stream string) string {
	u := "rtsp://"
	if rc.Username != "" {
		u += url.UserPassword(rc.Username, rc.Password).String() + "@"
	}
	return u + rc.Address() + strings.ReplaceAll(withStream(rc.Path, stream), "{n}", strconv.Itoa(n))
}

// Stream tells which stream the recorder's path names: "main", "sub", or ""
// when the server cannot tell, and so cannot offer the other one.
func (rc Recorder) Stream() string { return streamOf(rc.Path) }

// Most recorders offer every camera twice: the main stream in full resolution
// and a small sub stream. Two ways of naming them cover most devices.
var (
	hikStream   = regexp.MustCompile(`(?i)(/Streaming/Channels/(?:\{n\}|[0-9]+))0([12])$`) // Hikvision and its kin: …/{n}01, …/{n}02
	dahuaStream = regexp.MustCompile(`(?i)([?&]subtype=)([01])($|&)`)                      // Dahua and its kin: subtype=0, subtype=1
)

func streamOf(path string) string {
	if m := hikStream.FindStringSubmatch(path); m != nil {
		if m[2] == "1" {
			return "main"
		}
		return "sub"
	}
	if m := dahuaStream.FindStringSubmatch(path); m != nil {
		if m[2] == "0" {
			return "main"
		}
		return "sub"
	}
	return ""
}

// withStream is the path with the other stream in it; unchanged when the
// stream asked for is not "main" or "sub", or the path follows no known pattern.
func withStream(path, stream string) string {
	if stream != "main" && stream != "sub" {
		return path
	}
	hik, dahua := "2", "1"
	if stream == "main" {
		hik, dahua = "1", "0"
	}
	if hikStream.MatchString(path) {
		return hikStream.ReplaceAllString(path, "${1}0"+hik)
	}
	return dahuaStream.ReplaceAllString(path, "${1}"+dahua+"${3}")
}

var (
	hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	hostPort = regexp.MustCompile(`^(.+):([0-9]{1,5})$`)
)

func printable(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// readRecorder takes the connection form into rc and returns the translation key of what is wrong, if anything.
func readRecorder(r *http.Request, rc *Recorder) string {
	rc.Name = clip(r.FormValue("name"), 60)
	if rc.Name == "" {
		return "name"
	}
	// people paste what they have: rtsp://192.168.1.10:554/ is taken apart for them
	host, port := strings.TrimSpace(r.FormValue("host")), strings.TrimSpace(r.FormValue("port"))
	host = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(host, "rtsp://"), "RTSP://"), "/")
	if m := hostPort.FindStringSubmatch(host); m != nil && strings.Count(host, ":") == 1 {
		host = m[1]
		if port == "" || port == "554" {
			port = m[2]
		}
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if !hostName.MatchString(host) && net.ParseIP(host) == nil {
		return "rec_host"
	}
	if port == "" {
		port = "554"
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return "rec_port"
	}
	rc.Host, rc.Port = host, p

	user, pass := strings.TrimSpace(r.FormValue("username")), r.FormValue("password")
	if len(user) > 64 || len(pass) > 128 || !printable(user) || !printable(pass) || strings.ContainsAny(user, ": \"") {
		return "rec_user"
	}
	switch {
	case user == "":
		rc.Username, rc.Password = "", ""
	case pass != "" || user != rc.Username:
		rc.Username, rc.Password = user, pass
	} // otherwise the same user with an empty field: the password is kept

	path := strings.TrimSpace(r.FormValue("path"))
	if path == "" {
		path = hikvisionSub
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if strings.HasSuffix(strings.ToLower(path), "/streaming/channels/") {
		path += "{n}02" // only the prefix was given: the channel and its sub stream
	}
	if len(path) > 200 || !printable(path) || strings.ContainsAny(path, " \"'\\<>") {
		return "rec_path"
	}
	rc.Path = path

	rc.Channels = clip(r.FormValue("channels"), 100)
	if rc.Channels == "" {
		rc.Channels = defaultChanSet
	}
	if _, ok := parseNumbers(rc.Channels); !ok {
		return "cam_numbers"
	}
	if !validCameraURL(rc.URL(1)) {
		return "rec_user"
	}
	return ""
}

// scanResult is what the last look at a recorder found. It is kept in memory only.
type scanResult struct {
	At       time.Time
	Channels []Channel
	Err      string // translation key
}

func (a *App) scanOf(id int64) *scanResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.scans[id]
}

// scan asks the recorder for its channels and remembers the answer.
func (a *App) scan(rc *Recorder) {
	a.scanRun.Lock() // one device at a time
	defer a.scanRun.Unlock()
	numbers := []int{1}
	if rc.Many() {
		numbers, _ = parseNumbers(rc.Channels)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res := &scanResult{At: time.Now()}
	found, err := probeChannels(ctx, rc, numbers)
	var op *net.OpError
	switch {
	case errors.Is(err, errRTSPAuth):
		res.Err = "err.rec_auth"
	case errors.Is(err, errRTSPNeedAuth):
		res.Err = "err.rec_need_auth"
	case errors.Is(err, errRTSPProtocol):
		res.Err = "err.rec_not_rtsp"
	case err != nil && errors.As(err, &op):
		res.Err = "err.rec_unreachable"
	case err != nil || len(found) == 0:
		res.Err = "err.rec_nothing"
	default:
		res.Channels = found
	}
	a.mu.Lock()
	if a.scans == nil {
		a.scans = map[int64]*scanResult{}
	}
	a.scans[rc.ID] = res
	a.mu.Unlock()
}

func recorderLink(id int64) string { return "/recorders/" + strconv.FormatInt(id, 10) }

// handleRecorderSave stores the connection and looks for cameras straight away.
func (a *App) handleRecorderSave(w http.ResponseWriter, r *http.Request, v View) {
	rc, from := &Recorder{}, "/cameras"
	if id := formID(r, "id"); id.Valid {
		var err error
		if rc, err = a.store.Recorder(id.Int64); err != nil {
			back(w, r, "/cameras", "err", "generic")
			return
		}
		from = recorderLink(rc.ID)
	} else if all, err := a.store.Recorders(); err != nil || len(all) >= maxRecorders {
		back(w, r, "/cameras", "err", "rec_limit")
		return
	}
	if key := readRecorder(r, rc); key != "" {
		back(w, r, from, "err", key)
		return
	}
	if err := a.store.SaveRecorder(rc); err != nil {
		a.fail(w, err)
		return
	}
	a.changed() // its cameras may have a new address
	a.scan(rc)
	http.Redirect(w, r, recorderLink(rc.ID), http.StatusSeeOther)
}

// channelRow is one camera found on a recorder, as the page lists it.
type channelRow struct {
	Channel
	Name  string // what it will be called
	Added string // the name of the camera it already is, if it was added before
}

type recorderPage struct {
	*lists
	Recorder *Recorder
	Rows     []channelRow
	Scanned  bool
	ScanErr  string
	New      int   // rows that are not cameras yet
	Stamp    int64 // of the scan, so pictures are not taken from the browser's cache
}

func (a *App) handleRecorderPage(w http.ResponseWriter, r *http.Request, v View) {
	rc, err := a.store.Recorder(pathID(r))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	l, err := a.load()
	if err != nil {
		a.fail(w, err)
		return
	}
	page := &recorderPage{lists: l, Recorder: rc}
	if res := a.scanOf(rc.ID); res != nil {
		page.Scanned, page.ScanErr, page.Stamp = true, res.Err, res.At.Unix()
		added := map[int]string{}
		for _, c := range l.Cameras {
			if c.RecorderID.Valid && c.RecorderID.Int64 == rc.ID {
				added[c.Channel] = c.Name
			}
		}
		for _, ch := range res.Channels {
			row := channelRow{Channel: ch, Name: clip(rc.Name+" "+strconv.Itoa(ch.N), 60), Added: added[ch.N]}
			if !rc.Many() {
				row.Name = rc.Name
			}
			if row.Added == "" {
				page.New++
			}
			page.Rows = append(page.Rows, row)
		}
	}
	v.Active, v.D = "cameras", page
	a.render(w, r, "recorder", v)
}

// handleRecorderCameras turns the ticked channels into cameras with the names given.
func (a *App) handleRecorderCameras(w http.ResponseWriter, r *http.Request, v View) {
	rc, err := a.store.Recorder(pathID(r))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	res := a.scanOf(rc.ID)
	if res == nil {
		back(w, r, recorderLink(rc.ID), "err", "generic")
		return
	}
	found := map[int]bool{}
	for _, ch := range res.Channels {
		found[ch.N] = true
	}
	cams, err := a.store.Cameras()
	if err != nil {
		a.fail(w, err)
		return
	}
	for _, c := range cams {
		if c.RecorderID.Valid && c.RecorderID.Int64 == rc.ID {
			delete(found, c.Channel) // already a camera
		}
	}
	var add []*Camera
	for _, raw := range r.Form["ch"] {
		n, err := strconv.Atoi(raw)
		if err != nil || !found[n] {
			continue
		}
		delete(found, n)
		name := clip(r.FormValue("name_"+raw), 60)
		if name == "" {
			name = clip(rc.Name+" "+raw, 60)
		}
		add = append(add, &Camera{Name: name, URL: rc.URL(n), Enabled: true, RecorderID: sql.NullInt64{Int64: rc.ID, Valid: true}, Channel: n})
	}
	if len(add) == 0 {
		back(w, r, recorderLink(rc.ID), "err", "rec_none_selected")
		return
	}
	if len(cams)+len(add) > maxCameras {
		back(w, r, recorderLink(rc.ID), "err", "cam_limit")
		return
	}
	for _, c := range add {
		if err := a.store.SaveCamera(c); err != nil {
			a.fail(w, err)
			return
		}
	}
	a.changed()
	back(w, r, "/cameras", "ok", "saved")
}

func (a *App) handleRecorderDelete(w http.ResponseWriter, r *http.Request, v View) {
	id := pathID(r)
	if err := a.store.DeleteRecorder(id); err != nil {
		a.fail(w, err)
		return
	}
	a.mu.Lock()
	delete(a.scans, id)
	a.mu.Unlock()
	back(w, r, "/cameras", "ok", "removed")
}

// handleRecorderPicture is one picture of a channel that was found, for naming it.
func (a *App) handleRecorderPicture(w http.ResponseWriter, r *http.Request, v View) {
	rc, err := a.store.Recorder(pathID(r))
	n, nerr := strconv.Atoi(r.PathValue("n"))
	res := (*scanResult)(nil)
	if err == nil {
		res = a.scanOf(rc.ID)
	}
	if err != nil || nerr != nil || res == nil {
		http.NotFound(w, r)
		return
	}
	for _, ch := range res.Channels {
		if ch.N == n {
			key := "rec" + strconv.FormatInt(rc.ID, 10) + "/" + strconv.Itoa(n) + "/" + strconv.FormatInt(res.At.Unix(), 10)
			serveJPEG(w, a.streams.Grab(key, rc.URL(n), 320, 50*time.Second, 45*time.Second))
			return
		}
	}
	http.NotFound(w, r)
}
