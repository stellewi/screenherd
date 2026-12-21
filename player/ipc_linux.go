package main

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const exeSuffix = ""

// ipcPath is where an mpv listens. A socket's path must be short, so it is
// kept in the runtime directory and not next to the settings.
func ipcPath(name string) string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	path := filepath.Join(dir, "screenherd-"+name+"-"+strconv.Itoa(os.Getpid())+".sock")
	_ = os.Remove(path)
	return path
}

func ipcDial(path string) (io.ReadWriteCloser, error) {
	return net.DialTimeout("unix", path, 2*time.Second)
}
