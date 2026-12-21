package main

import (
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

func browserCandidates() []string {
	return []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "microsoft-edge", "brave-browser", "firefox", "firefox-esr"}
}

func readTrim(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimRight(string(raw), "\x00"))
}

// deviceInfo describes the machine to the administrator who adopts it.
func deviceInfo() map[string]string {
	info := map[string]string{"platform": "linux/" + runtime.GOARCH}
	if model := readTrim("/sys/firmware/devicetree/base/model"); model != "" { // Raspberry Pi and other boards
		info["model"] = model
		if strings.HasPrefix(model, "Raspberry Pi") {
			info["manufacturer"] = "Raspberry Pi"
		}
	} else {
		info["model"] = readTrim("/sys/class/dmi/id/product_name")
		info["manufacturer"] = readTrim("/sys/class/dmi/id/sys_vendor")
	}
	for _, line := range strings.Split(readTrim("/etc/os-release"), "\n") {
		if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			info["os_version"] = strings.Trim(v, `"`)
		}
	}
	return info
}

func systemLang() string {
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

// setSystemVolume sets the machine's own output volume, whichever sound
// system it runs. It tells whether that worked.
func setSystemVolume(percent int) bool {
	p := strconv.Itoa(percent)
	for _, c := range [][]string{
		{"wpctl", "set-volume", "@DEFAULT_AUDIO_SINK@", p + "%"},
		{"pactl", "set-sink-volume", "@DEFAULT_SINK@", p + "%"},
		{"amixer", "-q", "-M", "sset", "Master", p + "%", "unmute"},
	} {
		if lookPath(c[0]) == "" {
			continue
		}
		if exec.Command(c[0], c[1:]...).Run() == nil {
			switch c[0] { // a muted output would make the volume meaningless
			case "wpctl":
				_ = exec.Command("wpctl", "set-mute", "@DEFAULT_AUDIO_SINK@", "0").Run()
			case "pactl":
				_ = exec.Command("pactl", "set-sink-mute", "@DEFAULT_SINK@", "0").Run()
			}
			return true
		}
	}
	return false
}

// setAutostart makes the desktop start the player when the user signs in.
func setAutostart(on bool, flags *flag.FlagSet) error {
	base, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	path := filepath.Join(base, "autostart", "screenherd-player.desktop")
	if !on {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	entry := "[Desktop Entry]\nType=Application\nName=Screenherd Player\nExec=" + desktopExec(self, startArgs(flags)) + "\nX-GNOME-Autostart-enabled=true\n"
	return os.WriteFile(path, []byte(entry), 0o644)
}

func desktopExec(self string, args []string) string {
	q := func(s string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", "$", `\$`, "%", "%%").Replace(s) + `"`
	}
	out := q(self)
	for _, a := range args {
		out += " " + q(a)
	}
	return out
}
