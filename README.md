# Screenherd

Control what every screen shows, from one self-hosted server.

Install the player on an Android TV, a PC or a Raspberry Pi, type your server's
address, and the screen shows a pairing code. Adopt it in the web panel, give it a name and a location,
and from then on the server decides what the screen displays. Screens can be
grouped so that a whole room shows the same thing.

**Status: early development.** What is listed below works end to end; the rest
is planned. Expect breaking changes until 1.0.

## What works today

- Web panel (English and Indonesian) with a first-run setup page
- Pairing: a new screen shows a code, an administrator adopts it with that code
- A screen that should not be here is rejected (it goes back to asking for a
  server) or blocked (it cannot ask this server again until it is unblocked)
- Screen records: name, location, notes and a photo of where the screen is mounted
- Groups: screens in a group show the group's content unless given their own
- Content types: a live stream (RTSP, HLS or another URL the player can open),
  a web page, a playlist, a camera wall, a browser on the server, a schedule,
  or nothing
- Camera walls: the server fetches each camera once and composes a grid of up
  to 5 × 5 into one 1080p stream, so a low-end TV decodes one video instead of
  sixteen. A camera without signal becomes a labelled cell; the others keep
  running. Camera addresses and passwords never leave the server
- Cameras are found for you: enter an NVR, DVR or IP camera once (address, RTSP
  port, account, stream path, with the paths of Hikvision and Dahua devices
  built in) and press Fetch cameras. The server asks the device which channels
  carry video and shows a picture of each; you only name them. It stops at the
  first refused password, so a typing mistake does not lock the account
- Browser on the server: a page that needs a sign-in is opened in a browser on
  the server. An administrator works it from the panel (click, type, sign in)
  and screens get its picture; the session stays in a profile on the server
- Media library: upload videos, pictures and music in the panel
- Playlists: videos and pictures in a loop, optionally with background music.
  A screen downloads the files once and plays them from its own storage, so a
  playlist survives a network outage
- Schedules: content that shows other content by the clock, for example the
  cameras from 06:00 until 18:00 and a video through the night, per weekday and
  in a time zone of its own. The server switches the screens when a slot begins
  or ends; a screen that is offline at that moment keeps what it was showing.
  A slot can also say what audio plays and how loud, so the music changes with
  the hour, or stops for the night
- Audio and volume: a screen or a group can play audio besides its picture,
  such as music on an information board in a hotel lobby: tracks from the media
  library in a loop (in order or shuffled), or a stream from the internet. The
  panel also sets how loud each screen is. The tracks are stored on the screen,
  so the music survives a network outage. Whoever plays music in a public place
  usually needs a licence for it; that is the operator's business, not something
  Screenherd can check
- Changes reach the screens within about a second (long polling)
- The player keeps showing the last content while the server is unreachable,
  and can open itself when the TV starts
- Players for Android TV, and for Linux, Raspberry Pi and Windows (x86-64 and
  ARM). The desktop player drives mpv and the machine's own browser; see
  [`player/README.md`](player/README.md) for what has been tested on which
  hardware

## Planned

- HTTPS, more than one administrator, Docker image
- Packages and an installer for the desktop player

## Layout

| Path | What |
|---|---|
| `server/` | The server: Go, SQLite, server-rendered panel on AdminLTE |
| `android/` | The player for Android TV: Kotlin and Media3 |
| `player/` | The player for Linux, Raspberry Pi and Windows: Go, driving mpv and a browser |
| `docs/protocol.md` | The protocol between a player and the server |
| `deploy/` | A systemd unit for the server |
| `tools/` | Development helpers and the end-to-end smoke test |

## Run the server

Requires Go 1.26 or later. No C compiler is needed.

```sh
cd server
CGO_ENABLED=0 go build -o screenherd .
./screenherd -listen :8088 -data ./data
```

`-max-upload-mb` sets the largest media file the panel accepts (default 2048).
If `ffprobe` is installed, the library also shows the length and resolution of
uploaded files; nothing else depends on it.

### Camera walls and browsers on the server

These two content types are composed by helper programs. The server finds them
on `PATH` when it starts and runs them itself; without them it works as before
and the panel says what is missing.

| Feature | Needs |
|---|---|
| Camera walls | [MediaMTX](https://github.com/bluenviron/mediamtx) (`mediamtx`) and `ffmpeg` with libx264 |
| Browsers on the server | the two above, plus `Xvfb`, `xdotool` and Chromium or Chrome (`chromium`, `chromium-browser`, `google-chrome-stable` or `google-chrome`) |

Screens fetch these streams from the relay over RTSP on its own port:

- `-rtsp-listen` is where the relay listens (default `:8554`). Open this port
  to the screens.
- `-rtsp-public` is the address screens are told to use, for example
  `rtsp://signage.example.com:8554`. By default it is the host a screen
  reached the server at, with the relay's port.
- `-max-browsers` limits the browsers the server keeps open (default 4). Each
  takes roughly 400 MB of memory.

A stream can only be read with a key the server hands to adopted screens, and
only the server itself can publish. The video itself is not encrypted: use a
private network or a VPN between server and screens if that matters.

As a guide, one 4 × 4 wall at 1080p and 20 frames per second takes a little
over one core of a 2014 Xeon, and a browser about a third of a core. A wall is
only composed while an online screen shows it.

Run the server as an ordinary account, as the systemd unit in `deploy/` does:
the browser refuses to start as root. Its display is locked with a cookie and
it is driven over a private pipe, so other accounts on the server cannot watch
or steer a signed-in page. Fonts decide what it can draw: install a CJK or
emoji font package on the server if your pages need one.

Open `http://<server>:8088/` and create the administrator account. The setup
page is only available until the first account exists.

The server speaks plain HTTP. Until HTTPS support lands, put it behind a
reverse proxy that terminates TLS if the panel is reachable from an untrusted
network.

To check a build end to end (needs `curl`, `jq` and `bc`):

```sh
tools/smoke-test.sh ./server/screenherd
```

The server's unit tests run with `go test ./...` in `server/`.

Where the helper programs are installed it also exercises camera walls and a
browser on the server; run it as an ordinary account then, not as root.

## Build the Android player

Requires JDK 17 or later, the Android SDK (platform 36, build-tools 37.0.0)
and Gradle 9.

```sh
cd android
echo "sdk.dir=/path/to/android-sdk" > local.properties
gradle :app:assembleDebug
```

Install `app/build/outputs/apk/debug/app-debug.apk` on the TV, open
Screenherd and enter the server address, for example `192.168.1.10:8088`.

To let the player open itself after the TV boots on Android 10 and later, grant
it "display over other apps" in the TV's settings, or with
`adb shell appops set org.screenherd.player SYSTEM_ALERT_WINDOW allow`.

On the remote, Back or Menu opens the player's menu.

## Build the desktop player

Requires Go 1.26 or later. `tools/build-players.sh` builds it for Linux
(x86-64, ARM64, ARMv7) and Windows (x86-64, ARM64) into `dist/`. Installing and
running it is described in [`player/README.md`](player/README.md).

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
