package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// A server-side browser is a web page opened on the server instead of on the
// screen. An administrator works it from the panel (signs in, picks a view) and
// the screens get its picture as a stream. The session lives in a profile on
// the server, so a sign-in survives restarts and no screen ever holds a password.

const (
	browserWidth  = 1920
	browserHeight = 1080
)

// BrowserConfig is what a browser content stores besides its start address.
type BrowserConfig struct {
	FPS int `json:"fps"`
}

func parseBrowser(raw string) BrowserConfig {
	var c BrowserConfig
	_ = json.Unmarshal([]byte(raw), &c)
	if c.FPS < 2 || c.FPS > 15 {
		c.FPS = 10
	}
	return c
}

type browserSpec struct {
	ID   int64
	URL  string
	FPS  int
	Used bool // a screen shows it right now
}

// browser is one running server-side browser.
type browser struct {
	id    int64
	state string // starting, ready, streaming
	page  string // the address it shows now
	shot  snapshot
	disp  atomic.Int32         // its X display number, -1 while it has none
	ctl   atomic.Pointer[pipe] // the running browser's control channel
}

func (b *browser) display() string { return ":" + strconv.Itoa(int(b.disp.Load())) }

// env is the environment of a program that draws on or reads the browser's display.
func (s *Streams) env(b *browser) []string {
	return append(os.Environ(), "DISPLAY="+b.display(), "XAUTHORITY="+s.xauth(),
		"HOME="+filepath.Join(filepath.Dir(s.dir), "browsers"), "LC_ALL=C.UTF-8")
}

func (s *Streams) xauth() string { return filepath.Join(s.dir, "xauth") }

// writeXauth makes the cookie that opens the virtual displays. Without one any
// account on the server could watch a signed-in browser and type into it.
func (s *Streams) writeXauth() error {
	cookie := make([]byte, 16)
	if _, err := rand.Read(cookie); err != nil {
		return err
	}
	field := func(b []byte) []byte { return append(binary.BigEndian.AppendUint16(nil, uint16(len(b))), b...) }
	entry := binary.BigEndian.AppendUint16(nil, 0xFFFF) // any host, any display
	for _, f := range [][]byte{nil, nil, []byte("MIT-MAGIC-COOKIE-1"), cookie} {
		entry = append(entry, field(f)...)
	}
	return os.WriteFile(s.xauth(), entry, 0o600)
}

// startDisplay starts a virtual display on the first free number and returns that number.
func (s *Streams) startDisplay() (*proc, int, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, 0, err
	}
	defer r.Close()
	p, _, err := startProc(os.Environ(), false, []*os.File{w}, s.tools["Xvfb"], "-displayfd", "3", "-auth", s.xauth(),
		"-screen", "0", fmt.Sprintf("%dx%dx24", browserWidth, browserHeight), "-nolisten", "tcp")
	_ = w.Close()
	if err != nil {
		return nil, 0, err
	}
	_ = r.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, _ := bufio.NewReader(r).ReadString('\n')
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		p.stop(2 * time.Second)
		return nil, 0, fmt.Errorf("the virtual display did not start: %s", p.out.Last())
	}
	return p, n, nil
}

// pipe is the browser's control channel: its DevTools protocol over two pipes
// that only this process holds, instead of a local port any account could use.
type pipe struct {
	mu   sync.Mutex
	to   *os.File
	from *os.File
	in   *bufio.Reader
	id   int
}

func (c *pipe) close() {
	if c != nil {
		_ = c.to.Close()
		_ = c.from.Close()
	}
}

// call sends one command and waits for its answer.
func (c *pipe) call(method string, params map[string]any, out any) error {
	if c == nil {
		return errNoBrowser
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.id++
	if params == nil {
		params = map[string]any{}
	}
	msg, err := json.Marshal(map[string]any{"id": c.id, "method": method, "params": params})
	if err != nil {
		return err
	}
	_ = c.to.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.to.Write(append(msg, 0)); err != nil {
		return err
	}
	_ = c.from.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		raw, err := c.in.ReadBytes(0)
		if err != nil {
			return err
		}
		var answer struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw[:len(raw)-1], &answer) != nil || answer.ID != c.id {
			continue // an event, or an answer nobody waits for any more
		}
		if answer.Error != nil {
			return errors.New(answer.Error.Message)
		}
		if out != nil {
			return json.Unmarshal(answer.Result, out)
		}
		return nil
	}
}

type browserTab struct {
	ID   string `json:"targetId"`
	Type string `json:"type"`
	URL  string `json:"url"`
}

