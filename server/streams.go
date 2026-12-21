package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Streams turns cameras and web pages into video a screen can play. It runs
// helper programs next to the server: a mediamtx relay that pulls each camera
// once and hands out the results, one ffmpeg per camera wall that tiles the
// cameras into a single picture, and (browsers.go) one browser per server-side
// browser content. A screen then decodes one stream, however many cameras it shows.
//
// Camera addresses, which may hold passwords, stay in the database and in the
// relay's memory: they are never written to a file or put on a command line.
type Streams struct {
	store *Store
	dir   string
	cfg   StreamConfig

	secret   []byte // signs the keys screens read streams with
	apiPass  string // this run's password for the relay's control API
	apiPort  int
	rtspPort int
	tools    map[string]string // helper name to its path; a missing helper is absent
	font     string
	client   *http.Client

	ctx    context.Context
	cancel context.CancelFunc
	done   sync.WaitGroup
	kick   chan struct{}
	shots  chan struct{} // limits snapshots taken at once

	mu       sync.Mutex
	relayUp  bool
	dropMoQ  bool
	applied  map[int64]camConf // cameras as the relay currently has them
	ready    map[string]bool   // relay paths that carry video right now
	flows    map[string]*flow  // how much each relay path has received, to tell video from an empty promise
	camNames map[int64]string
	needed   map[int64]bool // cameras a running wall wants
	specs    map[int64]wallSpec
	walls    map[int64]*wall
	bspecs   map[int64]browserSpec
	browsers map[int64]*browser
	snaps    map[string]snapshot
}

type StreamConfig struct {
	RTSPListen  string // where screens fetch walls and browsers from, like ":8554"
	RTSPPublic  string // rtsp://host:port screens are told to use; empty: the host they reach the server on
	HookURL     string // where the relay asks whether a connection is allowed
	MaxBrowsers int
}

const (
	activeWindow = 180 // seconds a screen may stay silent before its wall stops being built
	wallWidth    = 1920
	wallHeight   = 1080
	maxGrid      = 5
)

// WallConfig is what a camera wall content stores.
type WallConfig struct {
	Grid int     `json:"grid"`
	Cams []int64 `json:"cams"` // one camera id per cell, row by row; 0 leaves a cell empty
	FPS  int     `json:"fps"`
	Kbps int     `json:"kbps"`
}

func (c *WallConfig) normalize() {
	c.Grid = min(max(c.Grid, 1), maxGrid)
	if c.FPS < 5 || c.FPS > 30 {
		c.FPS = 20
	}
	if c.Kbps < 500 || c.Kbps > 12000 {
		c.Kbps = 3000
	}
	cells := c.Grid * c.Grid
	if len(c.Cams) > cells {
		c.Cams = c.Cams[:cells]
	}
	for len(c.Cams) < cells {
		c.Cams = append(c.Cams, 0)
	}
}

func parseWall(raw string) WallConfig {
	var c WallConfig
	_ = json.Unmarshal([]byte(raw), &c)
	c.normalize()
	return c
}

type camConf struct {
	URL      string
	OnDemand bool
}

type wallSpec struct {
	ID   int64
	Cfg  WallConfig
	Want []int64 // enabled cameras it shows, sorted, each once
	Sig  string
}

// wall is one running composer.
type wall struct {
	id      int64
	since   time.Time
	state   string // starting, running, restarting
	note    string
	fps     float64
	live    int
	missing int
}

type snapshot struct {
	at   time.Time
	data []byte
}

