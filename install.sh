#!/usr/bin/env bash
# Screenherd server installer for Linux (x86-64 and ARM64, systemd).
#
#   curl -fsSL https://raw.githubusercontent.com/stellewi/screenherd/main/install.sh | sudo bash
#
# It downloads the newest release, checks it against the release's SHA256SUMS,
# installs it as a systemd service and starts it. Running it again upgrades.
# It never touches the firewall. Read it first if you like; it is short.
set -euo pipefail

REPO="stellewi/screenherd"
BASE_URL="${SCREENHERD_DOWNLOAD_URL:-https://github.com/$REPO/releases/download}"
API_URL="${SCREENHERD_API_URL:-https://api.github.com/repos/$REPO/releases}"
INSTALL_URL="${SCREENHERD_INSTALL_URL:-https://raw.githubusercontent.com/$REPO/main/install.sh}"
MEDIAMTX_VERSION="v1.22.1"
MEDIAMTX_URL="${SCREENHERD_MEDIAMTX_URL:-https://github.com/bluenviron/mediamtx/releases/download}"

NAME=screenherd
PORT=8088
VERSION=""
ACTION=install
PURGE=0
CAMERA=ask # ask, 1 or 0
AUTOUPDATE=1
DRY=0
TMPDIR_TO_REMOVE=""
CAMERA_HINT=0
MISSING=()

if [ -t 1 ]; then B=$'\033[1m'; Y=$'\033[33m'; E=$'\033[31m'; R=$'\033[0m'; else B=""; Y=""; E=""; R=""; fi
say()  { printf '%s\n' "${B}==>${R} $*"; }
note() { printf '    %s\n' "$*"; }
warn() { printf '%s\n' "${Y}warning:${R} $*" >&2; }
die()  { printf '%s\n' "${E}error:${R} $*" >&2; exit 1; }
# run executes a command, or only shows it with --dry-run.
run()  { if [ "$DRY" = 1 ]; then printf '    [dry-run] %s\n' "$*"; else "$@"; fi; }

usage() {
	cat <<EOF
Screenherd server installer

Usage: install.sh [options]

  --version X.Y.Z        install that release instead of the newest
  --port N               port of the panel (default 8088)
  --camera-support       also install the helper programs camera walls and browsers
                         on the server need (apt-based systems: ffmpeg, Xvfb, xdotool,
                         MediaMTX and Chrome or Chromium). Without this option or
                         --no-camera-support you are asked, when helpers are missing.
  --no-camera-support    do not install them
  --no-auto-update       do not set up one-click updates from the panel (and remove
                         them if an earlier run set them up). The panel still tells
                         you when a newer version exists.
  --uninstall            remove the service and the program; the data stays
  --purge                with --uninstall: also delete the data and the user
  --dry-run              show what would be done, change nothing
  -h, --help             this text

Advanced: --name NAME changes the name of the service, user, program and data
folder (default screenherd), to run a second copy next to the first.
Environment: SCREENHERD_DOWNLOAD_URL, SCREENHERD_API_URL and SCREENHERD_INSTALL_URL point at a mirror.
EOF
}

parse_args() {
	while [ $# -gt 0 ]; do
		case "$1" in
		--version) [ $# -ge 2 ] || die "--version needs a number, for example --version 0.3.3"; VERSION="${2#v}"; shift 2 ;;
		--version=*) VERSION="${1#--version=}"; VERSION="${VERSION#v}"; shift ;;
		--port) [ $# -ge 2 ] || die "--port needs a number"; PORT="$2"; shift 2 ;;
		--port=*) PORT="${1#--port=}"; shift ;;
		--name) [ $# -ge 2 ] || die "--name needs a name"; NAME="$2"; shift 2 ;;
		--name=*) NAME="${1#--name=}"; shift ;;
		--camera-support | --with-camera-support) CAMERA=1; shift ;;
		--no-camera-support) CAMERA=0; shift ;;
		--no-auto-update) AUTOUPDATE=0; shift ;;
		--uninstall) ACTION=uninstall; shift ;;
		--purge) PURGE=1; shift ;;
		--dry-run) DRY=1; shift ;;
		-h | --help) usage; exit 0 ;;
		*) usage >&2; die "unknown option: $1" ;;
		esac
	done
	[[ "$NAME" =~ ^[a-z][a-z0-9_-]{0,31}$ ]] || die "the name must be lowercase letters, digits, - or _ (got: $NAME)"
	[[ "$PORT" =~ ^[0-9]+$ ]] && [ "$PORT" -ge 1 ] && [ "$PORT" -le 65535 ] || die "the port must be a number from 1 to 65535 (got: $PORT)"
	[ -z "$VERSION" ] || [[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.]+)?$ ]] || die "the version must look like 0.3.3 (got: $VERSION)"
	BIN="/usr/local/bin/$NAME"
	DATA="/var/lib/$NAME"
	UNIT="/etc/systemd/system/$NAME.service"
	UPD_SERVICE="/etc/systemd/system/$NAME-update.service"
	UPD_PATH="/etc/systemd/system/$NAME-update.path"
	UPD_LIB="/usr/local/lib/$NAME"
	UPD_HELPER="$UPD_LIB/update.sh"
}