func (c *pipe) pages() ([]browserTab, error) {
	var out struct {
		Tabs []browserTab `json:"targetInfos"`
	}
	if err := c.call("Target.getTargets", nil, &out); err != nil {
		return nil, err
	}
	pages := out.Tabs[:0]
	for _, t := range out.Tabs {
		if t.Type == "page" {
			pages = append(pages, t)
		}
	}
	return pages, nil
}

// navigate opens address in a new tab and closes the other pages.
func (c *pipe) navigate(address string) error {
	before, err := c.pages()
	if err != nil {
		return err
	}
	if err := c.call("Target.createTarget", map[string]any{"url": address}, nil); err != nil {
		return err
	}
	for _, t := range before {
		_ = c.call("Target.closeTarget", map[string]any{"targetId": t.ID}, nil)
	}
	return nil
}

// reconcileBrowsers starts a worker for every browser content and lets the
// others end; profiles of browsers that no longer exist are removed.
func (s *Streams) reconcileBrowsers(specs map[int64]browserSpec) {
	s.mu.Lock()
	s.bspecs = specs
	for id := range specs {
		if s.browsers[id] != nil {
			continue
		}
		b := &browser{id: id, state: "starting"}
		b.disp.Store(-1)
		s.browsers[id] = b
		s.done.Add(1)
		go s.runBrowser(b)
	}
	running := make(map[int64]bool, len(s.browsers))
	for id := range s.browsers {
		running[id] = true
	}
	s.mu.Unlock()
	root := filepath.Join(filepath.Dir(s.dir), "browsers")
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		id, err := strconv.ParseInt(e.Name(), 10, 64)
		if err != nil || !e.IsDir() {
			continue
		}
		if _, wanted := specs[id]; !wanted && !running[id] {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}

func (s *Streams) browserSpec(id int64) (browserSpec, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sp, ok := s.bspecs[id]
	return sp, ok
}

func (s *Streams) setBrowser(b *browser, state string) {
	s.mu.Lock()
	b.state = state
	s.mu.Unlock()
}

// markCleanExit keeps the browser from offering to restore pages after it was stopped the hard way.
func markCleanExit(profile string) {
	file := filepath.Join(profile, "Default", "Preferences")
	raw, err := os.ReadFile(file)
	if err != nil {
		return
	}
	var prefs map[string]any
	if json.Unmarshal(raw, &prefs) != nil {
		return
	}
	p, _ := prefs["profile"].(map[string]any)
	if p == nil {
		p = map[string]any{}
		prefs["profile"] = p
	}
	p["exit_type"], p["exited_cleanly"] = "Normal", true
	if out, err := json.Marshal(prefs); err == nil {
		_ = os.WriteFile(file, out, 0o600)
	}
}

// runBrowser keeps a virtual display and a browser on it alive for as long as
// the content exists, and broadcasts the display while a screen shows it.
func (s *Streams) runBrowser(b *browser) {
	defer s.done.Done()
	profile := filepath.Join(filepath.Dir(s.dir), "browsers", strconv.FormatInt(b.id, 10))
	_ = os.MkdirAll(profile, 0o700)
	var xv, chrome, cast *proc
	defer func() {
		cast.stop(6 * time.Second)
		chrome.stop(10 * time.Second)
		b.ctl.Swap(nil).close()
		xv.stop(4 * time.Second)
		s.mu.Lock()
		delete(s.browsers, b.id)
		s.mu.Unlock()
	}()
	var home string
	var chromeStart time.Time
	check, castFPS := false, 0
	for s.ctx.Err() == nil {
		sp, ok := s.browserSpec(b.id)
		if !ok {
			return
		}
		switch {
		case !xv.alive():
			cast.stop(6 * time.Second)
			chrome.stop(10 * time.Second)
			cast, chrome = nil, nil
			b.ctl.Swap(nil).close()
			b.disp.Store(-1)
			var n int
			var err error
			if xv, n, err = s.startDisplay(); err != nil {
				log.Printf("streams: browser %d: %v", b.id, err)
				s.sleep(10 * time.Second)
				continue
			}
			b.disp.Store(int32(n))
			s.setBrowser(b, "starting")
			continue
		case !chrome.alive():
			if chrome != nil {
				log.Printf("streams: browser %d ended (%v), starting it again", b.id, chrome.err)
				if time.Since(chromeStart) < 20*time.Second {
					s.sleep(10 * time.Second)
				}
			}
			markCleanExit(profile)
			for _, lock := range []string{"SingletonLock", "SingletonSocket", "SingletonCookie"} {
				_ = os.Remove(filepath.Join(profile, lock))
			}
			// A profile that was used before reopens its last pages, so a
			// session that only lives in memory cookies is not thrown away.
			// The start address is only opened in a new profile.
			_, err := os.Stat(filepath.Join(profile, "Default"))
			fresh := err != nil
			args := []string{"--kiosk", "--no-first-run", "--no-default-browser-check", "--disable-infobars",
				"--password-store=basic", "--hide-crash-restore-bubble", "--disable-session-crashed-bubble",
				"--disable-features=Translate,MediaRouter", "--autoplay-policy=no-user-gesture-required",
				"--window-position=0,0", fmt.Sprintf("--window-size=%d,%d", browserWidth, browserHeight),
				"--user-data-dir=" + profile, "--remote-debugging-pipe"}
			if fresh {
				args = append(args, sp.URL)
			} else {
				args = append(args, "--restore-last-session")
			}
			// The browser reads commands on its descriptor 3 and answers on 4.
			b.ctl.Swap(nil).close()
			cmdR, cmdW, err1 := os.Pipe()
			ansR, ansW, err2 := os.Pipe()
			if err1 != nil || err2 != nil {
				log.Printf("streams: browser %d: no pipes: %v %v", b.id, err1, err2)
				s.sleep(10 * time.Second)
				continue
			}
			chrome, _, err = startProc(s.env(b), false, []*os.File{cmdR, ansW}, s.tools["browser"], args...)
			_, _ = cmdR.Close(), ansW.Close()
			if err != nil {
				_, _ = cmdW.Close(), ansR.Close()
				log.Printf("streams: browser %d: %v", b.id, err)
				s.sleep(10 * time.Second)
				continue
			}
			b.ctl.Store(&pipe{to: cmdW, from: ansR, in: bufio.NewReaderSize(ansR, 64<<10)})
			chromeStart, home, check = time.Now(), sp.URL, true
			s.setBrowser(b, "starting")
			s.sleep(3 * time.Second)
			continue
		}
		ctl := b.ctl.Load()
		pages, perr := ctl.pages()
		if perr == nil {
			at := ""
			for _, t := range pages {
				if strings.HasPrefix(t.URL, "http") {
					at = t.URL
				}
			}
			s.mu.Lock()
			b.page = at
			s.mu.Unlock()
			if check && time.Since(chromeStart) > 8*time.Second {
				check = false
				if at == "" { // nothing came back from the last session
					_ = ctl.navigate(sp.URL)
				}
			}
		}
		if sp.URL != home {
			if err := ctl.navigate(sp.URL); err == nil {
				home = sp.URL
			}
		}
		switch {
		case sp.Used && s.relayReady() && (!cast.alive() || castFPS != sp.FPS):
			cast.stop(6 * time.Second)
			fps := strconv.Itoa(sp.FPS)
			var err error
			cast, _, err = startProc(s.env(b), false, nil, s.tools["ffmpeg"], "-nostdin", "-hide_banner", "-loglevel", "error",
				"-f", "x11grab", "-framerate", fps, "-draw_mouse", "0",
				"-video_size", fmt.Sprintf("%dx%d", browserWidth, browserHeight), "-i", b.display(),
				"-c:v", "libx264", "-preset", "veryfast", "-tune", "zerolatency", "-pix_fmt", "yuv420p",
				"-x264-params", oneSlice, "-threads", "2",
				"-g", strconv.Itoa(sp.FPS*2), "-keyint_min", strconv.Itoa(sp.FPS*2), "-sc_threshold", "0",
				"-crf", "23", "-maxrate", "4000k", "-bufsize", "4000k",
				"-f", "rtsp", "-rtsp_transport", "tcp", s.local("b"+strconv.FormatInt(b.id, 10)))
			if err != nil {
				log.Printf("streams: browser %d: %v", b.id, err)
			}
			castFPS = sp.FPS
		case !sp.Used && cast != nil:
			cast.stop(6 * time.Second)
			cast = nil
		}
		switch {
		case check:
		case cast.alive():
			s.setBrowser(b, "streaming")
		default:
			s.setBrowser(b, "ready")
		}
		if !s.sleep(2 * time.Second) {
			return
		}
	}
}

func (s *Streams) relayReady() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.relayUp
}