func NewStreams(store *Store, dataDir string, cfg StreamConfig) (*Streams, error) {
	s := &Streams{store: store, dir: filepath.Join(dataDir, "streams"), cfg: cfg, tools: map[string]string{},
		client: &http.Client{Timeout: 5 * time.Second}, kick: make(chan struct{}, 1), shots: make(chan struct{}, 3),
		applied: map[int64]camConf{}, ready: map[string]bool{}, flows: map[string]*flow{}, camNames: map[int64]string{}, needed: map[int64]bool{},
		specs: map[int64]wallSpec{}, walls: map[int64]*wall{}, bspecs: map[int64]browserSpec{},
		browsers: map[int64]*browser{}, snaps: map[string]snapshot{}}
	for _, sub := range []string{s.dir, filepath.Join(dataDir, "browsers")} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			return nil, err
		}
	}
	for _, name := range []string{"mediamtx", "ffmpeg", "Xvfb", "xdotool"} {
		if p, err := exec.LookPath(name); err == nil {
			s.tools[name] = p
		}
	}
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome-stable", "google-chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			s.tools["browser"] = p
			break
		}
	}
	for _, f := range []string{"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf", "/usr/share/fonts/dejavu/DejaVuSans.ttf",
		"/usr/share/fonts/TTF/DejaVuSans.ttf", "/usr/share/fonts/truetype/liberation/LiberationSans-Regular.ttf"} {
		if _, err := os.Stat(f); err == nil {
			s.font = f
			break
		}
	}
	_, port, err := net.SplitHostPort(cfg.RTSPListen)
	if err != nil {
		return nil, fmt.Errorf("rtsp address %q: %w", cfg.RTSPListen, err)
	}
	if s.rtspPort, err = strconv.Atoi(port); err != nil || s.rtspPort < 1 || s.rtspPort > 65535 {
		return nil, fmt.Errorf("rtsp address %q: bad port", cfg.RTSPListen)
	}
	secret, err := store.Secret("stream_secret", func() string { return randomHex(32) })
	if err != nil {
		return nil, err
	}
	s.secret, s.apiPass = []byte(secret), randomHex(16)
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s, nil
}

// WallsOK and BrowsersOK tell whether the helpers a feature needs are installed.
func (s *Streams) WallsOK() bool { return s.tools["mediamtx"] != "" && s.tools["ffmpeg"] != "" }
func (s *Streams) BrowsersOK() bool {
	return s.WallsOK() && s.tools["browser"] != "" && s.tools["Xvfb"] != "" && s.tools["xdotool"] != ""
}

// Missing lists the helper programs that are not installed.
func (s *Streams) Missing() (out []string) {
	for _, name := range []string{"mediamtx", "ffmpeg", "Xvfb", "xdotool"} {
		if s.tools[name] == "" {
			out = append(out, name)
		}
	}
	if s.tools["browser"] == "" {
		out = append(out, "chromium")
	}
	return
}

func (s *Streams) Start() {
	if !s.WallsOK() {
		log.Printf("streams: camera walls and server-side browsers are off (not installed: %s)", strings.Join(s.Missing(), ", "))
		return
	}
	l, err := net.Listen("tcp", "127.0.0.1:0") // a free port for the relay's control API
	if err != nil {
		log.Printf("streams: %v", err)
		return
	}
	s.apiPort = l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	if err := s.writeXauth(); err != nil {
		log.Printf("streams: %v", err)
		return
	}
	s.done.Add(2)
	go s.runRelay()
	go s.loop()
}

// Close stops every helper program and waits for them.
func (s *Streams) Close() {
	s.cancel()
	s.done.Wait()
}

// Kick makes the next reconcile happen now instead of at the next tick.
func (s *Streams) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *Streams) sleep(d time.Duration) bool {
	select {
	case <-s.ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func (s *Streams) local(path string) string {
	return "rtsp://127.0.0.1:" + strconv.Itoa(s.rtspPort) + "/" + path
}

// ---- helper processes

// tail keeps the end of what a helper printed, for the log and the panel.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 4096 {
		t.buf = t.buf[len(t.buf)-2048:]
	}
	t.mu.Unlock()
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// Last is the last line that says something.
func (t *tail) Last() string {
	lines := strings.Split(strings.TrimSpace(t.String()), "\n")
	return clip(lines[len(lines)-1], 200)
}

type proc struct {
	cmd  *exec.Cmd
	done chan struct{}
	out  *tail
	err  error
}

// startProc runs a helper. stdout is handed to the caller when asked for;
// everything else it prints is kept in out.
// startProc starts a helper program. Its descriptors from 3 on are the files in extra.
func startProc(env []string, wantStdout bool, extra []*os.File, name string, args ...string) (*proc, io.ReadCloser, error) {
	p := &proc{cmd: exec.Command(name, args...), done: make(chan struct{}), out: &tail{}}
	p.cmd.Env = env
	p.cmd.ExtraFiles = extra
	p.cmd.Stderr = p.out
	var stdout io.ReadCloser
	if wantStdout {
		var err error
		if stdout, err = p.cmd.StdoutPipe(); err != nil {
			return nil, nil, err
		}
	} else {
		p.cmd.Stdout = p.out
	}
	if err := p.cmd.Start(); err != nil {
		return nil, nil, err
	}
	go func() {
		p.err = p.cmd.Wait()
		close(p.done)
	}()
	return p, stdout, nil
}

func (p *proc) alive() bool {
	if p == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// stop asks the helper to end and kills it when it does not.
func (p *proc) stop(wait time.Duration) {
	if !p.alive() {
		return
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(wait):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

// ---- the relay

func (s *Streams) relayConfig() string {
	var b strings.Builder
	b.WriteString("# Written by Screenherd at every start; changes made here are lost.\n")
	b.WriteString("logLevel: warn\nreadTimeout: 15s\nwriteTimeout: 15s\nwriteQueueSize: 1024\n")
	fmt.Fprintf(&b, "api: yes\napiAddress: 127.0.0.1:%d\n", s.apiPort)
	fmt.Fprintf(&b, "rtsp: yes\nrtspTransports: [tcp]\nrtspAddress: %q\n", s.cfg.RTSPListen)
	b.WriteString("rtmp: no\nhls: no\nwebrtc: no\nsrt: no\n")
	s.mu.Lock()
	if !s.dropMoQ {
		b.WriteString("moq: no\n")
	}
	s.mu.Unlock()
	fmt.Fprintf(&b, "authMethod: http\nauthHTTPAddress: %q\nauthHTTPExclude: []\n", s.cfg.HookURL)
	b.WriteString("pathDefaults:\n  overridePublisher: yes\npaths:\n  \"~^[wb][0-9]+$\":\n    source: publisher\n")
	return b.String()
}

func (s *Streams) runRelay() {
	defer s.done.Done()
	conf := filepath.Join(s.dir, "mediamtx.yml")
	for s.ctx.Err() == nil {
		if err := os.WriteFile(conf, []byte(s.relayConfig()), 0o600); err != nil {
			log.Printf("streams: %v", err)
			s.sleep(10 * time.Second)
			continue
		}
		started := time.Now()
		p, _, err := startProc(os.Environ(), false, nil, s.tools["mediamtx"], conf)
		if err != nil {
			log.Printf("streams: relay: %v", err)
			s.sleep(10 * time.Second)
			continue
		}
		select {
		case <-p.done:
		case <-s.ctx.Done():
			p.stop(5 * time.Second)
			return
		}
		s.mu.Lock()
		s.relayUp, s.applied, s.ready, s.flows = false, map[int64]camConf{}, map[string]bool{}, map[string]*flow{}
		// a relay too old to know a setting names it and leaves at once: go on without that setting
		retry := !s.dropMoQ && time.Since(started) < 5*time.Second && strings.Contains(strings.ToLower(p.out.String()), "moq")
		if retry {
			s.dropMoQ = true
		}
		s.mu.Unlock()
		if retry {
			continue
		}
		log.Printf("streams: relay stopped (%v): %s", p.err, p.out.Last())
		s.sleep(3 * time.Second)
	}
}

// api calls the relay's control API.
func (s *Streams) api(method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(s.ctx, method, "http://127.0.0.1:"+strconv.Itoa(s.apiPort)+path, rd)
	if err != nil {
		return err
	}
	req.SetBasicAuth("screenherd", s.apiPass)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		return fmt.Errorf("relay answered %d to %s %s", res.StatusCode, method, strings.SplitN(path, "?", 2)[0])
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(out)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	return nil
}

var streamPath = regexp.MustCompile(`^[wb][0-9]+$`)

// key is what a screen must present to read one stream.
func (s *Streams) key(path string) string {
	m := hmac.New(sha256.New, s.secret)
	m.Write([]byte(path))
	return hex.EncodeToString(m.Sum(nil))[:32]
}

// PublicURL is the address a screen plays path at. The stream's key travels as
// the RTSP password, because players send credentials with every request while
// some of them (Media3 among them) drop a query string after the first one.
func (s *Streams) PublicURL(r *http.Request, path string) string {
	base := strings.TrimRight(s.cfg.RTSPPublic, "/")
	if base == "" {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		base = "rtsp://" + net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(s.rtspPort))
	}
	scheme, rest, ok := strings.Cut(base, "://")
	if !ok {
		scheme, rest = "rtsp", base
	}
	return scheme + "://screen:" + s.key(path) + "@" + rest + "/" + path
}

// handleAuth answers the relay's question whether a connection may go ahead.
// Programs on the server itself publish and read freely; a screen reads a wall
// or browser stream with that stream's key; nothing else gets in.
func (s *Streams) handleAuth(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IP       string `json:"ip"`
		Action   string `json:"action"`
		Path     string `json:"path"`
		Query    string `json:"query"`
		Password string `json:"password"`
	}
	// Only the relay asks, and it runs on this machine.
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err != nil || !net.ParseIP(host).IsLoopback() {
		http.NotFound(w, r)
		return
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in)
	ip := net.ParseIP(in.IP)
	here := ip != nil && ip.IsLoopback()
	ok := false
	switch in.Action {
	case "publish":
		ok = here
	case "read":
		if here {
			ok = true
		} else if streamPath.MatchString(in.Path) {
			// Without a password the answer is "not yet": the relay then asks the
			// player for its credentials and comes back with them.
			ok = subtle.ConstantTimeCompare([]byte(in.Password), []byte(s.key(in.Path))) == 1
		}
	case "api":
		ok = here && subtle.ConstantTimeCompare([]byte(in.Password), []byte(s.apiPass)) == 1
	}
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
	}
}

// ---- deciding what should run

func (s *Streams) loop() {
	defer s.done.Done()
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		}
		if err := s.reconcile(); err != nil {
			log.Printf("streams: %v", err)
			s.sleep(5 * time.Second)
		}
	}
}

func (s *Streams) reconcile() error {
	cams, err := s.store.Cameras()
	if err != nil {
		return err
	}
	contents, err := s.store.Contents()
	if err != nil {
		return err
	}
	use, err := s.store.ContentUse()
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	watched := func(id int64) bool {
		seen, ok := use[id]
		return ok && now-seen < activeWindow
	}
	enabled, names := map[int64]string{}, map[int64]string{}
	for _, c := range cams {
		names[c.ID] = c.Name
		if c.Enabled {
			enabled[c.ID] = c.URL
		}
	}
	specs, needed := map[int64]wallSpec{}, map[int64]bool{}
	bspecs := map[int64]browserSpec{}
	for _, c := range contents {
		switch c.Type {
		case "wall":
			if !watched(c.ID) {
				continue
			}
			sp := wallSpec{ID: c.ID, Cfg: parseWall(c.Config)}
			seen := map[int64]bool{}
			for _, id := range sp.Cfg.Cams {
				if _, ok := enabled[id]; ok && !seen[id] {
					seen[id], needed[id] = true, true
					sp.Want = append(sp.Want, id)
				}
			}
			sort.Slice(sp.Want, func(i, j int) bool { return sp.Want[i] < sp.Want[j] })
			sig, _ := json.Marshal([]any{sp.Cfg, sp.Want})
			sp.Sig = string(sig)
			specs[c.ID] = sp
		case "browser":
			if s.BrowsersOK() && len(bspecs) < s.cfg.MaxBrowsers {
				bspecs[c.ID] = browserSpec{ID: c.ID, URL: c.URL, FPS: parseBrowser(c.Config).FPS, Used: watched(c.ID)}
			}
		}
	}
	s.reconcileBrowsers(bspecs)

	var paths struct {
		Items []struct {
			Name          string `json:"name"`
			Ready         bool   `json:"ready"`
			BytesReceived int64  `json:"bytesReceived"`
		} `json:"items"`
	}
	if err := s.api("GET", "/v3/paths/list?itemsPerPage=1000", nil, &paths); err != nil {
		s.mu.Lock()
		s.relayUp, s.specs = false, map[int64]wallSpec{} // walls stop until the relay is back
		s.mu.Unlock()
		return nil
	}
	ready, listed, at := map[string]bool{}, map[string]bool{}, time.Now()
	s.mu.Lock()
	for _, it := range paths.Items {
		listed[it.Name] = true
		f := s.flows[it.Name]
		if f == nil {
			f = &flow{}
			s.flows[it.Name] = f
		}
		// what a wall or a browser publishes is there as soon as the relay says
		// so; a camera must also be seen to send
		if sending := f.step(it.BytesReceived, at); it.Ready && (sending || !strings.HasPrefix(it.Name, "c")) {
			ready[it.Name] = true
		}
	}
	for name := range s.flows {
		if !listed[name] {
			delete(s.flows, name)
		}
	}
	applied := make(map[int64]camConf, len(s.applied))
	for id, c := range s.applied {
		applied[id] = c
	}
	s.mu.Unlock()
	// cameras: every enabled one is known to the relay; those a wall needs are
	// pulled all the time, the others only while something looks at them.
	for id, u := range enabled {
		want := camConf{URL: u, OnDemand: !needed[id]}
		if have, ok := applied[id]; ok && have == want {
			continue
		}
		body := map[string]any{"source": u, "rtspTransport": "tcp", "sourceOnDemand": want.OnDemand, "sourceOnDemandCloseAfter": "20s"}
		name := "c" + strconv.FormatInt(id, 10)
		if err := s.api("POST", "/v3/config/paths/add/"+name, body, nil); err != nil {
			if err = s.api("PATCH", "/v3/config/paths/patch/"+name, body, nil); err != nil {
				log.Printf("streams: camera %d: %v", id, err)
				continue
			}
		}
		applied[id] = want
	}
	for id := range applied {
		if _, ok := enabled[id]; !ok {
			_ = s.api("DELETE", "/v3/config/paths/delete/c"+strconv.FormatInt(id, 10), nil, nil)
			delete(applied, id)
		}
	}
	s.mu.Lock()
	s.relayUp, s.applied, s.ready, s.camNames, s.needed, s.specs = true, applied, ready, names, needed, specs
	for id := range specs {
		if s.walls[id] == nil {
			w := &wall{id: id, since: time.Now(), state: "starting"}
			s.walls[id] = w
			s.done.Add(1)
			go s.runWall(w)
		}
	}
	for k, sn := range s.snaps {
		if time.Since(sn.at) > time.Minute {
			delete(s.snaps, k)
		}
	}
	s.mu.Unlock()
	return nil
}