# ---- helpers

fetch() { # url file
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --retry 3 --connect-timeout 15 -o "$2" "$1"
	else
		wget -q --tries=3 --timeout=15 -O "$2" "$1"
	fi
}

fetch_text() { # url
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --retry 3 --connect-timeout 15 "$1"
	else
		wget -q --tries=3 --timeout=15 -O - "$1"
	fi
}

sha256_of() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'; else shasum -a 256 "$1" | awk '{print $1}'; fi
}

# verify FILE SUMS-FILE NAME: FILE must have the hash SUMS-FILE lists for NAME.
verify() {
	local want got
	want=$(awk -v f="$3" '{n=$2; sub(/^\*/, "", n); if (n == f) {print $1; exit}}' "$2")
	[ -n "$want" ] || die "$3 is not in the list of checksums; the download is not what was expected"
	got=$(sha256_of "$1")
	[ "$want" = "$got" ] || die "the checksum of $3 does not match (wanted $want, got $got); the download is damaged"
}

have_systemd() { [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; }

detect_arch() {
	case "$(uname -m)" in
	x86_64 | amd64) ARCH=amd64 ;;
	aarch64 | arm64) ARCH=arm64 ;;
	*) die "there is no server build for $(uname -m); only x86-64 and ARM64 are built (you can compile it, see the README)" ;;
	esac
}

preflight() {
	[ "$(uname -s)" = Linux ] || die "this installer is for Linux"
	if [ "$DRY" = 0 ] && [ "$(id -u)" != 0 ]; then
		die "run it as root: curl -fsSL https://raw.githubusercontent.com/$REPO/main/install.sh | sudo bash"
	fi
	command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1 || die "curl or wget is needed"
	command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1 || die "sha256sum is needed"
	command -v install >/dev/null 2>&1 || die "the install command (coreutils) is needed"
}

resolve_version() {
	[ -z "$VERSION" ] || return 0
	local tag
	# the newest release, pre-releases included
	tag=$(fetch_text "$API_URL?per_page=1" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1) || true
	[ -n "$tag" ] || die "could not find the newest release at $API_URL. Name one with --version, for example --version 0.3.3"
	VERSION="${tag#v}"
}

# ---- install

