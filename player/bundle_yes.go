//go:build bundle

package main

import (
	"embed"
	"io/fs"
)

// The portable build carries mpv inside it. tools/build-players.sh puts the
// files for the platform being built into bundle/ before it compiles.
//
//go:embed bundle/*
var bundleFiles embed.FS

func bundled() fs.FS {
	sub, err := fs.Sub(bundleFiles, "bundle")
	if err != nil {
		return nil
	}
	return sub
}
