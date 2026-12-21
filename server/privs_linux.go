package main

import (
	"fmt"
	"os"
	"syscall"
)

// dropToOwner makes a command run by root continue as the owner of the
// database, so the files it creates next to it do not end up readable only by
// root and break the service.
func dropToOwner(path string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid == 0 {
		return nil
	}
	if err := syscall.Setgroups([]int{}); err != nil {
		return fmt.Errorf("dropping privileges: %w", err)
	}
	if err := syscall.Setgid(int(st.Gid)); err != nil {
		return fmt.Errorf("dropping privileges: %w", err)
	}
	if err := syscall.Setuid(int(st.Uid)); err != nil {
		return fmt.Errorf("dropping privileges: %w", err)
	}
	return nil
}
