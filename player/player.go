package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const unset = -1

// Player shows on this machine what the server says.
type Player struct {
	cfg      *Config
	dir      string
	lang     string
	windowed bool
	kiosk    bool // nobody attends the screen: what is closed comes back
	browser  string
	client   *Client
	cache    *Cache
	main     *MPV // pictures: streams, videos, images and the texts on screen
	music    *MPV // sound of its own: the audio a screen was given, or a playlist's music

	mu         sync.Mutex
	state      string // what the content is doing, as the server is told
	detail     string
	audioNote  string
	volumeNote string
	quit       func() // ends the player
	kick       func() // ends a waiting sync so that a new status goes out at once
	gain       int    // volume of the players, 0 to 100
	quietMain  bool   // the content's own sound is off: other audio plays
	offline    bool
	screenText string

	shownKey  string
	stopShow  func()
	musicKey  string
	stopMusic func()
	volume    int
}

func newPlayer(cfg *Config, dir, mpv, browser string, windowed bool, lang string, extra []string) *Player {
	p := &Player{cfg: cfg, dir: dir, lang: lang, windowed: windowed, browser: browser, gain: 100, volume: unset - 1,
		cache: newCache(filepath.Join(dir, "media"))}
	args := []string{"--force-window=yes", "--keep-open=no", "--image-display-duration=inf", "--osc=no", "--osd-bar=no",
		"--cursor-autohide=always", "--stop-screensaver=yes", "--hwdec=auto-safe", "--rtsp-transport=tcp",
		"--network-timeout=20", "--cache-pause=no", "--title=Screenherd"}
	if windowed {
		args = append(args, "--geometry=960x540")
	} else {
		args = append(args, "--fullscreen")
	}
	p.main = newMPV(mpv, "main", append(args, extra...))
	p.main.onStart = func(m *MPV) {
		p.mu.Lock()
		gain, quiet, text, offline := p.gain, p.quietMain, p.screenText, p.offline
		p.mu.Unlock()
		_ = m.Set("volume", gain)
		_ = m.Set("mute", quiet)
		// No key does anything in the video window but the way out for
		// whoever sits at the keyboard: closing it (Alt+F4) ends the player,
		// unless the screen is a kiosk, where only Ctrl+Alt+Q does.
		_ = m.Cmd("keybind", "Ctrl+Alt+q", "script-message sf-exit")
		if !p.kiosk {
			_ = m.Cmd("keybind", "CLOSE_WIN", "script-message sf-exit")
			_ = m.Cmd("keybind", "Alt+F4", "script-message sf-exit")
		}
		m.Overlay(1, text)
		p.drawChip(m, offline)
	}
	p.main.onMessage = func(msg string) {
		if msg == "sf-exit" && p.quit != nil {
			log.Print("the video window was closed by its user")
			p.quit()
		}
	}
	// Extra options go to both: one that names the sound output matters to the music as well.
	p.music = newMPV(mpv, "music", append([]string{"--no-video", "--audio-display=no", "--loop-playlist=inf", "--network-timeout=20", "--cache-pause=no"}, extra...))
	p.music.onStart = func(m *MPV) {
		p.mu.Lock()
		gain := p.gain
		p.mu.Unlock()
		_ = m.Set("volume", gain)
	}
	return p
}

func (p *Player) shutdown() {
	p.endShow()
	p.endMusic()
	p.main.Stop()
	p.music.Stop()
}

// ---------------------------------------------------------------- the server

// run shows what one server after another says: a server that turns this
// screen away sends it back to where it asks for a server's address.
func (p *Player) run(ctx context.Context) {
	note := ""
	for ctx.Err() == nil {
		if p.cfg.Server == "" {
			if !p.askServer(ctx, note) {
				return
			}
		}
		host := hostOf(p.cfg.Server)
		why := p.serve(ctx)
		if why == "" {
			return
		}
		log.Printf("%s %s this screen; asking for a server again", host, why)
		p.endShow()
		p.setMusic(ctx, "", nil)
		p.text() // the pairing code is no good any more
		p.shownKey = ""
		p.cfg.forget()
		_ = os.Remove(filepath.Join(p.dir, "state.json"))
		note = p.t("turned_"+why, host)
	}
}