// ---- camera walls

// flow tells a camera that sends video from one that only answers. A recorder
// goes on describing a channel whose camera is gone; the relay then calls the
// path ready although nothing arrives, and a composer given that input waits
// for a first picture that never comes and takes the whole wall down with it.
type flow struct {
	bytes int64
	grew  time.Time // when the count last went up
	since time.Time // when data began to arrive without a pause
}

const (
	flowGap    = 8 * time.Second         // silence after which a camera no longer counts as sending
	flowSettle = 1500 * time.Millisecond // how long data must keep arriving before it counts
)

// step takes the relay's byte count for a path and tells whether it is sending.
func (f *flow) step(bytes int64, now time.Time) bool {
	switch {
	case bytes > f.bytes:
		if f.grew.IsZero() || now.Sub(f.grew) > flowGap {
			f.since = now
		}
		f.bytes, f.grew = bytes, now
	case bytes < f.bytes: // the relay started counting again
		f.bytes = bytes
	}
	return !f.grew.IsZero() && now.Sub(f.grew) <= flowGap && f.grew.Sub(f.since) >= flowSettle
}

func (s *Streams) wallSpec(id int64) (wallSpec, map[int64]bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sp, ok := s.specs[id]
	live := map[int64]bool{}
	for _, c := range sp.Want {
		if s.ready["c"+strconv.FormatInt(c, 10)] {
			live[c] = true
		}
	}
	return sp, live, ok
}