func (s *Streams) browserOf(id int64) *browser {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.browsers[id]
}

// BrowserShot returns the browser's display as a JPEG, or nil when it is not up.
func (s *Streams) BrowserShot(id int64) []byte {
	b := s.browserOf(id)
	if b == nil || b.disp.Load() < 0 {
		return nil
	}
	s.mu.Lock()
	hit := b.shot
	s.mu.Unlock()
	if time.Since(hit.at) < 200*time.Millisecond {
		return hit.data
	}
	ctx, cancel := context.WithTimeout(s.ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.tools["ffmpeg"], "-nostdin", "-hide_banner", "-loglevel", "error",
		"-f", "x11grab", "-draw_mouse", "1", "-video_size", fmt.Sprintf("%dx%d", browserWidth, browserHeight),
		"-i", b.display(), "-frames:v", "1", "-vf", "scale=1280:-2", "-q:v", "4", "-f", "mjpeg", "pipe:1")
	cmd.Env = s.env(b)
	out, err := cmd.Output()
	if err != nil || len(out) < 3 || out[0] != 0xFF || out[1] != 0xD8 {
		return nil
	}
	s.mu.Lock()
	b.shot = snapshot{time.Now(), out}
	s.mu.Unlock()
	return out
}

// BrowserInput is one action an administrator does in a server-side browser.
type BrowserInput struct {
	Type   string // click, dblclick, move, scroll, text, key, reload, back, home, nav
	X, Y   int    // in display pixels
	Button int    // 3 for the right button
	DY     int    // scroll steps, positive is down
	Text   string
	Key    string
	Ctrl   bool
	Alt    bool
	Shift  bool
	URL    string
}

