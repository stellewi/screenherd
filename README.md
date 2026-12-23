# Screenherd

Control what every screen shows, from one self-hosted server.

Install the player on an Android TV, a PC or a Raspberry Pi, type your server's
address, and the screen shows a pairing code. Adopt it in the web panel, give it a name and a location,
and from then on the server decides what the screen displays. Screens can be
grouped so that a whole room shows the same thing.

**Status: early development.** What is listed below works end to end; the rest
is planned. Expect breaking changes until 1.0.

## How it works

![Screenherd: you use the panel in a browser, one server holds what to show and when, and every screen follows it](docs/images/how-it-works.svg)

Think of it as a remote control for any number of screens, with all the
decisions made in one place:

- The **server** is one small program on a Linux machine. It keeps the list of
  screens, the files you upload, the schedules and the camera settings.
- Each **screen** (an Android TV, a Raspberry Pi, a PC) runs a small **player**.
  The player asks the server what to show and shows it. It never needs to be
  touched again.
- **You** work in a web page, the **panel**, from any browser. You say which
  screen shows what, and the screen changes within a couple of seconds.

A few words that the panel uses:

| Word | Meaning |
| --- | --- |
| **Screen** | One display with a player on it. |
| **Group** | Several screens that should show the same thing, such as every TV in a lobby. |
| **Content** | What a screen can show: a playlist of pictures and videos, a web page, a live stream, a camera wall, or a schedule. |
| **Schedule** | Content that changes with the clock: the cameras by day, a video by night. |
| **Camera wall** | Many cameras put together on the server and sent as one picture, so even a weak TV can show sixteen cameras. |
| **Media** | The pictures, videos and music you upload for playlists. |

What people use it for: a hotel's information boards with music in the lobby,
a security room that watches every camera on one TV, the menu of a restaurant
on a few screens, a waiting room that shows the day's queue page.

