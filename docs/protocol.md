# Screenherd device protocol, version 1

This is the contract between a Screenherd server and a player (the app on a
screen). It is plain JSON over HTTP(S) and has nothing Android-specific in it,
so a player for another platform only has to implement this page.

All paths are relative to the server base URL the user types into the player,
for example `http://192.168.1.10:8088`.

## Lifecycle

```
player                                server                     admin
  | POST /api/v1/devices/register       |                          |
  |------------------------------------>|  new device, "pending"   |
  |   token + pairing code              |                          |
  |<------------------------------------|                          |
  | shows the pairing code on screen    |                          |
  | POST /api/v1/device/sync (loop)     |  lists pending devices   |
  |------------------------------------>|------------------------->|
  |                                     |  adopt: types the code   |
  |   status "adopted" + content        |<-------------------------|
  |<------------------------------------|                          |
  | plays the content, keeps syncing    |                          |
```

A device is `pending` until an administrator adopts it by typing the pairing
code shown on its screen. The code proves that the administrator can see the
physical screen. A pending device never receives content.

## Register

`POST /api/v1/devices/register`

```json
{
  "platform": "android",
  "model": "MatrixTV EE",
  "manufacturer": "AQUA",
  "os_version": "14",
  "app_version": "0.1.0",
  "resolution": "1920x1080"
}
```

All fields are optional strings (at most 80 characters each); they are shown
to the administrator to help identify the screen.

Since player 0.3.1 the request may also carry `"install_id"`: 16 to 64 letters,
digits or hyphens that the player made up once, at random, and keeps for as
long as it is installed, also when it forgets the server. It lets the server
recognise a player that registers again: what that installation left waiting
is replaced instead of listed twice, and an installation the administrator
blocked is answered `403` with `{"error": "blocked"}`.

Response `200`:

```json
{ "device_uid": "d-7f3a9c21", "token": "<64 hex characters>" }
```

The player stores the token and sends it on every later request as
`Authorization: Bearer <token>`. The token is shown once; the server keeps only
a hash of it. `429` means too many registrations from this address or too many
pending devices; retry later.

## Sync

`POST /api/v1/device/sync` with `Authorization: Bearer <token>`

```json
{
  "rev": "a41c0e9b",
  "wait": 25,
  "status": { "state": "playing", "detail": "20 fps" }
}
```

- `rev`: the revision of the state the player currently shows; empty on the
  first call.
- `wait`: long-poll time in seconds (0 to 30). If the server's state has the
  same `rev`, it holds the request until the state changes or `wait` seconds
  pass. Changes made by an administrator therefore reach the screen within
  about a second, without frequent polling.
- `status`: optional report of what the player is doing. `state` is one of
  `idle`, `loading`, `playing`, `error`; `detail` is free text (at most 200
  characters).

Response `200`:

```json
{
  "rev": "5be2f0aa",
  "status": "adopted",
  "name": "Lobby TV",
  "content": { "type": "stream", "url": "rtsp://10.0.0.5:8554/lobby", "title": "Cameras" }
}
```

An adopted screen may also be given sound of its own, apart from the content:

```json
{
  "rev": "91c0d3e7",
  "status": "adopted",
  "name": "Lobby TV",
  "content": { "type": "web", "url": "https://hotel.example.com/board", "title": "Board" },
  "audio": {
    "title": "Lounge",
    "shuffle": true,
    "items": [
      { "kind": "audio", "name": "evening.mp3", "size": 5242880, "sha256": "…", "url": "/api/v1/device/media/7" }
    ]
  },
  "volume": 40
}
```

- `audio` is what the screen plays besides its picture, whatever the content
  is; it keeps playing while the content changes. Without the field the screen
  plays no such audio. `items` are files to download (see Media download) and
  to play one after another and over again, in random order when `shuffle` is
  true. With a `url` (http or https) the player plays that stream instead and
  leaves the items alone; it reconnects when the stream ends or fails.
- While a screen has `audio`, the content's own sound is muted: a live stream,
  the videos of a playlist and a playlist's own background music. A web page
  cannot be muted by the player.
- `volume` is how loud the whole screen is, 0 to 100. The player sets the
  device's media volume where the device allows it and otherwise turns its own
  players down, reporting `volume 40% (players only)`. Without the field the
  player leaves the volume as it is.