install_server() {
	local asset="screenherd-server-$VERSION-linux-$ARCH" tmp old="" was_active=0
	say "Screenherd $VERSION for Linux $ARCH"
	tmp=$(mktemp -d)
	TMPDIR_TO_REMOVE="$tmp"
	trap 'rm -rf "${TMPDIR_TO_REMOVE:-}"' EXIT
	if [ "$DRY" = 1 ]; then
		note "[dry-run] download $BASE_URL/v$VERSION/$asset and check it against SHA256SUMS"
	else
		say "Downloading"
		fetch "$BASE_URL/v$VERSION/$asset" "$tmp/$asset" || die "could not download $BASE_URL/v$VERSION/$asset (is $VERSION a release with a server build?)"
		fetch "$BASE_URL/v$VERSION/SHA256SUMS" "$tmp/SHA256SUMS" || die "could not download the checksums of $VERSION"
		verify "$tmp/$asset" "$tmp/SHA256SUMS" "$asset"
		note "checksum ok"
	fi

	if [ -x "$BIN" ]; then
		old=$("$BIN" -version 2>/dev/null || true)
		say "Upgrading ${old:+from $old }to $VERSION"
	fi
	if have_systemd && systemctl is-active --quiet "$NAME" 2>/dev/null; then
		was_active=1
		say "Stopping the running service for a moment"
		run systemctl stop "$NAME"
	fi

	say "Installing $BIN"
	if [ "$DRY" = 1 ]; then
		note "[dry-run] install -m 755 <download> $BIN"
	else
		install -m 755 "$tmp/$asset" "$BIN.new"
		mv -f "$BIN.new" "$BIN"
	fi

	if ! id -u "$NAME" >/dev/null 2>&1; then
		say "Creating the user $NAME"
		run useradd --system --user-group --home-dir "$DATA" --shell "$(command -v nologin || echo /usr/sbin/nologin)" "$NAME"
	fi
	run install -d -o "$NAME" -g "$NAME" -m 750 "$DATA"

	if ! have_systemd; then
		warn "this system does not run systemd, so no service was set up"
		note "start it yourself:  sudo -u $NAME $BIN -listen :$PORT -data $DATA"
		return 0
	fi

	if [ -f "$UNIT" ]; then
		note "keeping the existing $UNIT"
		[ "$PORT" = 8088 ] || warn "--port was ignored because the service already exists; edit $UNIT to change it"
	else
		say "Writing $UNIT"
		if [ "$DRY" = 1 ]; then
			note "[dry-run] a systemd unit that runs $BIN -listen :$PORT -data $DATA as $NAME"
		else
			cat >"$UNIT" <<EOF
[Unit]
Description=Screenherd server
After=network-online.target
Wants=network-online.target

[Service]
User=$NAME
Group=$NAME
# Camera walls and browsers on the server are served by a relay on -rtsp-listen
# (default :8554); screens must be able to reach that port.
ExecStart=$BIN -listen :$PORT -data $DATA
Restart=always
RestartSec=3
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=$DATA

[Install]
WantedBy=multi-user.target
EOF
		fi
	fi
	run systemctl daemon-reload
	if [ "$was_active" = 1 ]; then
		run systemctl start "$NAME"
	else
		run systemctl enable --now "$NAME"
	fi
	[ "$DRY" = 1 ] || wait_healthy
}

wait_healthy() {
	local port i
	port=$(sed -n 's/^ExecStart=.* -listen [^ ]*:\([0-9][0-9]*\) .*/\1/p' "$UNIT" | head -n 1)
	port="${port:-$PORT}"
	say "Waiting for the server"
	for i in $(seq 1 30); do
		if fetch_text "http://127.0.0.1:$port/healthz" 2>/dev/null | grep -q '^ok'; then
			PORT="$port"
			note "it answers on port $port"
			return 0
		fi
		sleep 1
	done
	warn "the server did not answer on port $port in 30 seconds"
	note "see why with:  journalctl -u $NAME -n 30 --no-pager"
	exit 1
}

# camera_missing fills MISSING with the helper programs that are not installed.
camera_missing() {
	local c
	MISSING=()
	for c in mediamtx ffmpeg Xvfb xdotool; do command -v "$c" >/dev/null 2>&1 || MISSING+=("$c"); done
	for c in google-chrome-stable google-chrome chromium chromium-browser; do
		command -v "$c" >/dev/null 2>&1 && return 0
	done
	MISSING+=("a browser")
}

# decide_camera settles CAMERA (ask, 1 or 0) before anything is installed.
decide_camera() {
	camera_missing
	if [ "${#MISSING[@]}" = 0 ]; then
		CAMERA=0
		return 0
	fi
	[ "$CAMERA" = ask ] || return 0
	if [ "$DRY" = 1 ]; then
		note "[dry-run] would ask whether to install the camera helpers (missing: ${MISSING[*]})"
		CAMERA=0
		return 0
	fi
	if (exec </dev/tty) 2>/dev/null; then
		printf '\n%s\n' "Camera walls and browsers on the server need helper programs. Missing: ${MISSING[*]}." >/dev/tty
		printf '%s' "Install them now (about 400 MB; ffmpeg, Xvfb, xdotool, MediaMTX, Chrome or Chromium)? [Y/n] " >/dev/tty
		local answer=""
		read -r answer </dev/tty || true
		case "$answer" in n | N | no | No | NO) CAMERA=0 ;; *) CAMERA=1 ;; esac
	else
		CAMERA=0
		CAMERA_HINT=1
	fi
}