func sameSet(a, b map[int64]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

var labelUnsafe = regexp.MustCompile(`[^A-Za-z0-9 ._-]+`)

// wallArgs builds the ffmpeg command line that tiles the cameras of a wall.
// Cameras without video get a dark cell with their name, so one dead camera
// does not take the wall down.
func (s *Streams) wallArgs(sp wallSpec, live map[int64]bool, names map[int64]string) []string {
	g, fps := sp.Cfg.Grid, sp.Cfg.FPS
	cw, ch := (wallWidth/g)/2*2, (wallHeight/g)/2*2
	cells := g * g
	args := []string{"-hide_banner", "-loglevel", "warning", "-nostdin", "-copyts", "-progress", "pipe:1", "-stats_period", "5"}
	label := func(i int) string {
		id := sp.Cfg.Cams[i]
		if id == 0 || s.font == "" {
			return ""
		}
		name := strings.TrimSpace(labelUnsafe.ReplaceAllString(names[id], " "))
		if name == "" {
			name = "Camera " + strconv.FormatInt(id, 10)
		}
		return fmt.Sprintf(",drawtext=fontfile=%s:text='%s - no signal':fontcolor=0x909090:fontsize=%d:x=(w-text_w)/2:y=(h-text_h)/2",
			s.font, name, max(12, ch/14))
	}
	var liveSlots, deadSlots []int
	for i := 0; i < cells; i++ {
		if id := sp.Cfg.Cams[i]; id != 0 && live[id] {
			liveSlots = append(liveSlots, i)
		} else {
			deadSlots = append(deadSlots, i)
		}
	}
	var filters []string
	if len(liveSlots) > 0 {
		// Live inputs are stamped with the server's clock, so the cameras stay
		// aligned. Empty cells are copies of the first live camera painted over:
		// a separate colour source starts its clock at zero and stalls the mix.
		for _, i := range liveSlots {
			args = append(args, "-thread_queue_size", "64", "-rtsp_transport", "tcp", "-timeout", "10000000",
				"-analyzeduration", "400000", "-probesize", "400000", "-fflags", "+genpts+nobuffer", "-flags", "low_delay",
				"-use_wallclock_as_timestamps", "1", "-threads", "1",
				"-i", s.local("c"+strconv.FormatInt(sp.Cfg.Cams[i], 10))+"?wall="+strconv.FormatInt(sp.ID, 10))
		}
		for n, i := range liveSlots {
			chain := fmt.Sprintf("[%d:v]fps=%d,scale=%d:%d:flags=fast_bilinear,setsar=1", n, fps, cw, ch)
			if n == 0 && len(deadSlots) > 0 {
				chain += fmt.Sprintf(",split=%d[v%d]", len(deadSlots)+1, i)
				for _, d := range deadSlots {
					chain += fmt.Sprintf("[ph%d]", d)
				}
			} else {
				chain += fmt.Sprintf("[v%d]", i)
			}
			filters = append(filters, chain)
		}
		for _, d := range deadSlots {
			filters = append(filters, fmt.Sprintf("[ph%d]drawbox=x=0:y=0:w=iw:h=ih:color=0x181818:t=fill%s[v%d]", d, label(d), d))
		}
	} else {
		for i := 0; i < cells; i++ {
			args = append(args, "-re", "-f", "lavfi", "-i", fmt.Sprintf("color=c=0x181818:s=%dx%d:r=%d", cw, ch, fps))
			filters = append(filters, fmt.Sprintf("[%d:v]setsar=1%s[v%d]", i, label(i), i))
		}
	}
	if cells == 1 {
		filters = append(filters, "[v0]format=yuv420p[out]")
	} else {
		var in, layout []string
		for i := 0; i < cells; i++ {
			in = append(in, fmt.Sprintf("[v%d]", i))
			layout = append(layout, fmt.Sprintf("%d_%d", (i%g)*cw, (i/g)*ch))
		}
		filters = append(filters, fmt.Sprintf("%sxstack=inputs=%d:layout=%s:fill=black,format=yuv420p[out]",
			strings.Join(in, ""), cells, strings.Join(layout, "|")))
	}
	k := sp.Cfg.Kbps
	return append(args, "-filter_complex", strings.Join(filters, ";"), "-map", "[out]", "-an",
		"-c:v", "libx264", "-preset", "veryfast", "-tune", "zerolatency", "-profile:v", "high",
		"-x264-params", oneSlice, "-threads", "4",
		"-g", strconv.Itoa(fps*2), "-keyint_min", strconv.Itoa(fps*2), "-sc_threshold", "0",
		"-b:v", fmt.Sprintf("%dk", k), "-maxrate", fmt.Sprintf("%dk", k*12/10), "-bufsize", fmt.Sprintf("%dk", k),
		"-f", "rtsp", "-rtsp_transport", "tcp", s.local("w"+strconv.FormatInt(sp.ID, 10)))
}

// oneSlice keeps every picture in a single slice. The zerolatency tuning cuts a
// picture into one slice per thread, and a slice of a flat area (the white foot
// of a web page, a row of empty cells) is so small that it travels bundled with
// others. Android's Media3 does not recognise a key frame that ends in such a
// bundle, and then waits for a key frame for ever.
const oneSlice = "sliced-threads=0"

func (s *Streams) setWall(w *wall, state, note string, live, missing int) {
	s.mu.Lock()
	w.state, w.note, w.live, w.missing = state, note, live, missing
	if state != "running" {
		w.fps = 0
	}
	s.mu.Unlock()
}

// runWall keeps one wall's composer going for as long as a screen shows it,
// starting it again when the wall is edited, a camera comes or goes, or the
// picture stops moving.
func (s *Streams) runWall(w *wall) {
	defer s.done.Done()
	defer func() {
		s.mu.Lock()
		delete(s.walls, w.id)
		s.mu.Unlock()
	}()
	first := true
	for s.ctx.Err() == nil {
		sp, live, ok := s.wallSpec(w.id)
		if !ok {
			return
		}
		// cameras that were only just asked for get a moment to connect
		if first && len(live) < len(sp.Want) && time.Since(w.since) < 12*time.Second {
			s.setWall(w, "starting", "", len(live), len(sp.Want)-len(live))
			if !s.sleep(time.Second) {
				return
			}
			continue
		}
		first = false
		s.mu.Lock()
		names := s.camNames
		s.mu.Unlock()
		p, stdout, err := startProc(os.Environ(), true, nil, s.tools["ffmpeg"], s.wallArgs(sp, live, names)...)
		if err != nil {
			s.setWall(w, "restarting", err.Error(), 0, len(sp.Want))
			if !s.sleep(10 * time.Second) {
				return
			}
			continue
		}
		s.setWall(w, "starting", "", len(live), len(sp.Want)-len(live))
		var pmu sync.Mutex
		lastFrame, lastMove := int64(-1), time.Now()
		prevFrame, prevAt := int64(0), time.Now() // for the frame rate between two reports
		go func() {                               // ffmpeg reports its progress as key=value lines
			buf := make([]byte, 0, 4096)
			chunk := make([]byte, 2048)
			for {
				n, err := stdout.Read(chunk)
				buf = append(buf, chunk[:n]...)
				for {
					i := bytes.IndexByte(buf, '\n')
					if i < 0 {
						break
					}
					line := strings.TrimSpace(string(buf[:i]))
					buf = buf[i+1:]
					if v, ok := strings.CutPrefix(line, "frame="); ok {
						if f, e := strconv.ParseInt(strings.TrimSpace(v), 10, 64); e == nil {
							pmu.Lock()
							if f != lastFrame {
								lastFrame, lastMove = f, time.Now()
							}
							pmu.Unlock()
							if dt := time.Since(prevAt).Seconds(); dt > 1 {
								s.mu.Lock()
								w.fps = float64(f-prevFrame) / dt
								s.mu.Unlock()
								prevFrame, prevAt = f, time.Now()
							}
						}
					}
				}
				if err != nil {
					return
				}
			}
		}()
		started, lastCheck := time.Now(), time.Now()
		var diffSince time.Time
		sent, stalls := map[int64]int64{}, map[int64]int{}
		reason, gone := "", false
	watch:
		for {
			select {
			case <-p.done:
				break watch
			case <-s.ctx.Done():
				p.stop(8 * time.Second)
				return
			case <-time.After(time.Second):
			}
			sp2, live2, ok := s.wallSpec(w.id)
			if !ok {
				gone = true
				break
			}
			if sp2.Sig != sp.Sig {
				reason = "the wall was changed"
				break
			}
			pmu.Lock()
			frames, idle := lastFrame, time.Since(lastMove)
			pmu.Unlock()
			if frames > 0 {
				s.setWall(w, "running", "", len(live), len(sp.Want)-len(live))
			}
			if idle > 30*time.Second && time.Since(started) > 45*time.Second {
				reason = "the picture stopped moving"
				break
			}
			if sameSet(live, live2) {
				diffSince = time.Time{}
			} else if diffSince.IsZero() {
				diffSince = time.Now()
			} else if time.Since(diffSince) > 20*time.Second { // a camera that only blinked is left alone
				reason = "a camera came or went"
				break
			}
			if time.Since(lastCheck) > 10*time.Second && time.Since(started) > 40*time.Second {
				lastCheck = time.Now()
				// ffmpeg can go on producing frames while one input silently
				// stopped; the relay knows how much each input really received
				if now, ok := s.wallInputs(w.id); ok {
					stuck := false
					for c := range live {
						if b, has := now[c]; has && b != sent[c] {
							stalls[c] = 0
						} else if stalls[c]++; stalls[c] >= 3 {
							stuck = true
						}
					}
					sent = now
					if stuck {
						reason = "a camera stopped sending"
						break watch
					}
				}
			}
		}
		if p.alive() {
			p.stop(8 * time.Second)
		} else if reason == "" && !gone {
			// It also ends by itself when its cameras are released because no
			// screen shows the wall any more: that is not worth a line.
			if _, _, wanted := s.wallSpec(w.id); wanted {
				reason = "ffmpeg stopped"
				log.Printf("streams: wall %d: ffmpeg stopped (%v): %s", w.id, p.err, p.out.Last())
			}
		}
		_ = stdout.Close()
		if gone {
			return
		}
		s.setWall(w, "restarting", reason, len(live), len(sp.Want)-len(live))
		wait := 2 * time.Second
		if time.Since(started) < 10*time.Second {
			wait = 6 * time.Second // do not spin when it cannot start at all
		}
		if !s.sleep(wait) {
			return
		}
	}
}

// wallInputs returns how many bytes the relay has sent to each camera input of a wall.
func (s *Streams) wallInputs(id int64) (map[int64]int64, bool) {
	var list struct {
		Items []struct {
			State     string `json:"state"`
			Path      string `json:"path"`
			Query     string `json:"query"`
			BytesSent int64  `json:"bytesSent"`
		} `json:"items"`
	}
	if err := s.api("GET", "/v3/rtspsessions/list?itemsPerPage=1000", nil, &list); err != nil {
		return nil, false
	}
	out, tag := map[int64]int64{}, "wall="+strconv.FormatInt(id, 10)
	for _, it := range list.Items {
		if it.State != "read" || it.Query != tag {
			continue
		}
		if n, err := strconv.ParseInt(strings.TrimPrefix(it.Path, "c"), 10, 64); err == nil {
			out[n] += it.BytesSent
		}
	}
	return out, true
}

// ---- pictures for the panel

// Snapshot returns one JPEG frame of a relay path, or nil.
func (s *Streams) Snapshot(path string, width int) []byte {
	if !s.WallsOK() {
		return nil
	}
	return s.Grab(path+"@"+strconv.Itoa(width), s.local(path), width, 4*time.Second, 10*time.Second)
}

// Grab takes one picture from a stream address. A picture taken under the same
// key less than keep ago is returned again; wait is how long it may queue
// behind other pictures being taken.
func (s *Streams) Grab(key, src string, width int, keep, wait time.Duration) []byte {
	if s.tools["ffmpeg"] == "" {
		return nil
	}
	s.mu.Lock()
	hit, ok := s.snaps[key]
	s.mu.Unlock()
	if ok && time.Since(hit.at) < keep {
		return hit.data
	}
	select {
	case s.shots <- struct{}{}:
		defer func() { <-s.shots }()
	case <-time.After(wait):
		return nil
	}
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, s.tools["ffmpeg"], "-nostdin", "-hide_banner", "-loglevel", "error",
		"-rtsp_transport", "tcp", "-timeout", "8000000", "-i", src, "-frames:v", "1",
		"-vf", "scale="+strconv.Itoa(width)+":-2", "-q:v", "5", "-f", "mjpeg", "pipe:1").Output()
	if err != nil || len(out) < 3 || out[0] != 0xFF || out[1] != 0xD8 {
		return nil
	}
	s.mu.Lock()
	s.snaps[key] = snapshot{time.Now(), out}
	s.mu.Unlock()
	return out
}