- The player reports the audio and the volume in `status.detail`, after the
  content's own detail, for example `web page · audio: Lounge · volume 40%`.

Both fields came with player 0.3.0; an older player ignores them. Since that
version the sync request also carries `"app_version"`, so the server learns of
an updated player without a new registration.

For a pending device the response is
`{ "rev": "...", "status": "pending", "pairing_code": "K7M2QX" }` and the player
shows the code.

The player calls sync again as soon as a response arrives. After a network
error it waits 5 seconds and retries, and it keeps showing the last content it
received (stored on the device) while the server is unreachable.

`401` means the server no longer knows the token (the device was removed). The
player discards the token and registers again.

An administrator can also turn a waiting screen away. The response is then
`{ "rev": "...", "status": "rejected" }` or `"blocked"`, with nothing else in
it. A player forgets the server, token and all, and goes back to where it asks
for a server's address, saying why. It does not register again by itself: after
`rejected` somebody may enter the address once more, after `blocked` that is
answered `403` (see Register). Players before 0.3.1 do not know these two and
stay on their pairing screen without a code.

## Content types

| `type`   | Fields | Meaning |
|----------|--------|---------|
| `blank`  | —      | Idle screen showing the device name. |
| `stream` | `url`  | A live stream: `rtsp://`, `rtsps://`, or an HTTP(S) URL of an HLS/DASH/MP4 stream. |
| `web`    | `url`  | An `http://` or `https://` page shown full screen. |
| `playlist` | `items`, `audio` | Videos and pictures from the server's media library, shown one after another and repeated; optionally with background music. |

Schedules are a content type of the panel too, and the player never sees one:
the server tells a screen the content the schedule shows at that moment, and
answers a waiting `sync` when a time slot begins or ends. A slot may also name
the audio and the volume for its hours; the screen is then told those in
`audio` and `volume`, in place of what it or its group was given.

Camera walls and browsers on the server are content types of the panel, not of
this protocol: the server composes them and hands the player an ordinary
`stream` whose `url` points at the server's relay, for example
`rtsp://screen:3f6c…@192.168.1.10:8554/w7`. The user name is fixed and the
password is that stream's key, so a player must send RTSP credentials taken
from the URL (Media3, ffmpeg and VLC do). The stream is H.264, 1920 × 1080.
It may not exist yet when the player first asks for it (the server starts
composing when a screen needs it), so a player retries after a failure.

### Playlist

```json
{
  "type": "playlist",
  "title": "Lobby loop",
  "items": [
    { "kind": "video", "name": "promo", "size": 4634699,
      "sha256": "f18f2d2c…", "url": "/api/v1/device/media/1" },
    { "kind": "image", "name": "menu", "size": 71084, "seconds": 10,
      "sha256": "31081c46…", "url": "/api/v1/device/media/3" }
  ],
  "audio": [
    { "kind": "audio", "name": "music", "size": 193140,
      "sha256": "ba7484bc…", "url": "/api/v1/device/media/6" }
  ]
}
```

- `items` are shown in order and the list starts over at its end. A `video`
  plays to its end; an `image` stays for `seconds`. A playlist of one video
  loops it without a gap.
- `audio` is background music, played in order and repeated, independent of
  what is on screen. While a playlist has `audio`, its videos play muted.
- `url` is a path on the same server (see Media download). `sha256` (64 hex
  characters) identifies the file's content and `size` is its length in bytes.
- An empty `items` list means there is nothing to show: the player shows its
  idle screen.

The player downloads every file once, stores it under its `sha256` and plays
it from local storage, so a playlist keeps running without the network. It
starts with whatever is already downloaded while the rest arrives, and reports
progress in `status.detail` (for example `playlist, 3/5 files`). A file whose
hash does not match after download is discarded and fetched again.

## Media download

`GET /api/v1/device/media/{id}` with `Authorization: Bearer <token>`

Returns the file. `Range` requests are answered with `206`, so an interrupted
download continues where it stopped; the `ETag` is the file's SHA-256.

- `401`: unknown or missing token.
- `403`: the device has not been adopted.
- `404`: the file is no longer in the library. The next sync carries a
  playlist without it.

A player ignores fields it does not know and shows the idle screen for a type
it does not support, reporting `state: "error"` with a detail such as
`unsupported content type`.

## Versioning

The path carries the major version (`/api/v1`). Fields may be added within a
major version; nothing is removed or changes meaning.
