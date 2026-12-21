package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// findBrowser returns the browser that shows web pages: the one the user
// named, or the first known one that is installed.
func findBrowser(given string) string {
	if given != "" {
		if st, err := os.Stat(given); err == nil && !st.IsDir() {
			return given
		}
		return lookPath(given)
	}
	for _, c := range browserCandidates() {
		if filepath.IsAbs(c) {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				return c
			}
		} else if p := lookPath(c); p != "" {
			return p
		}
	}
	return ""
}

// browserArgs are the options that make a browser show one page and nothing
// of its own: full screen as a kiosk, or as a bare window.
func browserArgs(bin, page, profile string, kiosk bool, w, h int) []string {
	name := strings.ToLower(filepath.Base(bin))
	if strings.Contains(name, "firefox") {
		args := []string{"--no-remote", "--profile", profile}
		if kiosk {
			args = append(args, "--kiosk")
		}
		return append(args, page)
	}
	args := []string{"--user-data-dir=" + profile, "--no-first-run", "--no-default-browser-check", "--noerrdialogs",
		"--disable-infobars", "--disable-session-crashed-bubble", "--disable-features=Translate,TranslateUI",
		"--autoplay-policy=no-user-gesture-required", "--password-store=basic", "--check-for-update-interval=31536000"}
	if isRoot() {
		args = append(args, "--no-sandbox") // Chromium refuses to start as root otherwise
	}
	if !kiosk {
		return append(args, "--app="+page, "--window-size=1024,640")
	}
	if strings.Contains(name, "msedge") || strings.Contains(name, "microsoft-edge") {
		args = append(args, "--edge-kiosk-type=fullscreen")
	}
	if w > 0 && h > 0 { // a bare X screen has no window manager to make the window fill it
		args = append(args, "--window-position=0,0", "--window-size="+strconv.Itoa(w)+","+strconv.Itoa(h))
	}
	return append(args, "--kiosk", page)
}

// startBrowser opens a page. A browser is many processes, and the one that
// was started may hand over to another and end, so it is followed as a group.
func startBrowser(bin, page, profile string, kiosk bool, w, h int) (*group, error) {
	_ = os.MkdirAll(profile, 0o700)
	return startGroup(exec.Command(bin, browserArgs(bin, page, profile, kiosk, w, h)...))
}
