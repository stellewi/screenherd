package main

import (
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// portableData is the folder a portable player keeps next to itself.
const portableData = "screenherd-player-data"

// defaultData is where the player keeps its things when it was not told: a
// folder next to the program if there is one, or if mpv is built into the
// program (then it is one file that is carried around, and what it needs
// travels with it); the user's configuration directory otherwise.
func defaultData() string {
	if self, err := os.Executable(); err == nil {
		beside := filepath.Join(filepath.Dir(self), portableData)
		if st, err := os.Stat(beside); err == nil && st.IsDir() {
			return beside
		}
		if bundled() != nil && os.MkdirAll(beside, 0o700) == nil {
			probe := filepath.Join(beside, ".write")
			if os.WriteFile(probe, nil, 0o600) == nil {
				_ = os.Remove(probe)
				return beside
			}
		}
	}
	base, err := os.UserConfigDir()
	if err != nil {
		base = "."
	}
	return filepath.Join(base, "screenherd-player")
}

// unpackBundled puts the mpv that is built into this program into the data
// directory and returns where it is; "" when none is built in. It is unpacked
// once and again only when the program carries another one.
func unpackBundled(dir string) string {
	files := bundled()
	if files == nil {
		return ""
	}
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return ""
	}
	target := filepath.Join(dir, "mpv")
	var stamp []string
	for _, e := range entries {
		if info, err := e.Info(); err == nil && !e.IsDir() {
			stamp = append(stamp, fmt.Sprintf("%s %d", e.Name(), info.Size()))
		}
	}
	want := version + "\n" + strings.Join(stamp, "\n")
	mpv := filepath.Join(target, "mpv"+exeSuffix)
	if have, err := os.ReadFile(filepath.Join(target, ".bundle")); err == nil && string(have) == want {
		if _, err := os.Stat(mpv); err == nil {
			return mpv
		}
	}
	log.Print("unpacking the built-in mpv")
	if err := os.MkdirAll(target, 0o700); err != nil {
		log.Printf("unpack: %v", err)
		return ""
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if err := unpackFile(files, e.Name(), filepath.Join(target, e.Name())); err != nil {
			log.Printf("unpack %s: %v", e.Name(), err)
			return ""
		}
	}
	_ = os.WriteFile(filepath.Join(target, ".bundle"), []byte(want), 0o600)
	return mpv
}

func unpackFile(files fs.FS, name, to string) error {
	in, err := files.Open(name)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := to + ".part"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, to)
}