// serve follows one server until the player ends, which returns "", or until
// the server turns this screen away: "rejected" or "blocked".
func (p *Player) serve(ctx context.Context) string {
	p.client = newClient(p.cfg.Server)
	statePath := filepath.Join(p.dir, "state.json")
	if p.cfg.Token != "" { // what was on screen last time shows at once, network or not
		if raw, err := os.ReadFile(statePath); err == nil {
			st := &State{}
			if json.Unmarshal(raw, st) == nil && st.Status == "adopted" {
				p.apply(ctx, st)
			}
		}
	}
	rev, shown := "", p.shownKey != ""
	for ctx.Err() == nil {
		if p.cfg.Token == "" {
			if !shown {
				p.text(p.t("connecting", hostOf(p.cfg.Server)))
			}
			info := deviceInfo()
			info["app_version"] = version
			info["install_id"] = p.cfg.InstallID
			if p.main.Ensure() == nil {
				if w, h := p.main.Int("display-width"), p.main.Int("display-height"); w > 0 && h > 0 {
					info["resolution"] = fmt.Sprintf("%dx%d", w, h)
				}
			}
			for k, v := range info {
				if len(v) > 80 {
					info[k] = v[:80]
				}
			}
			uid, token, err := p.client.register(ctx, info)
			if errors.Is(err, errBlocked) {
				return "blocked"
			}
			if err != nil {
				log.Printf("register: %v", err)
				sleep(ctx, 5*time.Second)
				continue
			}
			p.cfg.DeviceUID, p.cfg.Token = uid, token
			p.cfg.save()
			rev = ""
			log.Printf("registered as %s", uid)
		}
		syncCtx, cancel := context.WithCancel(ctx)
		p.mu.Lock()
		p.kick = cancel
		state, detail := p.state, p.fullDetail()
		p.mu.Unlock()
		st, raw, err := p.client.sync(syncCtx, p.cfg.Token, rev, 25, state, detail)
		kicked := syncCtx.Err() != nil && ctx.Err() == nil
		p.mu.Lock()
		p.kick = nil
		p.mu.Unlock()
		cancel()
		switch {
		case errors.Is(err, errUnauthorized): // the device was removed on the server
			log.Print("the server no longer knows this device; registering again")
			p.cfg.Token, p.cfg.DeviceUID = "", ""
			p.cfg.save()
			_ = os.Remove(statePath)
			p.endShow()
			p.setMusic(ctx, "", nil)
			p.shownKey, shown = "", false
			continue
		case err != nil && kicked:
			continue
		case err != nil:
			if ctx.Err() == nil {
				log.Printf("sync: %v", err)
				p.setOffline(true)
				sleep(ctx, 5*time.Second)
			}
			continue
		}
		p.setOffline(false)
		if st.Rev == rev && shown {
			continue
		}
		if st.Status == "rejected" || st.Status == "blocked" {
			return st.Status
		}
		rev, shown = st.Rev, true
		p.apply(ctx, st)
		if st.Status == "adopted" {
			_ = os.WriteFile(statePath, raw, 0o600)
		}
	}
	return ""
}

func hostOf(base string) string {
	return strings.TrimPrefix(strings.TrimPrefix(base, "http://"), "https://")
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// report says what the content is doing; the server hears it with the next sync.
func (p *Player) report(state, detail string) {
	p.mu.Lock()
	changed := p.state != state || p.detail != detail
	p.state, p.detail = state, detail
	kick := p.kick
	p.mu.Unlock()
	if changed && kick != nil {
		kick()
	}
}

func (p *Player) note(audio *string, volume *string) {
	p.mu.Lock()
	changed := false
	if audio != nil && p.audioNote != *audio {
		p.audioNote, changed = *audio, true
	}
	if volume != nil && p.volumeNote != *volume {
		p.volumeNote, changed = *volume, true
	}
	kick := p.kick
	p.mu.Unlock()
	if changed && kick != nil {
		kick()
	}
}

// fullDetail is the content's detail followed by the audio and the volume. Call with p.mu held.
func (p *Player) fullDetail() string {
	var parts []string
	for _, s := range []string{p.detail, p.audioNote, p.volumeNote} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " · ")
}

// ---------------------------------------------------------------- what is on screen

