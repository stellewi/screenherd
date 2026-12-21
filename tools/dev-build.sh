#!/bin/bash
# Development helper, run on the build host: vet, build and (re)start the server.
set -e
cd /opt/screenherd-src/server
export CGO_ENABLED=0 GOFLAGS=-mod=mod GOCACHE=/opt/build-dl/gocache GOPATH=/opt/build-dl/gopath
go vet ./...
go test ./...
go build -trimpath -ldflags "-s -w" -o /opt/screenherd-src/screenherd .
id screenherd >/dev/null 2>&1 || useradd --system --home /var/lib/screenherd --shell /usr/sbin/nologin screenherd
install -d -o screenherd -g screenherd -m 750 /var/lib/screenherd
install -m 644 /opt/screenherd-src/deploy/screenherd.service /etc/systemd/system/screenherd.service
systemctl daemon-reload
systemctl stop screenherd.service 2>/dev/null || true
install -m 755 /opt/screenherd-src/screenherd /usr/local/bin/screenherd
systemctl enable -q --now screenherd.service
sleep 1
systemctl is-active screenherd.service
journalctl -u screenherd.service --no-pager -n 3 | cut -c40-200