var (
	errNoBrowser = errors.New("the browser is not running")
	errBadInput  = errors.New("unknown action")
	plainKey     = regexp.MustCompile(`^[A-Za-z0-9]$`)
	browserKeys  = map[string]string{"Enter": "Return", "Backspace": "BackSpace", "Tab": "Tab", "Escape": "Escape",
		"Delete": "Delete", "ArrowLeft": "Left", "ArrowRight": "Right", "ArrowUp": "Up", "ArrowDown": "Down",
		"Home": "Home", "End": "End", "PageUp": "Prior", "PageDown": "Next", "F5": "F5", " ": "space"}
)

// Input passes one action on to the browser. What is typed is never logged.
func (s *Streams) Input(id int64, in BrowserInput) error {
	b := s.browserOf(id)
	if b == nil || b.disp.Load() < 0 {
		return errNoBrowser
	}
	xdo := func(stdin string, args ...string) error {
		ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, s.tools["xdotool"], args...)
		cmd.Env = s.env(b) // with a UTF-8 locale, or typing anything beyond ASCII is refused
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		return cmd.Run()
	}
	x := strconv.Itoa(min(max(in.X, 0), browserWidth-1))
	y := strconv.Itoa(min(max(in.Y, 0), browserHeight-1))
	switch in.Type {
	case "click", "dblclick":
		button, times := "1", "1"
		if in.Button == 3 {
			button = "3"
		}
		if in.Type == "dblclick" {
			times = "2"
		}
		return xdo("", "mousemove", x, y, "click", "--repeat", times, button)
	case "move":
		return xdo("", "mousemove", x, y)
	case "scroll":
		if in.DY == 0 {
			return nil
		}
		button, steps := "5", in.DY
		if steps < 0 {
			button, steps = "4", -steps
		}
		return xdo("", "mousemove", x, y, "click", "--repeat", strconv.Itoa(min(steps, 10)), "--delay", "20", button)
	case "text":
		if text := clipRaw(in.Text, 2000); text != "" {
			return xdo(text, "type", "--clearmodifiers", "--delay", "15", "--file", "-")
		}
		return nil
	case "key":
		sym := browserKeys[in.Key]
		if sym == "" && plainKey.MatchString(in.Key) {
			sym = in.Key
		}
		if sym == "" {
			return errBadInput
		}
		var combo []string
		if in.Ctrl {
			combo = append(combo, "ctrl")
		}
		if in.Alt {
			combo = append(combo, "alt")
		}
		if in.Shift {
			combo = append(combo, "shift")
		}
		return xdo("", "key", "--clearmodifiers", strings.Join(append(combo, sym), "+"))
	case "reload":
		return xdo("", "key", "--clearmodifiers", "F5")
	case "back":
		return xdo("", "key", "--clearmodifiers", "alt+Left")
	case "home", "nav":
		address := in.URL
		if in.Type == "home" {
			sp, ok := s.browserSpec(id)
			if !ok {
				return errNoBrowser
			}
			address = sp.URL
		}
		if !validContentURL("web", address) {
			return errBadInput
		}
		return b.ctl.Load().navigate(address)
	}
	return errBadInput
}

// clipRaw shortens s to n characters without trimming it: a typed space counts.
func clipRaw(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