// text shows a centred message on the idle screen; the lines may carry ASS tags.
func (p *Player) text(lines ...string) {
	ass := ""
	if len(lines) > 0 {
		ass = `{\an5\fs34\bord0\shad0\1c&HE8E8E8&}` + strings.Join(lines, `\N`)
	}
	p.mu.Lock()
	p.screenText = ass
	p.mu.Unlock()
	if ass != "" {
		if err := p.main.Ensure(); err != nil {
			log.Printf("mpv: %v", err)
			return
		}
	}
	if p.main.Alive() {
		p.main.Overlay(1, ass)
	}
}

func (p *Player) setOffline(on bool) {
	p.mu.Lock()
	changed := p.offline != on
	p.offline = on
	p.mu.Unlock()
	if changed && p.main.Alive() {
		p.drawChip(p.main, on)
	}
}

func (p *Player) drawChip(m *MPV, offline bool) {
	if offline {
		m.Overlay(2, `{\an9\fs20\bord2\3c&H000000&\1c&H9FB4FF&}`+assText(p.t("offline")))
	} else {
		m.Overlay(2, "")
	}
}

func (p *Player) endShow() {
	if p.stopShow != nil {
		p.stopShow()
		p.stopShow = nil
	}
}

// show replaces what is on screen by what fn shows until its context ends.
func (p *Player) show(ctx context.Context, fn func(context.Context)) {
	p.endShow()
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(c)
	}()
	p.stopShow = func() {
		cancel()
		<-done
	}
}

func (p *Player) apply(ctx context.Context, st *State) {
	if st.Status != "adopted" {
		p.setMusic(ctx, "", nil)
		code := st.PairingCode
		if len(code) == 6 {
			code = code[:3] + "-" + code[3:]
		}
		if key := "pairing|" + code; key != p.shownKey {
			p.shownKey = key
			log.Printf("waiting to be adopted; the pairing code is %s", code)
			lines := []string{`{\fs30}` + assText(p.t("ready")), `{\fs120\b1\1c&HFFFFFF&}` + assText(code) + `{\b0}`, `{\fs26}` + assText(p.t("pair_help")),
				` `, `{\fs20\1c&H9A9A9A&}` + assText(p.t("server", hostOf(p.cfg.Server))) + `   ·   ` + assText(p.t("device", p.cfg.DeviceUID))}
			p.show(ctx, func(ctx context.Context) {
				p.report("idle", "waiting for adoption")
				p.hold(ctx, lines...)
			})
		}
		return
	}
	volume := unset
	if st.Volume != nil && *st.Volume >= 0 && *st.Volume <= 100 {
		volume = *st.Volume
	}
	p.applyVolume(volume)

	c := st.Content
	if c == nil {
		c = &Content{Type: "blank"}
	}
	// The audio a screen was given goes before a playlist's own music, and
	// either of them silences what the content itself would sound like.
	var src *musicSrc
	switch {
	case st.Audio != nil:
		src = &musicSrc{title: st.Audio.Title, items: st.Audio.Items, url: st.Audio.URL, shuffle: st.Audio.Shuffle, layer: true}
	case c.Type == "playlist" && len(c.Audio) > 0:
		src = &musicSrc{title: c.Title, items: c.Audio}
	}
	p.mu.Lock()
	p.quietMain = src != nil
	quiet := p.quietMain
	p.mu.Unlock()
	if p.main.Alive() {
		_ = p.main.Set("mute", quiet)
	}
	key := ""
	if src != nil {
		raw, _ := json.Marshal([]any{src.title, src.items, src.url, src.shuffle, src.layer})
		key = string(raw)
	}
	p.setMusic(ctx, key, src)

	items, _ := json.Marshal(c.Items)
	shown := strings.Join([]string{c.Type, c.URL, st.Name, string(items)}, "|")
	if shown != p.shownKey {
		p.shownKey = shown
		name, url, list := st.Name, c.URL, c.Items
		switch c.Type {
		case "stream":
			p.show(ctx, func(ctx context.Context) { p.showStream(ctx, url) })
		case "web":
			p.show(ctx, func(ctx context.Context) { p.showWeb(ctx, url) })
		case "playlist":
			p.show(ctx, func(ctx context.Context) { p.showPlaylist(ctx, name, list) })
		case "blank":
			p.show(ctx, func(ctx context.Context) { p.showIdle(ctx, name, p.t("no_content"), "idle", "") })
		default:
			kind := c.Type
			p.show(ctx, func(ctx context.Context) {
				p.showIdle(ctx, name, p.t("unsupported"), "error", "unsupported content type: "+kind)
			})
		}
	}
	keep := map[string]bool{}
	for _, list := range [][]MediaRef{c.Items, c.Audio} {
		for _, m := range list {
			keep[m.SHA256] = true
		}
	}
	if st.Audio != nil {
		for _, m := range st.Audio.Items {
			keep[m.SHA256] = true
		}
	}
	p.cache.prune(keep)
}