New here? Skip to [Install](#install) to get it running, or look through the
[tour of the panel](#a-tour-of-the-panel) first to see what each menu does.

## Install

You need the **server** on a machine that stays on, a **player** on each screen,
and a browser to use the panel. Download the programs from the
[Releases page](https://github.com/stellewi/screenherd/releases/latest). The
screens and the server must be on the same network, or the server must be
reachable from where the screens are.

### 1. The server (Linux)

Any Linux machine with systemd will do: a small PC, a virtual machine, a
Raspberry Pi 4 or later (x86-64 and ARM64). Run one command:

```sh
curl -fsSL https://raw.githubusercontent.com/stellewi/screenherd/main/install.sh | sudo bash
```

It downloads the newest release, checks it against the release's checksums,
creates a `screenherd` user, installs the program in `/usr/local/bin`, keeps the
data in `/var/lib/screenherd`, and starts it as a systemd service. It does not
touch your firewall. To upgrade, use **Updates** in the panel (see below) or run
it again; your data stays. Read the script first if you like:
[`install.sh`](install.sh) is short.

Options, given after `bash -s --` when piping (for example
`... | sudo bash -s -- --port 9000`):

| Option | What it does |
|---|---|
| `--port N` | panel port, default 8088 |
| `--version X.Y.Z` | install that release instead of the newest |
| `--camera-support` | install the helper programs camera walls and browsers on the server need (ffmpeg, Xvfb, xdotool, MediaMTX, Chrome or Chromium; apt-based systems). Without it, or `--no-camera-support`, you are asked when some are missing |
| `--no-auto-update` | do not set up one-click updates from the panel (see [Updates](#updates)) |
| `--dry-run` | show what would be done, change nothing |
| `--uninstall` | remove the service and the program, keeping the data (`--purge` deletes the data too) |

When it finishes, open `http://<server address>:8088/` in a browser and create
the administrator account. That page is only offered until the first account
exists, so do it right away.

- Open port **8088/tcp** to your screens and to yourself. If you will use camera
  walls or browsers on the server, also open **8554/tcp** (the relay).
- Camera walls and browsers on the server need helper programs (MediaMTX,
  ffmpeg and so on); the installer offers to install them, and only installs
  what is missing. Plain streams, web pages, playlists and schedules do not need
  them. On Ubuntu the browser is Google Chrome, because Ubuntu's own Chromium is
  a snap that a service cannot use. See
  [Camera walls and browsers on the server](#camera-walls-and-browsers-on-the-server).
- The panel speaks plain HTTP. Put it behind a reverse proxy with TLS if it can
  be reached from an untrusted network.
- Doing it by hand instead: download `screenherd-server-<version>-linux-amd64`
  (or `-arm64`) from the Releases page, make it executable and run
  `./screenherd-server-* -data ./data`. The unit file the installer writes is
  [`deploy/screenherd.service`](deploy/screenherd.service).

#### Updates

The server looks on GitHub every few hours for a newer release. When there is
one, a version number appears next to **Updates** at the bottom of the menu. The
Updates page shows the release notes and, on a server set up with `install.sh`,
an **Update** button: one click and the server fetches that release, checks it
against its checksums, replaces itself and restarts, which takes about half a
minute. Screens keep showing what they have meanwhile, and the page reloads by
itself when the server is back. Your data, screens and users stay as they are.

How it works: the server runs as an ordinary user and cannot replace its own
program, so the button only writes a file with a version number. A systemd path
unit notices it and starts a small script (`/usr/local/lib/screenherd/update.sh`,
owned by root), which refuses anything that is not a plain version number and
then runs the same `install.sh` you would run by hand, for that release. If it
goes wrong, the page says why and the old version keeps running.

- Do not want a button that can do this? Run the installer with
  `--no-auto-update`. The panel then only tells you that an update exists and
  shows the command to run.
- Do not want the server to look on GitHub at all? Start it with
  `-update-check=false`. The check sends nothing about you or your screens;
  it only asks GitHub for the list of releases. `-releases-url` points it at a
  mirror.
- A server set up by hand, without `install.sh`, shows the command instead of the
  button. Running the installer once adds the button.
- The players on the screens are not updated this way. The dashboard lists the
  newest player files to download; install them as in steps 2 and 3.

#### Users and passwords

The first account is made in the browser. After that, **Users** in the panel
adds more people, sets another user's password and removes users, and your own
name at the top right opens the page for changing your password. Everyone with
an account has full control; there are no roles. Changing or resetting a
password signs that user out of their other browsers.

If everyone has forgotten their password, run this on the server. It works
while the server is running:

```sh
sudo screenherd user list
sudo screenherd user reset NAME
```

`reset` makes up a new password and shows it once. `sudo screenherd user add NAME`
makes a new account the same way, and `-stdin` reads the password from standard
input instead. If you installed by hand, add `-data <your data folder>`.

### 2. A player on an Android TV

Download `screenherd-player-<version>-debug.apk`. It is signed with a debug key,
which is fine for installing by hand; it is not on Google Play yet. The player
needs Android 6 or later.

Get it onto the TV in either way:

- **With a USB stick:** copy the file to the stick, plug it into the TV, open it
  in a file manager app and allow "install unknown apps" when asked.
- **Over the network with `adb`:** turn on Developer options and USB or wireless
  debugging on the TV (on Android TV, press Build number in Settings, About
  seven times), then

  ```sh
  adb connect <tv address>:5555
  adb install screenherd-player-*-debug.apk
  ```

  Newer TVs show a pairing code under Wireless debugging; run
  `adb pair <tv address>:<pairing port>` first and connect to the other port the
  TV shows.

Open **Screenherd** on the TV, type the server's address (for example
`192.168.1.10:8088`) and choose Connect. The TV shows a pairing code.

To let the player start by itself when the TV is switched on, grant it "display
over other apps" in the TV's settings, or:

```sh
adb shell appops set org.screenherd.player SYSTEM_ALERT_WINDOW allow
```

On the remote, Back or Menu opens the player's menu.

### 3. A player on a PC, Raspberry Pi or Windows

The desktop player draws video with [mpv](https://mpv.io) and shows web pages in
the machine's own browser, so both must be installed.

- **Linux and Raspberry Pi:** `sudo apt install mpv chromium` (or Chrome or
  Firefox), download `screenherd-player-<version>-linux-amd64` (`-arm64` for a
  Raspberry Pi with a 64-bit OS, `-armv7` for a 32-bit one), then

  ```sh
  chmod +x screenherd-player-*-linux-amd64
  ./screenherd-player-*-linux-amd64 -server 192.168.1.10:8088
  ```

  Add `-autostart on` to start it at every login.
- **Windows:** download `screenherd-player-<version>-windows-amd64.exe` (or
  `-arm64.exe`) and [mpv for Windows](https://mpv.io/installation/). Put
  `mpv.exe` in the same folder as the player and double-click the player. It
  asks for the server's address once, then shows the pairing code. Press Alt+F4
  to end it.

The player runs full screen. [`player/README.md`](player/README.md) lists every
option and what has been tested on which hardware.

### 4. Adopt the screen and show something

The dashboard's **Add a screen** box lists the newest player files for Android,
Windows and Linux with download links, so you can get them from the panel itself.

1. In the panel open **Screens**. The new screen is listed under *Waiting for
   adoption* with the same code the screen shows. Choose **Adopt**, type the
   code, and give the screen a name and a location. (**Reject** sends it back to
   asking for a server; **Block** keeps it from asking again.)
2. Open **Content**, choose **New content**, pick a type (for example a web page
   with its address, or a playlist built from files in **Media**) and save it.
3. Open the screen under **Screens**, choose the content, and save. The screen
   changes within about a second.

Put screens in a **Group** to show the same content on all of them.

## A tour of the panel

Every menu on the left of the panel, with what it is for. The screenshots show
made-up demo data (a fictional hotel); nothing in them is real.

### Dashboard

![The dashboard: counts of screens, the screens and what each shows, and the box to add a screen](docs/images/panel-dashboard.png)

The first page. It counts your screens, shows which are online and what each
one is playing, and warns when a screen is waiting to be adopted. The **Add a
screen** box on the right repeats the steps for a new screen and lists the
player downloads for each kind of device.

### Screens

![Screens: one waiting for adoption with Adopt, Reject and Block, and the adopted screens with their group, content and status](docs/images/panel-screens.png)

Every screen that has ever contacted the server. A new one waits at the top
until you **Adopt** it with the code on its display; **Reject** sends it back to
asking for a server, and **Block** stops it from asking again. Below are the
adopted screens with their group, the content they show and whether they are
online. Open a screen to change its settings (next).

#### One screen

![The page of one adopted screen: name, location, group, content, audio, volume, notes and photo on the left; status, a photo of the screen and its device details on the right](docs/images/panel-screen-detail.png)

Click **Open** on an adopted screen to set it up:

- **Name** and **Location** say which screen this is.
- **Group** puts it in a group; with **Follow the group** left in Content,
  Audio and Volume it shows whatever the group shows. Choose something there to
  give this screen its own.
- **Content** is what it shows (a playlist, a web page, a camera wall, a
  schedule and so on). **Audio** plays music over it, and **Volume** is how loud;
  leave Volume alone and the TV keeps the level set with its remote.
- **Notes** and **Photo** are for whoever services the screen: where it is
  mounted, where the remote is.
- On the right, **Status** shows whether it is online, what it is playing right
  now (and whether that comes from its group or from a schedule), and the
  device's model, resolution, player version and when it was adopted. **Remove
  screen** deletes it from the server.

Changes take effect within a couple of seconds.

### Groups

![Groups: two groups, each with its content, audio, volume and number of screens](docs/images/panel-groups.png)

Screens in a group show the group's content (and audio and volume) unless a
screen has been given its own. Use it for "all the TVs in the lobby": change the
group once and every screen in it follows. Add screens to a group from each
screen's page.

### Content

![Content: the list of things a screen can show, with their types, and the form to add more](docs/images/panel-content.png)

The things a screen can show. Pick a type when you add one: a **playlist**
(pictures and videos from Media, optionally with music), a **web page**, a
**live stream**, a **camera wall**, a **browser on the server** (for pages that
need you to sign in), **audio**, or a **schedule**. Then assign it to a screen
or a group.

### Camera walls

![The camera wall editor: choose the grid, tick the cameras, drag them into place, and see what the screens receive](docs/images/panel-wall.png)

A camera wall puts several cameras on one screen. Choose the grid (up to 5 × 5),
tick the cameras and drag them into place. The server fetches each camera once
and builds one picture, shown on the right, so the screen plays a single
stream however many cameras it shows.

### Schedules

![A schedule: 06:00 to 18:00 shows the welcome slides, 18:00 to 23:00 shows an evening promotion, each with its own music and volume](docs/images/panel-schedule.png)

Content that changes with the clock. Each row is a time slot with days of the
week, what to show, and optionally which audio plays and how loud. Anything
outside the slots shows the fallback below the table. A slot that ends earlier
than it starts runs past midnight. Give the schedule to a screen or a group like
any other content.

### Media

![The media library: uploaded pictures, a video and a music file, with their sizes and how many playlists use them](docs/images/panel-media.png)

The library of pictures, videos and music you upload. A screen downloads each
file once and plays it from its own storage, so playlists keep running when the
network is down.

### Cameras

![Cameras: each camera with its live status, and the form to add an NVR or IP camera](docs/images/panel-cameras.png)

The video sources the server can put on a wall. Add a recorder (NVR or DVR) or
an IP camera once, with its address and account, and press **Fetch cameras**:
the server asks the device which channels carry video and shows a picture of
each, and you only give them names. The status next to each camera tells you
whether the server is receiving it. Passwords stay on the server.

### Users

![Users: three accounts, the current one marked, with buttons to set a new password or remove an account, and a form to add one](docs/images/panel-users.png)

The people who may sign in to the panel. Give an account to each person rather
than sharing one. Everyone listed has full control (there are no roles), can add
and remove people and can set another person's password; your own name at the
top right changes your own. If everyone is locked out, a password can be reset
from the server's console, see [Users and passwords](#users-and-passwords).

### Updates

![Updates: the installed version, the latest version, and the button that updates the server](docs/images/panel-update.png)

Shows which version is installed and whether a newer one is out. When the
server was installed with `install.sh`, the **Update** button upgrades it in one
click and keeps your data; see [Updates](#updates) under Install.

## What works today

- Web panel (English and Indonesian) with a first-run setup page, several users, changing and resetting passwords (also from the server's console)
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

- HTTPS, Docker image
- Packages and an installer for the desktop player

## Layout

| Path | What |
|---|---|
| `server/` | The server: Go, SQLite, server-rendered panel on AdminLTE |
| `android/` | The player for Android TV: Kotlin and Media3 |
| `player/` | The player for Linux, Raspberry Pi and Windows: Go, driving mpv and a browser |
| `docs/protocol.md` | The protocol between a player and the server |
| `install.sh` | The one-command server installer |
| `deploy/` | A systemd unit for the server |
| `tools/` | Development helpers and the end-to-end smoke test |

## Build the server from source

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
