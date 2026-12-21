//go:build !bundle

package main

import "io/fs"

// bundled: this build carries no mpv; one is expected on the machine.
func bundled() fs.FS { return nil }
