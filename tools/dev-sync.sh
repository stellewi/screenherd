#!/bin/bash
# Development helper: copy the working tree to the build host and build the server there.
# Usage: tools/dev-sync.sh <ssh-target>   (run from the repository root)
set -e
T=${1:?ssh target}; shift
tar -czf - --exclude=.git --exclude='android/build' --exclude='android/*/build' --exclude='android/.gradle' --exclude='server/go.sum.tmp' . | ssh "$@" "$T" 'mkdir -p /opt/screenherd-src && tar -xzf - --no-same-owner -m -C /opt/screenherd-src'