// Status is what the panel shows about cameras, walls and browsers.
type StreamStatus struct {
	Relay    bool              `json:"relay"`
	Cameras  map[string]string `json:"cameras"`  // id to live, standby or lost
	Walls    map[string]any    `json:"walls"`    // id to its state
	Browsers map[string]string `json:"browsers"` // id to its state
	Pages    map[string]string `json:"pages"`    // id of a browser to the address it shows
}

func (s *Streams) Status() StreamStatus {
	st := StreamStatus{Cameras: map[string]string{}, Walls: map[string]any{}, Browsers: map[string]string{}, Pages: map[string]string{}}
	s.mu.Lock()
	defer s.mu.Unlock()
	st.Relay = s.relayUp
	for id := range s.applied {
		state := "standby"
		if s.ready["c"+strconv.FormatInt(id, 10)] {
			state = "live"
		} else if s.needed[id] {
			state = "lost"
		}
		st.Cameras[strconv.FormatInt(id, 10)] = state
	}
	for id, w := range s.walls {
		st.Walls[strconv.FormatInt(id, 10)] = map[string]any{"state": w.state, "note": w.note,
			"fps": w.fps, "live": w.live, "missing": w.missing}
	}
	for id, b := range s.browsers {
		st.Browsers[strconv.FormatInt(id, 10)] = b.state
		st.Pages[strconv.FormatInt(id, 10)] = b.page
	}
	return st
}
