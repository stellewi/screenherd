package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// prepare makes a helper program a group of its own that does not outlive the player.
func prepare(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
}

func adopt(cmd *exec.Cmd) {}

func quiet(cmd *exec.Cmd) {}

// killTree ends a helper program and whatever it started.
func killTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	for i := 0; i < 20; i++ {
		if syscall.Kill(-pid, 0) != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

// group is a started program together with everything it started.
type group struct{ cmd *exec.Cmd }

func startGroup(cmd *exec.Cmd) (*group, error) {
	prepare(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &group{cmd}, nil
}

// Wait returns once nothing of the group runs any more.
func (g *group) Wait() {
	_ = g.cmd.Wait()
	for syscall.Kill(-g.cmd.Process.Pid, 0) == nil {
		time.Sleep(500 * time.Millisecond)
	}
}

func (g *group) Kill() { killTree(g.cmd) }

// tracked tells whether Wait really knows when the whole group has ended.
func (g *group) tracked() bool { return true }

func lookPath(name string) string {
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return path
}

func isRoot() bool { return os.Geteuid() == 0 }

// alert: on Linux the terminal and the log have said it already.
func alert(msg string) {}

var lockFile *os.File

// lockData makes this the only player that uses the data directory.
func lockData(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, "player.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return true
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		_ = f.Close()
		return false
	}
	lockFile = f
	return true
}

func stopRunning(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }
