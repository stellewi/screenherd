# Screenherd player for Linux, Raspberry Pi and Windows

One small program that turns a PC, a mini PC, an Intel stick or a Raspberry Pi
into a Screenherd screen. It speaks the same protocol as the Android TV player
(`docs/protocol.md`), so the panel treats both alike: pairing code, adoption,
groups, schedules, audio and volume all work the same way.

The player does not draw video itself. It drives two programs that are good at
it and already exist on most machines:

- **mpv** plays live streams and camera walls (RTSP), videos, pictures and
  music, with hardware decoding where the machine has it.
- **A browser** (Chromium, Chrome, Edge or Firefox) shows web pages, full
  screen as a kiosk.

**Status.** Tested end to end on Linux x86-64 (Ubuntu 26.04, X11) and on
Windows 11 x86-64. The builds for 64-bit and 32-bit ARM Linux (Raspberry Pi)
and for Windows on ARM compile from the same code but have not been run on
such hardware yet; reports are welcome.

## Install on Linux and Raspberry Pi OS

1. Install mpv and a browser:

   ```sh
   sudo apt install mpv chromium        # Debian, Raspberry Pi OS
   sudo apt install mpv                 # Ubuntu; add a browser of your choice
   ```

2. Pick the build for the machine, make it executable and start it from the
   desktop session (a terminal on the screen itself, not over SSH):

   | Machine | File |
   |---|---|
   | PC, mini PC, Intel stick | `screenherd-player-<version>-linux-amd64` |
   | Raspberry Pi 3, 4, 5, Zero 2 with a 64-bit OS | `screenherd-player-<version>-linux-arm64` |
   | Raspberry Pi with a 32-bit OS | `screenherd-player-<version>-linux-armv7` |

   ```sh
   chmod +x screenherd-player-*-linux-amd64
   ./screenherd-player-*-linux-amd64 -server 192.168.1.10:8088
   ```

   Without `-server` the player opens a small window that asks for the address.

3. The screen shows a pairing code. Adopt it in the panel under **Screens**.

4. Make it start with the desktop:

   ```sh
   ./screenherd-player-*-linux-amd64 -server 192.168.1.10:8088 -autostart on
   ```

   This writes `~/.config/autostart/screenherd-player.desktop`. Set the
   account to sign in automatically, and turn off screen blanking and the
   screen saver in the desktop's settings.

A Raspberry Pi 1 or the first Pi Zero (ARMv6) is not supported.

## Install on Windows

**The portable build** (`screenherd-player-<version>-windows-amd64-portable.exe`)
is one file with mpv inside it. Copy it anywhere, open it, and it runs full
screen: the first time it asks for the server's address, then it shows the
pairing code. It keeps its settings and downloads in a folder named
`screenherd-player-data` next to itself, so the two can be carried to another
PC together. Alt+F4 ends it.

The portable build is made with `MPV_WINDOWS_AMD64=/folder/with/mpv.exe
tools/build-players.sh` and is not part of the repository. mpv is a separate
program under the GPL: whoever passes a portable build on to others has to
follow mpv's licence for the mpv inside it.

**The ordinary build** needs mpv beside it:

1. Download mpv for Windows (the builds linked from <https://mpv.io/installation/>;
   take `x86_64` for an ordinary PC, `aarch64` for Windows on ARM) and unpack
   it.
2. Put `screenherd-player-<version>-windows-amd64.exe` (or `-arm64.exe`) in a
   folder of its own and copy `mpv.exe` next to it, or into an `mpv` folder
   beside it. Edge is already on the machine and is used for web pages.
3. Start the player. It asks for the server's address the first time, then
   shows the pairing code.
4. To start it whenever this user signs in, run it once from a terminal with
   `-autostart on`:

   ```bat
   screenherd-player-0.3.0-windows-amd64.exe -autostart on
   ```

The player has no window of its own and no console. If it cannot start, for
example because `mpv.exe` is not where it looks, it says so in a message box.
To end it, press Alt+F4, or run it with `-stop`.

Edge shows a kiosk page in an InPrivate window, so a web page does not keep a
sign-in from one start to the next. For pages that need one, use a browser on
the server instead.

## Options

| Option | Meaning |
|---|---|
| `-server ADDRESS` | The Screenherd server, like `192.168.1.10:8088` or `https://tv.example.com`. Remembered after the first start. |
| `-data DIR` | Where settings, the log and downloaded media are kept. Default: a folder named `screenherd-player-data` next to the program if there is one (the portable build makes it); otherwise `~/.config/screenherd-player`, on Windows `%AppData%\screenherd-player`. |
| `-mpv PATH` | Where mpv is, when it is neither next to the player nor on the `PATH`. |
| `-browser PATH` | The browser for web pages, when the one found is not the one wanted. |
| `-mpv-arg OPTION` | An extra option for mpv, such as `--vo=drm`, `--hwdec=no` or `--audio-device=...`. May be repeated. |
| `-windowed` | A window instead of full screen, for trying things out. |
| `-kiosk` | For a screen nobody attends: a window that is closed comes back instead of ending the player. Only Ctrl+Alt+Q and `-stop` end it then. |
| `-lang en\|id` | Language of the texts on screen. Default: the system's. |
| `-autostart on\|off` | Start the player when this user signs in (or stop doing so), then exit. |
| `-stop` | End the player that is running. |
| `-reset` | Forget the server and the registration and start over. |
| `-version` | Print the version. |

The log is `player.log` in the data directory. It also holds the pairing code,
which helps with a screen that is out of sight.

## How it behaves

- **Without the network** it keeps showing what it showed last. Playlists and
  music play from the machine's own disk; a small `offline` mark appears in a
  corner. After a restart without the network the last content comes back too.
- **A stream that stops** is connected again every few seconds.
- **Closing its window ends the player** (Alt+F4, in the video window or in
  the browser). No other key does anything in the video window. A video
  program that crashes is started again, and a stream is reconnected; but a
  browser that crashes outright cannot be told from one that was closed.
- **A server that turns the screen away** (Reject or Block in the panel,
  while it waits to be adopted) sends the player back to where it asks for a
  server's address, with a line that says why. It forgets that server. After
  a rejection the same address may be entered again; a blocked player is
  refused until the administrator unblocks it.
- **With `-kiosk`** a closed window comes back instead, for screens that run
  unattended. Ctrl+Alt+Q in the video window and `-stop` still end the player.
- **Audio of its own** plays in a second, invisible mpv, so the music goes on
  while the picture changes. It silences the sound of a stream or a video for
  as long as it plays. The sound of a web page cannot be silenced.
- **Volume.** On Linux the player sets the machine's output volume through
  PipeWire (`wpctl`), PulseAudio (`pactl`) or ALSA (`amixer`), whichever is
  there. Where none of them is, and on Windows, it turns its own players down
  instead and the panel shows `players only`: the machine's volume control then
  still applies on top, and a web page's sound is not affected.
- **One player per data directory.** A second start is refused.

## Build

Requires Go 1.26 or later; no C compiler.

```sh
tools/build-players.sh        # every platform, into dist/
cd player && go build .       # only the machine you are on
```

## Not done yet

- Setting the system volume on Windows.
- Wayland-only kiosks without a desktop (for example `cage`) are untested.
- An installer or package; for now it is one file to copy.