func (p *Player) showIdle(ctx context.Context, name, note, state, detail string) {
	p.report(state, detail)
	p.hold(ctx, `{\fs54\b1\1c&HFFFFFF&}`+assText(name)+`{\b0}`, `{\fs28\1c&HB0B0B0&}`+assText(note))
}

// hold keeps a text on the idle screen until the context ends, and puts it
// back when somebody closed the window.
func (p *Player) hold(ctx context.Context, lines ...string) {
	for ctx.Err() == nil {
		p.text(lines...)
		if p.main.Alive() {
			_ = p.main.Cmd("stop")
		}
		select {
		case <-ctx.Done():
		case <-p.main.Dead():
			sleep(ctx, 2*time.Second)
		}
	}
}

// showStream plays a live stream and connects again whenever it ends.
func (p *Player) showStream(ctx context.Context, url string) {
	for ctx.Err() == nil {
		p.report("loading", "")
		p.text(assText(p.t("loading")))
		if err := p.main.Ensure(); err != nil {
			p.report("error", "mpv: "+err.Error())
			sleep(ctx, 5*time.Second)
			continue
		}
		p.main.Drain()
		_ = p.main.Set("loop-file", "no")
		started := false
		if err := p.main.Cmd("loadfile", url, "replace"); err == nil {
			give := time.NewTimer(45 * time.Second) // a stream that never shows a frame is tried again
		wait:
			for {
				select {
				case <-ctx.Done():
					give.Stop()
					_ = p.main.Cmd("stop")
					return
				case <-p.main.Dead():
					break wait
				case <-give.C:
					if !started {
						break wait
					}
				case ev := <-p.main.Events():
					switch {
					case ev.Name == "playback-restart" && !started:
						started = true
						p.text()
						p.report("playing", fmt.Sprintf("%dx%d", p.main.Int("width"), p.main.Int("height")))
					case ev.Name == "end-file" && ev.Reason != "stop" && ev.Reason != "redirect":
						break wait
					}
				}
			}
			give.Stop()
		}
		if ctx.Err() != nil {
			return
		}
		if started {
			p.report("loading", "the stream stopped; connecting again")
		} else {
			p.report("error", "the stream does not start; trying again")
		}
		p.text(assText(p.t("reconnecting")))
		sleep(ctx, 5*time.Second)
	}
}

