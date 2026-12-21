package main

import (
	"context"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

func browserCandidates() []string {
	var out []string
	for _, root := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), os.Getenv("LocalAppData")} {
		if root == "" {
			continue
		}
		out = append(out, filepath.Join(root, `Microsoft\Edge\Application\msedge.exe`), filepath.Join(root, `Google\Chrome\Application\chrome.exe`))
	}
	return append(out, "msedge.exe", "chrome.exe", "firefox.exe")
}

// deviceInfo describes the machine to the administrator who adopts it.
func deviceInfo() map[string]string {
	info := map[string]string{"platform": "windows/" + runtime.GOARCH, "model": os.Getenv("COMPUTERNAME")}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command",
		"$c=Get-CimInstance Win32_ComputerSystem; $o=Get-CimInstance Win32_OperatingSystem; $c.Manufacturer; $c.Model; $o.Caption + ' ' + $o.Version")
	quiet(cmd)
	if raw, err := cmd.Output(); err == nil {
		lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(string(raw)), "\r", ""), "\n")
		if len(lines) == 3 {
			info["manufacturer"], info["model"], info["os_version"] = strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1]), strings.TrimSpace(lines[2])
		}
	}
	return info
}

func systemLang() string {
	if names, err := windows.GetUserPreferredUILanguages(windows.MUI_LANGUAGE_NAME); err == nil && len(names) > 0 {
		return names[0]
	}
	return ""
}

// setSystemVolume: Windows has no small way for a program to set the output
// volume, so the players are turned down instead.
func setSystemVolume(percent int) bool { return false }

const runKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`

// setAutostart makes Windows start the player when the user signs in.
func setAutostart(on bool, flags *flag.FlagSet) error {
	var cmd *exec.Cmd
	if on {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		line := `"` + self + `"`
		for _, a := range startArgs(flags) {
			line += ` "` + strings.ReplaceAll(a, `"`, `\"`) + `"`
		}
		cmd = exec.Command("reg", "add", runKey, "/v", "ScreenherdPlayer", "/t", "REG_SZ", "/d", line, "/f")
	} else {
		cmd = exec.Command("reg", "delete", runKey, "/v", "ScreenherdPlayer", "/f")
	}
	quiet(cmd)
	if err := cmd.Run(); err != nil && on {
		return err
	}
	return nil
}