install_camera_support() {
	say "Camera walls and browsers: helper programs (missing: ${MISSING[*]})"
	if ! command -v apt-get >/dev/null 2>&1; then
		warn "this is not an apt-based system; install ffmpeg (with libx264), Xvfb, xdotool, MediaMTX and Chrome or Chromium yourself"
		return 0
	fi
	local pkgs=() want_browser=0 ubuntu=0 tmp="" c
	for c in "${MISSING[@]}"; do
		case "$c" in
		ffmpeg) pkgs+=(ffmpeg) ;;
		Xvfb) pkgs+=(xvfb) ;;
		xdotool) pkgs+=(xdotool) ;;
		"a browser") want_browser=1 ;;
		esac
	done
	# the on-screen labels of a camera wall need a font
	ls /usr/share/fonts/truetype/dejavu/DejaVuSans.ttf /usr/share/fonts/truetype/liberation/LiberationSans-Regular.ttf >/dev/null 2>&1 || pkgs+=(fonts-dejavu-core)
	if [ "$want_browser" = 1 ]; then
		# Ubuntu's "chromium" package only fetches a snap, which a service cannot use; Debian has a real one.
		# shellcheck disable=SC1091
		case " $(. /etc/os-release 2>/dev/null; echo "${ID:-} ${ID_LIKE:-}") " in *" ubuntu "*) ubuntu=1 ;; esac
		if [ "$ubuntu" = 0 ] && apt-cache policy chromium 2>/dev/null | grep -q 'Candidate: [^(]'; then
			pkgs+=(chromium)
			want_browser=0
		elif [ "$ARCH" != amd64 ]; then
			warn "no browser was installed: Google offers Chrome for x86-64 only, and Ubuntu's Chromium is a snap. Install a Chromium that is not a snap yourself."
			want_browser=0
		fi
	fi
	if [ "$DRY" = 1 ]; then
		[ "${#pkgs[@]}" = 0 ] || note "[dry-run] apt-get update && apt-get install -y ${pkgs[*]}"
		[ "$want_browser" = 0 ] || note "[dry-run] download Google Chrome from dl.google.com and apt-get install it"
	else
		export DEBIAN_FRONTEND=noninteractive
		apt-get update -qq || warn "apt-get update failed; going on with the package lists as they are"
		[ "${#pkgs[@]}" = 0 ] || apt-get install -y "${pkgs[@]}"
		if [ "$want_browser" = 1 ]; then
			say "Google Chrome (from dl.google.com; it also adds Google's apt repository for updates)"
			tmp=$(mktemp -d)
			fetch "https://dl.google.com/linux/direct/google-chrome-stable_current_amd64.deb" "$tmp/chrome.deb" || die "could not download Google Chrome"
			dpkg-deb --info "$tmp/chrome.deb" >/dev/null 2>&1 || die "what was downloaded is not a Chrome package"
			apt-get install -y "$tmp/chrome.deb"
			rm -rf "$tmp"
		fi
	fi
	if printf '%s\n' "${MISSING[@]}" | grep -qx mediamtx; then
		if [ "$DRY" = 1 ]; then
			note "[dry-run] download MediaMTX $MEDIAMTX_VERSION for $ARCH and install it as /usr/local/bin/mediamtx"
		else
			local tarball="mediamtx_${MEDIAMTX_VERSION}_linux_${ARCH}.tar.gz"
			tmp=$(mktemp -d)
			fetch "$MEDIAMTX_URL/$MEDIAMTX_VERSION/$tarball" "$tmp/$tarball" || die "could not download MediaMTX $MEDIAMTX_VERSION"
			fetch "$MEDIAMTX_URL/$MEDIAMTX_VERSION/checksums.sha256" "$tmp/checksums.sha256" || die "could not download the MediaMTX checksums"
			verify "$tmp/$tarball" "$tmp/checksums.sha256" "$tarball"
			tar -xzf "$tmp/$tarball" -C "$tmp" mediamtx
			install -m 755 "$tmp/mediamtx" /usr/local/bin/mediamtx
			rm -rf "$tmp"
			note "MediaMTX $MEDIAMTX_VERSION installed"
		fi
	fi
	# the server looks for its helpers when it starts
	if [ "$DRY" = 0 ] && have_systemd; then systemctl restart "$NAME" 2>/dev/null || true; fi
}

