// Screenherd player for Linux (Raspberry Pi included) and Windows. It speaks
// the device protocol of docs/protocol.md and leaves pictures and sound to
// programs that are good at them: mpv plays streams, videos, pictures and
// music, and the browser already on the machine shows web pages.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// version is what the player tells the server; audio and volume came with 0.3.0.
const version = "0.3.2"

// Config is what the player remembers between starts.
type Config struct {
	Server    string `json:"server"`
	Token     string `json:"token"`
	DeviceUID string `json:"device_uid"`
	// InstallID is what this installation calls itself to every server, also
	// after it forgot one: a server that turned it away knows it again.
	InstallID string `json:"install_id"`

	path string
}

func loadConfig(path string) *Config {
	c := &Config{path: path}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, c)
	}
	if len(c.InstallID) < 16 {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err == nil {
			c.InstallID = hex.EncodeToString(b)
			c.save()
		}
	}
	return c
}

// forget drops the server and what it gave this device.
func (c *Config) forget() {
	c.Server, c.Token, c.DeviceUID = "", "", ""
	c.save()
}

func (c *Config) save() {
	raw, _ := json.MarshalIndent(c, "", "  ")
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		log.Printf("settings not saved: %v", err)
		return
	}
	if err := os.Rename(tmp, c.path); err != nil {
		log.Printf("settings not saved: %v", err)
	}
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, " ") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	var (
		server      = flag.String("server", "", "address of the Screenherd server, like 192.168.1.10:8088; asked for on screen when left out")
		data        = flag.String("data", "", "directory for settings and downloaded media (default: a screenherd-player-data folder next to the program if there is one, else the user's configuration directory)")
		mpvPath     = flag.String("mpv", "", "path to mpv (default: next to this program, then the PATH)")
		browserPath = flag.String("browser", "", "path to the browser that shows web pages (default: Chromium, Chrome, Edge or Firefox, whichever is found)")
		windowed    = flag.Bool("windowed", false, "show in a window instead of full screen, for trying it out")
		kiosk       = flag.Bool("kiosk", false, "for a screen nobody attends: a window that is closed comes back instead of ending the player")
		lang        = flag.String("lang", "", "language of the texts on screen: en or id (default: the system's)")
		autostart   = flag.String("autostart", "", "on or off: start the player whenever this user signs in, then exit")
		reset       = flag.Bool("reset", false, "forget the server and this device's registration, and start over")
		stopIt      = flag.Bool("stop", false, "end the player that is running, then exit")
		showVersion = flag.Bool("version", false, "print the version and exit")
		extra       multiFlag
	)
	flag.Var(&extra, "mpv-arg", "an extra option for mpv, like --vo=drm; may be given more than once")
	flag.Parse()
	if *showVersion {
		fmt.Println("Screenherd player", version)
		return
	}
	dir := *data
	if dir == "" {
		dir = defaultData()
	}
	dir, _ = filepath.Abs(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, "cannot use", dir+":", err)
		os.Exit(1)
	}
	if *autostart != "" {
		if err := setAutostart(*autostart == "on", flag.CommandLine); err != nil {
			fmt.Fprintln(os.Stderr, "autostart:", err)
			os.Exit(1)
		}
		fmt.Println("autostart is", map[bool]string{true: "on", false: "off"}[*autostart == "on"])
		return
	}
	pidFile := filepath.Join(dir, "player.pid")
	if *stopIt {
		if lockData(dir) {
			fmt.Println("no player is running")
			return
		}
		raw, _ := os.ReadFile(pidFile)
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err == nil {
			err = stopRunning(pid)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "the running player could not be stopped:", err)
			os.Exit(1)
		}
		fmt.Println("stopped")
		return
	}
	ui := pickLang(*lang)
	if !lockData(dir) { // two players on one screen would fight over it
		fatal(tr(ui, "running_already"))
	}
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
	atExit = append(atExit, func() { _ = os.Remove(pidFile) })
	defer os.Remove(pidFile)
	logTo(filepath.Join(dir, "player.log"))
	log.Printf("Screenherd player %s starting, data in %s", version, dir)

	cfg := loadConfig(filepath.Join(dir, "config.json"))
	if *reset {
		cfg.forget() // who this installation is stays
		_ = os.Remove(filepath.Join(dir, "state.json"))
	}
	if *server != "" {
		base, ok := normalize(*server)
		if !ok {
			fatal(tr(ui, "bad_server", *server))
		}
		if base != cfg.Server { // another server knows nothing of this device
			cfg.Server, cfg.Token, cfg.DeviceUID = base, "", ""
			cfg.save()
			_ = os.Remove(filepath.Join(dir, "state.json"))
		}
	}
	mpv := findMPV(*mpvPath, dir)
	if mpv == "" {
		fatal(tr(ui, "no_mpv_"+runtime.GOOS))
	}
	if err := tryMPV(mpv); err != nil {
		fatal(tr(ui, "mpv_broken", mpv, err))
	}
	p := newPlayer(cfg, dir, mpv, findBrowser(*browserPath), *windowed, ui, extra)
	p.kiosk = *kiosk
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p.quit = stop
	p.run(ctx)
	p.shutdown()
	log.Print("stopped")
}

// atExit is what a failed start still has to tidy up.
var atExit []func()

// fatal ends the player over something its owner has to put right, and says
// so where it will be seen: a player started with a double click has no
// terminal, so on Windows it is a message box.
func fatal(msg string) {
	log.Print(msg)
	fmt.Fprintln(os.Stderr, msg)
	for _, f := range atExit {
		f()
	}
	alert(msg)
	os.Exit(1)
}

// logTo sends the log to a file as well, since a player started with the
// desktop has no terminal. The file starts over once it has grown large.
func logTo(path string) {
	if st, err := os.Stat(path); err == nil && st.Size() > 2<<20 {
		_ = os.Rename(path, path+".old")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	log.SetOutput(tee{f})
}

// tee writes the log to its file and to the terminal, if there is one.
type tee struct{ f *os.File }

func (t tee) Write(b []byte) (int, error) {
	_, _ = os.Stderr.Write(b)
	return t.f.Write(b)
}

// tryMPV tells whether mpv starts at all on this machine.
func tryMPV(bin string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--no-config", "--version")
	quiet(cmd)
	return cmd.Run()
}

// findMPV looks for mpv where the user said, next to this program, inside
// this program (the portable build) and on the PATH.
func findMPV(given, dir string) string {
	names := []string{"mpv"}
	if exeSuffix != "" {
		names = []string{"mpv" + exeSuffix}
	}
	var tries []string
	if given != "" {
		tries = append(tries, given)
	}
	if self, err := os.Executable(); err == nil {
		for _, n := range names {
			tries = append(tries, filepath.Join(filepath.Dir(self), n), filepath.Join(filepath.Dir(self), "mpv", n))
		}
	}
	for _, t := range tries {
		if st, err := os.Stat(t); err == nil && !st.IsDir() {
			return t
		}
	}
	if given != "" {
		return ""
	}
	if mpv := unpackBundled(dir); mpv != "" {
		return mpv
	}
	return lookPath(names[0])
}
