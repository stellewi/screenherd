#!/bin/bash
# Build the server for Linux (x86-64 and ARM64) into the folder given as the
# first argument (default: dist/). Needs Go; no C compiler.
set -e
cd "$(dirname "$0")/../server"
OUT=${1:-../dist}; mkdir -p "$OUT"
V=$(sed -n 's/^var version = "\(.*\)"/\1/p' main.go)
for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w" -o "$OUT/screenherd-server-$V-linux-$arch" .
  echo "built screenherd-server-$V-linux-$arch"
done