# ---- one-click updates from the panel
#
# The server runs as an ordinary user and cannot replace its own program. So the
# panel only writes a file ($DATA/update-request) holding a version number. A
# systemd path unit notices it and starts a small root-owned script, which checks
# that the request really is a version number, fetches this installer and runs it
# for that version. Releases are checked against SHA256SUMS as always. The script
# reports how it went in /run/NAME-update/status, which only root can write.

write_updater_helper() { # file
	local t
	IFS= read -r -d '' t <<'HELPER' || true
#!/bin/bash
# Installed by Screenherd's install.sh. Started by systemd, as root, when the
# panel asks for an update. It only ever installs a released version number.
set -u
NAME="@NAME@"
DATA="@DATA@"
INSTALL_URL="@INSTALL_URL@"
REQ="$DATA/update-request"
REPORT="/run/$NAME-update/status"

report() { printf '%s\n' "$1" >"$REPORT.new" && chmod 644 "$REPORT.new" && mv -f "$REPORT.new" "$REPORT"; }
fail() {
	report "failed: $1"
	systemctl is-active --quiet "$NAME" || systemctl start "$NAME" || true
	exit 1
}

[ -e "$REQ" ] || [ -L "$REQ" ] || exit 0
ver=""
if [ -f "$REQ" ] && [ ! -L "$REQ" ]; then ver=$(head -c 64 "$REQ" | tr -d '[:space:]'); fi
report "running: starting"
rm -f -- "$REQ" 2>/dev/null || rmdir -- "$REQ" 2>/dev/null || true
[[ "$ver" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || fail "the request was not a version number"

tmp=$(mktemp -d) || fail "no room for a temporary folder"
trap 'rm -rf "$tmp"' EXIT
report "running: downloading the installer"
if command -v curl >/dev/null 2>&1; then
	curl -fsSL --retry 2 --connect-timeout 15 --max-time 180 "$INSTALL_URL" -o "$tmp/install.sh" || fail "could not download the installer"
else
	wget -q -O "$tmp/install.sh" "$INSTALL_URL" || fail "could not download the installer"
fi
report "running: installing $ver"
# The installer is told where it came from, so that it writes this script again with the same address.
if ! SCREENHERD_INSTALL_URL="$INSTALL_URL" bash "$tmp/install.sh" --name "$NAME" --version "$ver" --no-camera-support >"$tmp/log" 2>&1; then
	clean=$(sed 's/\x1b\[[0-9;]*m//g' "$tmp/log" | grep -v '^[[:space:]]*$')
	msg=$(printf '%s\n' "$clean" | grep -i '^error' | tail -n 1 | cut -c1-300)
	[ -n "$msg" ] || msg=$(printf '%s\n' "$clean" | tail -n 2 | tr '\n' ' ' | cut -c1-300)
	fail "${msg:-the installer stopped}"
fi
report "done: $ver"
HELPER
	t="${t//@NAME@/"$NAME"}"
	t="${t//@DATA@/"$DATA"}"
	t="${t//@INSTALL_URL@/"$INSTALL_URL"}"
	printf '%s\n' "$t" >"$1"
}

setup_updater() {
	have_systemd || return 0
	if [ "$AUTOUPDATE" != 1 ]; then
		remove_updater
		return 0
	fi
	say "Setting up one-click updates from the panel"
	if [ "$DRY" = 1 ]; then
		note "[dry-run] $UPD_HELPER, $NAME-update.service and $NAME-update.path (watches $DATA/update-request)"
		return 0
	fi
	install -d -m 755 "$UPD_LIB"
	write_updater_helper "$UPD_HELPER.new"
	chmod 755 "$UPD_HELPER.new"
	mv -f "$UPD_HELPER.new" "$UPD_HELPER" # a new file, so a running copy is not disturbed
	cat >"$UPD_SERVICE.new" <<EOF
[Unit]
Description=Update Screenherd ($NAME), asked for in its panel

[Service]
Type=oneshot
RuntimeDirectory=$NAME-update
RuntimeDirectoryMode=0755
RuntimeDirectoryPreserve=yes
EnvironmentFile=-/etc/default/$NAME-update
ExecStart=$UPD_HELPER
TimeoutStartSec=900
EOF
	cat >"$UPD_PATH.new" <<EOF
[Unit]
Description=Watch for an update asked for in the Screenherd ($NAME) panel

[Path]
PathExists=$DATA/update-request
Unit=$NAME-update.service

[Install]
WantedBy=multi-user.target
EOF
	mv -f "$UPD_SERVICE.new" "$UPD_SERVICE"
	mv -f "$UPD_PATH.new" "$UPD_PATH"
	printf '/run/%s-update/status\n' "$NAME" >"$DATA/.update-enabled"
	chmod 644 "$DATA/.update-enabled"
	systemctl daemon-reload
	systemctl enable --now "$NAME-update.path" >/dev/null 2>&1 || warn "could not start $NAME-update.path; the panel will show the command to update by hand"
	note "the Updates page in the panel can now update this server in one click"
}

remove_updater() {
	if [ -f "$UPD_PATH" ] || [ -f "$UPD_SERVICE" ] || [ -f "$UPD_HELPER" ]; then
		say "Removing one-click updates"
		run systemctl disable --now "$NAME-update.path" 2>/dev/null || true
		run rm -f "$UPD_PATH" "$UPD_SERVICE" "$UPD_HELPER" "$DATA/.update-enabled" "/etc/default/$NAME-update"
		run rmdir "$UPD_LIB" 2>/dev/null || true
		run systemctl daemon-reload
	fi
}

summary() {
	local ip
	ip=$(hostname -I 2>/dev/null | awk '{print $1}') || true
	ip="${ip:-<this machine>}"
	cat <<EOF

${B}Screenherd is running.${R}

  1. Open  http://$ip:$PORT/  in a browser and create the administrator account.
     That page is open to anyone who can reach it until the account exists.
  2. Install a player on each screen and point it at  $ip:$PORT
     (https://github.com/$REPO#install).

  Forgot a password?   sudo $NAME user reset NAME
  Logs:                journalctl -u $NAME -f
  Upgrade:             the Updates page in the panel, or run this installer again
  Remove:              install.sh --uninstall   (add --purge to delete the data too)
EOF
	if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -qi '^Status: active'; then
		printf '\n%s\n' "${Y}ufw is active.${R} This installer does not change it. Let your screens in with:"
		note "sudo ufw allow $PORT/tcp"
		[ "$CAMERA" != 1 ] || note "sudo ufw allow 8554/tcp"
	else
		printf '\n  Open port %s/tcp to your screens%s.\n' "$PORT" "$([ "$CAMERA" != 1 ] || echo ' (and 8554/tcp for camera walls)')"
	fi
	printf '  The panel speaks plain HTTP; put a reverse proxy with TLS in front if it leaves your network.\n'
	if [ "$CAMERA_HINT" = 1 ]; then
		printf '\n  Camera walls and browsers on the server are off until their helper programs (%s) are installed.\n' "${MISSING[*]}"
		printf '  Run the installer again with --camera-support to install them.\n'
	fi
}

uninstall_server() {
	say "Removing Screenherd ($NAME)"
	if have_systemd; then
		remove_updater
		run systemctl disable --now "$NAME" 2>/dev/null || true
		run rm -f "$UNIT"
		run systemctl daemon-reload
	fi
	run rm -f "$BIN"
	if [ "$PURGE" = 1 ]; then
		run rm -rf "$DATA"
		if id -u "$NAME" >/dev/null 2>&1; then run userdel "$NAME" 2>/dev/null || true; fi
		note "the data and the user are gone"
	else
		note "the data in $DATA was kept (add --purge to delete it)"
	fi
}

main() {
	parse_args "$@"
	preflight
	if [ "$ACTION" = uninstall ]; then
		uninstall_server
		return 0
	fi
	detect_arch
	resolve_version
	decide_camera
	install_server
	setup_updater
	[ "$CAMERA" != 1 ] || install_camera_support
	[ "$DRY" = 1 ] || summary
}

[ -n "${SCREENHERD_INSTALL_NO_MAIN:-}" ] || main "$@"
