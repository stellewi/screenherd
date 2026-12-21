#!/bin/bash
# Builds the desktop player for every platform it runs on, into dist/.
# Usage: [MPV_WINDOWS_AMD64=/folder/with/mpv.exe] tools/build-players.sh [output directory]
set -e
cd "$(dirname "$0")/../player"
OUT=${1:-../dist}
mkdir -p "$OUT"
V=$(sed -n 's/^const version = "\(.*\)"$/\1/p' main.go)
export CGO_ENABLED=0 GOFLAGS=-mod=mod
build(){ # GOOS GOARCH GOARM name
  local ld="-s -w"
  [ "$1" = windows ] && ld="$ld -H=windowsgui" # no console window on a screen
  GOOS=$1 GOARCH=$2 GOARM=$3 go build -trimpath -ldflags "$ld" -o "$OUT/$4" .
  echo "built $4"
}
build linux   amd64 "" screenherd-player-$V-linux-amd64
build linux   arm64 "" screenherd-player-$V-linux-arm64
build linux   arm   7  screenherd-player-$V-linux-armv7
build windows amd64 "" screenherd-player-$V-windows-amd64.exe
build windows arm64 "" screenherd-player-$V-windows-arm64.exe
# A portable Windows player with mpv inside it: one file to carry around.
# MPV_WINDOWS_AMD64 names a folder that holds mpv.exe (and the DLLs to go with it).
if [ -n "${MPV_WINDOWS_AMD64:-}" ]; then
  rm -rf bundle; mkdir bundle
  cp "$MPV_WINDOWS_AMD64"/mpv.exe bundle/
  cp "$MPV_WINDOWS_AMD64"/*.dll bundle/ 2>/dev/null || true
  GOOS=windows GOARCH=amd64 go build -tags bundle -trimpath -ldflags "-s -w -H=windowsgui" -o "$OUT/screenherd-player-$V-windows-amd64-portable.exe" .
  rm -rf bundle
  echo "built screenherd-player-$V-windows-amd64-portable.exe"
fi
( cd "$OUT" && sha256sum screenherd-player-$V-* > screenherd-player-$V.sha256 )