// showPlaylist shows videos and pictures one after another, from this
// machine's own disk, starting with whatever has been downloaded already.
func (p *Player) showPlaylist(ctx context.Context, name string, items []MediaRef) {
	if len(items) == 0 {
		p.showIdle(ctx, name, p.t("empty_playlist"), "idle", "playlist is empty")
		return
	}
	var mu sync.Mutex
	paths := make([]string, len(items))
	ready, arrived, fetching := 0, make(chan struct{}, 1), true
	go func() {
		for pass := 0; ctx.Err() == nil; pass++ {
			missing := 0
			for i, m := range items {
				mu.Lock()
				have := paths[i] != ""
				mu.Unlock()
				if have {
					continue
				}
				path, err := p.cache.ensure(ctx, p.client, p.cfg.Token, m)
				if err != nil {
					if ctx.Err() == nil {
						log.Printf("download %s: %v", m.Name, err)
					}
					missing++
					continue
				}
				mu.Lock()
				paths[i] = path
				ready++
				mu.Unlock()
				select {
				case arrived <- struct{}{}:
				default:
				}
			}
			if missing == 0 {
				break
			}
			sleep(ctx, 15*time.Second) // what failed is tried again
		}
		mu.Lock()
		fetching = false
		mu.Unlock()
		select {
		case arrived <- struct{}{}:
		default:
		}
	}()
	status := func() {
		mu.Lock()
		n := ready
		mu.Unlock()
		if n == len(items) {
			p.report("playing", fmt.Sprintf("playlist, %d items", n))
		} else if n > 0 {
			p.report("playing", fmt.Sprintf("playlist, %d/%d files", n, len(items)))
		} else {
			p.report("loading", fmt.Sprintf("playlist, 0/%d files", len(items)))
		}
	}
	at := -1
	for ctx.Err() == nil {
		// The next entry that is on disk, starting after the one just shown.
		next := -1
		mu.Lock()
		n := ready
		for k := 1; k <= len(items); k++ {
			if i := (at + k) % len(items); paths[i] != "" {
				next = i
				break
			}
		}
		mu.Unlock()
		status()
		if next < 0 {
			p.text(assText(p.t("downloading", n+1, len(items))))
			select {
			case <-ctx.Done():
				return
			case <-arrived:
			}
			continue
		}
		at = next
		if err := p.main.Ensure(); err != nil {
			p.report("error", "mpv: "+err.Error())
			sleep(ctx, 5*time.Second)
			continue
		}
		p.text()
		p.main.Drain()
		alone := len(items) == 1 && items[at].Kind == "video"
		if alone {
			_ = p.main.Set("loop-file", "inf") // one video goes round without a gap
		} else {
			_ = p.main.Set("loop-file", "no")
		}
		mu.Lock()
		path := paths[at]
		mu.Unlock()
		if err := p.main.Cmd("loadfile", path, "replace"); err != nil {
			sleep(ctx, 2*time.Second)
			continue
		}
		var timer <-chan time.Time
		if items[at].Kind == "image" {
			seconds := items[at].Seconds
			if seconds < 1 {
				seconds = 10
			}
			if len(items) > 1 || func() bool { mu.Lock(); defer mu.Unlock(); return fetching }() {
				timer = time.After(time.Duration(seconds) * time.Second)
			}
		}
	wait:
		for {
			select {
			case <-ctx.Done():
				_ = p.main.Cmd("stop")
				return
			case <-p.main.Dead():
				break wait
			case <-timer:
				break wait
			case <-arrived:
				status()
				if len(items) == 1 {
					continue
				}
				if timer == nil && items[at].Kind == "image" { // a lone picture stays until more has arrived
					break wait
				}
			case ev := <-p.main.Events():
				if ev.Name == "end-file" && ev.Reason != "stop" && ev.Reason != "redirect" {
					if ev.Reason == "error" {
						log.Printf("playlist: %s does not play", items[at].Name)
						sleep(ctx, time.Second)
					}
					break wait
				}
			}
		}
	}
}

// showWeb hands the screen to the browser, full screen, for as long as the
// page is what the screen shows.
func (p *Player) showWeb(ctx context.Context, page string) {
	if p.browser == "" {
		p.showIdle(ctx, "", p.t("no_browser"), "error", "no web browser installed")
		return
	}
	p.report("loading", "web page")
	for ctx.Err() == nil && !reachable(ctx, page) { // a browser started too early would sit on an error page
		p.text(assText(p.t("waiting_page", hostOf(page))))
		sleep(ctx, 10*time.Second)
	}
	if ctx.Err() != nil {
		return
	}
	p.text()
	w, h := 0, 0
	if p.main.Ensure() == nil {
		w, h = p.main.Int("display-width"), p.main.Int("display-height")
	}
	p.main.Stop() // nothing of the player may lie over the page
	pause := 3 * time.Second
	for ctx.Err() == nil {
		cmd, err := startBrowser(p.browser, page, filepath.Join(p.dir, "browser"), !p.windowed, w, h)
		if err != nil {
			p.report("error", "browser: "+err.Error())
			sleep(ctx, 10*time.Second)
			continue
		}
		p.report("playing", "web page")
		started := time.Now()
		gone := make(chan struct{})
		go func() { cmd.Wait(); close(gone) }()
		select {
		case <-ctx.Done():
			cmd.Kill()
			<-gone
			return
		case <-gone:
			cmd.Kill()
			if !p.kiosk && cmd.tracked() && p.quit != nil { // somebody closed the page: that ends the player
				log.Print("the browser was closed by its user")
				p.quit()
				return
			}
			// On a kiosk it comes back, closed or crashed.
			if time.Since(started) < 15*time.Second { // it does not stay: slower each time, not a storm of windows
				if pause *= 2; pause > time.Minute {
					pause = time.Minute
				}
				p.report("error", "the browser does not stay open")
			} else {
				pause = 3 * time.Second
				p.report("loading", "web page")
			}
			sleep(ctx, pause)
		}
	}
}

