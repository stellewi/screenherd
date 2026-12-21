package main

import (
	"io"
	"os"
	"strconv"
	"time"

	"github.com/Microsoft/go-winio"
)

const exeSuffix = ".exe"

func ipcPath(name string) string {
	return `\\.\pipe\screenherd-` + name + "-" + strconv.Itoa(os.Getpid())
}

func ipcDial(path string) (io.ReadWriteCloser, error) {
	timeout := 2 * time.Second
	return winio.DialPipe(path, &timeout)
}