// ---------------------------------------------------------------- sound

type musicSrc struct {
	title   string
	items   []MediaRef
	url     string
	shuffle bool
	layer   bool // the audio the screen was given, as opposed to a playlist's own music
}

func (p *Player) endMusic() {
	if p.stopMusic != nil {
		p.stopMusic()
		p.stopMusic = nil
	}
}

// setMusic makes the music player play src; it leaves music that is already
// playing alone, so the sound goes on while the picture changes.
func (p *Player) setMusic(ctx context.Context, key string, src *musicSrc) {
	if key == p.musicKey {
		return
	}
	p.endMusic()
	p.musicKey = key
	empty := ""
	if src == nil {
		p.music.Stop()
		p.note(&empty, nil)
		return
	}
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.playMusic(c, *src)
	}()
	p.stopMusic = func() {
		cancel()
		<-done
		p.note(&empty, nil)
	}
}

func (p *Player) playMusic(ctx context.Context, src musicSrc) {
	say := func(s string) {
		if src.layer {
			s = "audio: " + s
			p.note(&s, nil)
		}
	}
	if src.url != "" { // a stream from the internet, taken up again whenever it ends
		for ctx.Err() == nil {
			pause := 10 * time.Second
			if err := p.music.Ensure(); err == nil {
				p.music.Drain()
				_ = p.music.Set("loop-playlist", "no")
				if p.music.Cmd("loadfile", src.url, "replace") == nil {
					say(src.title)
				wait:
					for {
						select {
						case <-ctx.Done():
							_ = p.music.Cmd("stop")
							return
						case <-p.music.Dead():
							break wait
						case ev := <-p.music.Events():
							if ev.Name == "end-file" && ev.Reason != "stop" && ev.Reason != "redirect" {
								if ev.Reason == "eof" {
									pause = 3 * time.Second
								}
								break wait
							}
						}
					}
				}
			}
			say(src.title + " (connecting again)")
			sleep(ctx, pause)
		}
		return
	}
	var paths []string
	for i, m := range src.items {
		say(fmt.Sprintf("%s (downloading %d/%d)", src.title, i+1, len(src.items)))
		path, err := p.cache.ensure(ctx, p.client, p.cfg.Token, m)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("download %s: %v", m.Name, err)
			continue
		}
		paths = append(paths, path)
	}
	if len(paths) == 0 {
		say(src.title + " (nothing to play)")
		<-ctx.Done()
		return
	}
	for ctx.Err() == nil {
		if err := p.music.Ensure(); err != nil {
			sleep(ctx, 5*time.Second)
			continue
		}
		_ = p.music.Set("loop-playlist", "inf")
		for i, path := range paths {
			mode := "append"
			if i == 0 {
				mode = "replace"
			}
			_ = p.music.Cmd("loadfile", path, mode)
		}
		if src.shuffle && len(paths) > 1 {
			_ = p.music.Cmd("playlist-shuffle")
			_ = p.music.Set("playlist-pos", 0)
		}
		say(src.title)
		select {
		case <-ctx.Done():
			_ = p.music.Cmd("stop")
			return
		case <-p.music.Dead(): // it is started again
		}
	}
}

// applyVolume makes the screen as loud as the server says, 0 to 100: with the
// machine's own volume where a program may set it, and by turning the players
// down elsewhere. Without a volume from the server nothing is touched.
func (p *Player) applyVolume(v int) {
	if v == p.volume {
		return
	}
	p.volume = v
	gain, text := 100, ""
	if v >= 0 {
		if setSystemVolume(v) {
			text = fmt.Sprintf("volume %d%%", v)
		} else {
			gain, text = v, fmt.Sprintf("volume %d%% (players only)", v)
		}
	}
	p.mu.Lock()
	p.gain = gain
	p.mu.Unlock()
	for _, m := range []*MPV{p.main, p.music} {
		if m.Alive() {
			_ = m.Set("volume", gain)
		}
	}
	p.note(nil, &text)
}
