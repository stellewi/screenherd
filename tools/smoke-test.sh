#!/bin/bash
# End-to-end check of the device protocol and the admin panel against a throwaway
# instance. Usage: tools/smoke-test.sh /path/to/screenherd-binary
BIN=${1:?path to the screenherd binary}
D=$(mktemp -d); B=http://127.0.0.1:18089; J=$D/jar; FAIL=0
"$BIN" -listen 127.0.0.1:18089 -data "$D/data" -max-upload-mb 1 -rtsp-listen 127.0.0.1:18555 -max-browsers 1 -update-check=false > "$D/log" 2>&1 & PID=$!
trap 'kill $PID 2>/dev/null; wait $PID 2>/dev/null; rm -rf "$D"' EXIT
sleep 1
ok(){ if [ "$2" = "$3" ]; then echo "ok    $1"; else echo "FAIL  $1: expected [$3], got [$2]"; FAIL=1; fi; }
has(){ if echo "$2" | grep -q -- "$3"; then echo "ok    $1"; else echo "FAIL  $1: [$3] not in [$(echo "$2" | head -c 200)]"; FAIL=1; fi; }
code(){ curl -s -o /dev/null -w '%{http_code}' "$@"; }
PW=$(head -c 12 /dev/urandom | base64)

ok "panel redirects to setup while there are no users" "$(code $B/)" 303
ok "setup refuses a short password" "$(curl -s -d 'username=tester&password=short&password2=short' $B/setup | grep -c alert-danger)" 1
ok "setup creates the administrator" "$(code -c $J --data-urlencode "username=tester" --data-urlencode "password=$PW" --data-urlencode "password2=$PW" $B/setup)" 303
ok "setup is closed afterwards" "$(code $B/setup)" 303
ok "dashboard needs a session" "$(code $B/)" 303
ok "dashboard opens with the session" "$(code -b $J $B/)" 200
CSRF=$(curl -s -b $J $B/devices | grep -o 'name="csrf" value="[0-9a-f]*"' | head -1 | cut -d'"' -f4)
post(){ local path=$1; shift; curl -s -o /dev/null -w '%{http_code} %{redirect_url}' -b $J -d "csrf=$CSRF" "$@" "$B$path"; }

REG=$(curl -s -X POST -H 'Content-Type: application/json' -d '{"platform":"android","model":"Test TV","manufacturer":"ACME","os_version":"14","app_version":"0.1.0","resolution":"1920x1080"}' $B/api/v1/devices/register)
TOKEN=$(echo "$REG" | jq -r .token); has "register returns a token" "$REG" device_uid
sync(){ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d "$1" $B/api/v1/device/sync; }
S=$(sync '{"rev":"","wait":0}'); PAIR=$(echo "$S" | jq -r .pairing_code); REV=$(echo "$S" | jq -r .rev)
ok "new device is pending" "$(echo "$S" | jq -r .status)" pending
ok "pending device gets no content" "$(echo "$S" | jq -r '.content // "none"')" none
ok "sync without a token is refused" "$(code -X POST -d '{}' $B/api/v1/device/sync)" 401
T0=$(date +%s.%N); sync "{\"rev\":\"$REV\",\"wait\":2}" > /dev/null; T1=$(date +%s.%N)
ok "long-poll holds an unchanged state for the wait time" "$(echo "$T1 - $T0 >= 1.9" | bc)" 1
ID=$(curl -s -b $J $B/devices | grep -o 'adopt-[0-9]*' | head -1 | cut -d- -f2)
has "adopting with a wrong code is refused" "$(post /devices/$ID/adopt -d code=AAAAAA -d name=Lobby)" "err=code"
ok "adopting without the CSRF token is refused" "$(code -b $J -d "code=$PAIR&name=Lobby" $B/devices/$ID/adopt)" 403
( sync "{\"rev\":\"$REV\",\"wait\":20}" > $D/lp; date +%s.%N > $D/lp.t ) &
LP=$!
sleep 1; T0=$(date +%s.%N)
has "adopting with the code on the screen works" "$(post /devices/$ID/adopt -d "code=${PAIR:0:3}-${PAIR:3:3}" -d name=Lobby -d location=Floor1)" "ok=adopted"
wait $LP; ok "the waiting long-poll returns within a second of adoption" "$(echo "$(cat $D/lp.t) - $T0 < 1.0" | bc)" 1
ok "the device learns it was adopted" "$(jq -r '.status + "/" + .name + "/" + .content.type' $D/lp)" "adopted/Lobby/blank"

has "content with a bad address is refused" "$(post /contents -d name=Bad -d type=web -d url=ftp://x)" "err=url"
has "content is created" "$(post /contents -d name=Cameras -d type=stream -d url=rtsp://10.0.0.5:8554/cam)" "ok=saved"
has "second content is created" "$(post /contents -d name=Board -d type=web -d url=https://example.com/)" "ok=saved"
has "group is created with content" "$(post /groups -d name=Lobbies -d content_id=1)" "ok=saved"
has "duplicate group name is refused" "$(post /groups -d name=Lobbies)" "err=duplicate"
has "device joins the group" "$(post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=)" "ok=saved"
ok "device shows the group's content" "$(sync '{"rev":"","wait":0,"status":{"state":"playing","detail":"20 fps"}}' | jq -r '.content.type + " " + .content.url')" "stream rtsp://10.0.0.5:8554/cam"
has "device gets content of its own" "$(post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=2)" "ok=saved"
ok "own content wins over the group's" "$(sync '{"rev":"","wait":0}' | jq -r .content.type)" web
has "the panel shows the reported status" "$(curl -s -b $J $B/api/admin/devices)" "20 fps"

printf '\x89PNG\r\n\x1a\n\0\0\0\rIHDR\0\0\0\x01\0\0\0\x01\x08\x06\0\0\0\x1f\x15\xc4\x89' > $D/p.png
has "photo upload is accepted" "$(curl -s -o /dev/null -w '%{redirect_url}' -b $J -F "csrf=$CSRF" -F name=Lobby -F group_id=1 -F content_id=2 -F "photo=@$D/p.png" $B/devices/$ID)" "ok=saved"
PHOTO=$(curl -s -b $J $B/devices/$ID | grep -o '/uploads/device-[^"]*' | head -1)
ok "the photo is served to the administrator" "$(code -b $J $B$PHOTO)" 200
ok "the photo is not served without a session" "$(code $B$PHOTO)" 303
echo "not an image" > $D/p.txt
has "a non-image upload is refused" "$(curl -s -o /dev/null -w '%{redirect_url}' -b $J -F "csrf=$CSRF" -F name=Lobby -F "photo=@$D/p.txt" $B/devices/$ID)" "err=photo"
ok "pages render in Indonesian on request" "$(curl -s -b $J -H 'Cookie: sf_lang=id' -b "sf_lang=id; $(grep sf_session $J | awk '{print "sf_session="$7}')" $B/groups | grep -c 'Grup baru')" 1

# media library and playlists
up(){ curl -s -o /dev/null -w '%{redirect_url}' -b $J -F "csrf=$CSRF" -F "file=@$1" $B/media; }
echo iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg== | base64 -d > $D/pic.png
{ printf '\0\0\0\x18ftypmp42\0\0\0\0mp42isom'; head -c 3000 /dev/urandom; } > $D/clip.mp4
{ printf 'ID3\x03\0\0\0\0\0\0'; head -c 2000 /dev/urandom; } > $D/song.mp3
cp $D/p.txt $D/fake.mp4; head -c 2000000 /dev/urandom > $D/body; { printf '\xff\xd8\xff\xe0'; cat $D/body; } > $D/huge.jpg
ok "the media library needs a session" "$(code $B/media)" 303
has "a picture is uploaded" "$(up $D/pic.png)" "ok=uploaded"
has "a video upload answers in JSON when asked" "$(curl -s -b $J -H 'Accept: application/json' -F "csrf=$CSRF" -F "file=@$D/clip.mp4" $B/media)" '"ok"'
has "music is uploaded" "$(up $D/song.mp3)" "ok=uploaded"
has "the same file twice is refused" "$(up $D/pic.png)" "err=media_dup"
has "a file that is not what its extension says is refused" "$(up $D/fake.mp4)" "err=media_type"
has "an unknown extension is refused" "$(up $D/p.txt)" "err=media_type"
ok "an upload without the CSRF token is refused" "$(code -b $J -F "file=@$D/pic.png" $B/media)" 403
ok "a file over the size limit is refused" "$(curl -s -o /dev/null -w '%{http_code}' -b $J -H 'Accept: application/json' -F "csrf=$CSRF" -F "file=@$D/huge.jpg" $B/media)" 400
ok "nothing is left behind by refused uploads" "$(ls -A $D/data/media | wc -l)" 3
M=$(curl -s -b $J $B/media); has "the library lists the files" "$M" 'value="clip"'
has "the picture's size was read" "$M" "1×1"
ok "a library file is not served without a session" "$(code $B/media/1/file)" 303
ok "a library file is served to the administrator" "$(code -b $J $B/media/1/file)" 200
has "a playlist is created and opens its editor" "$(post /contents -d name=Loop -d type=playlist)" "/contents/3?ok=saved"
has "a playlist cannot be turned into another type" "$(post /contents -d id=3 -d name=Loop -d type=stream -d url=rtsp://10.0.0.5/x)" "err=generic"
has "pictures and video are added" "$(post /contents/3/items -d role=visual -d media_id=1 -d media_id=2 -d seconds=7)" "ok=saved"
has "music is not accepted as something to show" "$(post /contents/3/items -d role=visual -d media_id=3)" "err=pick_media"
has "music is added as background" "$(post /contents/3/items -d role=audio -d media_id=3)" "ok=saved"
E=$(curl -s -b $J $B/contents/3); has "the editor shows the entries" "$E" "song"
has "the content list counts the entries" "$(curl -s -b $J $B/contents)" "2 entries"
has "the device gets the playlist" "$(post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=3)" "ok=saved"
P=$(sync '{"rev":"","wait":0}'); PREV=$(echo "$P" | jq -r .rev)
ok "the device is told the playlist" "$(echo "$P" | jq -r '.content | .type + " " + (.items|length|tostring) + " " + (.audio|length|tostring) + " " + .items[0].kind + " " + (.items[0].seconds|tostring) + " " + .items[1].kind')" "playlist 2 1 image 7 video"
MURL=$(echo "$P" | jq -r '.content.items[1].url'); MSHA=$(echo "$P" | jq -r '.content.items[1].sha256')
ok "the device downloads a file and the hash matches" "$(curl -s -H "Authorization: Bearer $TOKEN" $B$MURL | sha256sum | cut -d' ' -f1)" "$MSHA"
ok "a download can resume" "$(code -H "Authorization: Bearer $TOKEN" -H 'Range: bytes=1000-' $B$MURL)" 206
ok "a download without a token is refused" "$(code $B$MURL)" 401
T2=$(curl -s -X POST $B/api/v1/devices/register | jq -r .token)
ok "a screen that is not adopted cannot download" "$(code -H "Authorization: Bearer $T2" $B$MURL)" 403
IT=$(echo "$E" | grep -o "/contents/3/items/[0-9]*" | head -1)
has "an entry moves down" "$(post $IT -d do=down)" "ok=saved"
P=$(sync '{"rev":"","wait":0}')
ok "the new order reaches the device with a new revision" "$(echo "$P" | jq -r --arg r "$PREV" '.content.items[0].kind + " " + (.rev != $r | tostring)')" "video true"
has "the seconds of a picture change" "$(post $IT -d do=seconds -d seconds=99999)" "ok=saved"
ok "seconds are kept within limits" "$(sync '{"rev":"","wait":0}' | jq -r '.content.items[1].seconds')" 3600
has "removing a library file works" "$(post /media/2/delete)" "ok=removed"
ok "the file leaves the playlist and the disk" "$(sync '{"rev":"","wait":0}' | jq -r '.content.items|length'):$(ls -A $D/data/media | wc -l)" "1:2"
has "an entry is removed" "$(post $IT -d do=remove)" "ok=saved"
ok "an empty playlist is still a playlist" "$(sync '{"rev":"","wait":0}' | jq -r '.content.type + " " + (.content.items|length|tostring)')" "playlist 0"
has "removing the playlist works" "$(post /contents/3/delete)" "ok=removed"
ok "the device falls back to its group's content" "$(sync '{"rev":"","wait":0}' | jq -r .content.type)" stream
ok "the media page renders in Indonesian" "$(curl -s -b "sf_lang=id; $(grep sf_session $J | awk '{print "sf_session="$7}')" $B/media | grep -c 'Pustaka media')" 2

# audio: what a screen plays besides its picture, and how loud it is
snd(){ sync '{"rev":"","wait":0}' | jq -r "$1"; }
R=$(post /contents -d name=Jazz -d type=audio); AU=$(echo "$R" | grep -o 'contents/[0-9]*' | grep -o '[0-9]*')
has "an audio content is created and opens its own page" "$R" "/contents/[0-9]*?ok=saved"
ok "a picture is refused as a track" "$(code -b $J -d "csrf=$CSRF" -d role=visual -d media_id=1 $B/contents/$AU/items)" 400
has "music is added as a track" "$(post /contents/$AU/items -d role=audio -d media_id=3)" "ok=saved"
has "the audio page lists the track" "$(curl -s -b $J $B/contents/$AU)" "song"
has "a stream address that is not HTTP is refused" "$(post /contents/$AU/audio -d url=rtsp://10.0.0.5/x)" "err=audio_url"
has "random order is saved" "$(post /contents/$AU/audio -d shuffle=1 -d url=)" "ok=saved"
ok "a screen without audio is told none, and no volume" "$(snd '(.audio|type) + " " + (.volume|type)')" "null null"
has "the group gets the audio and a volume" "$(post /groups -d id=1 -d name=Lobbies -d content_id=1 -d audio_id=$AU -d volume=40)" "ok=saved"
P=$(sync '{"rev":"","wait":0}')
ok "the screen is told its group's audio and volume, next to its picture" "$(echo "$P" | jq -r '.audio.title + " " + (.audio.shuffle|tostring) + " " + (.audio.items|length|tostring) + " " + .audio.items[0].kind + " " + (.volume|tostring) + " " + .content.type')" "Jazz true 1 audio 40 stream"
ok "a track is downloaded like any library file" "$(code -H "Authorization: Bearer $TOKEN" $B$(echo "$P" | jq -r '.audio.items[0].url'))" 200
has "the screen gets a volume of its own" "$(post /devices/$ID -d name=Lobby -d group_id=1 -d content_id= -d audio_id= -d volume=75)" "ok=saved"
ok "its own volume wins; the audio is still the group's" "$(snd '.audio.title + " " + (.volume|tostring)')" "Jazz 75"
has "the screen page offers the quiet steps one by one" "$(curl -s -b $J $B/devices/$ID)" '<option value="3">3%</option>'
has "a volume out of range is no volume" "$(post /devices/$ID -d name=Lobby -d group_id=1 -d content_id= -d volume=250)" "ok=saved"
ok "...and the group's applies again" "$(snd '.volume')" 40
has "a stream address is saved" "$(post /contents/$AU/audio -d url=https://radio.example.com/jazz)" "ok=saved"
has "renaming the audio in the list keeps its address" "$(post /contents -d id=$AU -d name=Lounge -d type=audio)" "ok=saved"
ok "the screen is told the stream under the new name" "$(snd '.audio.title + " " + .audio.url + " " + (.audio.shuffle|tostring)')" "Lounge https://radio.example.com/jazz false"
has "an audio content cannot be turned into another type" "$(post /contents -d id=$AU -d name=Lounge -d type=web -d url=https://example.com/)" "err=generic"
post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=$AU -d audio_id=$AU -d volume=75 > /dev/null
ok "audio is no picture: as content it is not accepted, as audio it is" "$(snd '.content.type + " " + .audio.title')" "stream Lounge"
PAGE=$(curl -s -b $J $B/devices/$ID)
ok "the screen's page shows what it plays and how loud" "$(echo "$PAGE" | grep -c 'id="dev-sound"'):$(echo "$PAGE" | grep -c '75%</span>')" "1:1"
has "...and warns that a player this old plays no audio" "$PAGE" "older than 0.3.0"
sync '{"rev":"","wait":0,"app_version":"0.3.0"}' > /dev/null
ok "an updated player says so in sync and the warning goes" "$(curl -s -b $J $B/devices/$ID | grep -c 'older than 0.3.0')" 0
ok "audio is offered under Audio only" "$(echo "$PAGE" | grep -c ">Lounge</option>")" 1
has "a schedule is made while there is audio" "$(post /contents -d name=Tmp -d type=schedule -d tz=UTC)" "ok=saved"
TMP=$(curl -s -b $J $B/contents | grep -B1 'value="Tmp"' | grep -o 'name="id" value="[0-9]*"' | grep -o '[0-9]*')
TPG=$(curl -s -b $J $B/contents/$TMP)
ok "...its page offers the audio to play, in the new slot and outside the slots" "$(echo "$TPG" | grep -c ">Lounge</option>")" 2
ok "...but not to show" "$(echo "$TPG" | grep -A3 'name="content"' | grep -c ">Lounge</option>"):$(echo "$TPG" | grep -A3 'name="default"' | grep -c ">Lounge</option>")" "0:0"
post /contents/$TMP/delete > /dev/null
has "removing the audio works" "$(post /contents/$AU/delete)" "ok=removed"
ok "the screen is told no audio again; its volume stays" "$(snd '(.audio|type) + " " + (.volume|tostring)')" "null 75"
post /devices/$ID -d name=Lobby -d group_id=1 -d content_id= > /dev/null; post /groups -d id=1 -d name=Lobbies -d content_id=1 > /dev/null
ok "with no volume anywhere the screen is left as it is" "$(snd '(.volume|type) + " " + .content.type')" "null stream"

# schedules: content that shows other content by the clock
now(){ sync '{"rev":"","wait":0}' | jq -r '.content.type'; }
R=$(post /contents -d name=Day -d type=schedule -d tz=UTC); SC=$(echo "$R" | grep -o 'contents/[0-9]*' | grep -o '[0-9]*')
has "a schedule is created and opens its own page" "$R" "/contents/[0-9]*?ok=saved"
has "the schedule page renders" "$(curl -s -b $J $B/contents/$SC)" 'name="from"'
has "the device gets the schedule" "$(post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=$SC)" "ok=saved"
ok "an empty schedule shows the idle screen" "$(now)" blank
has "a slot with a bad time is refused" "$(post /contents/$SC/schedule -d tz=UTC -d default=0 -d from=25:00 -d to=06:00 -d content=2)" "err=sched_time"
has "an unknown time zone is refused" "$(post /contents/$SC/schedule -d tz=Mars/Olympus -d default=0)" "err=sched_tz"
has "a slot for the whole day is saved" "$(post /contents/$SC/schedule -d tz=UTC -d default=1 -d from=00:00 -d to=00:00 -d content=2)" "ok=saved"
PG=$(curl -s -b $J $B/schedules)
has "the schedules have a page of their own, in the menu" "$PG" 'href="/schedules" class="nav-link active"'
has "...which lists the schedule with its slot" "$PG" "00:00–00:00"
R=$(post /contents -d name=Night -d type=schedule -d tz=UTC -d list=schedules); NS=$(echo "$R" | grep -o 'contents/[0-9]*' | grep -o '[0-9]*')
has "a schedule made there opens its own page" "$R" "/contents/[0-9]*?ok=saved"
has "renaming it there returns there" "$(post /contents -d id=$NS -d name=Nights -d type=schedule -d list=schedules)" "/schedules?ok=saved"
has "...and so does removing it" "$(post /contents/$NS/delete -d list=schedules)" "/schedules?ok=removed"
has "the schedule page leads back to the schedules" "$(curl -s -b $J $B/contents/$SC)" '<a href="/schedules">'
# a slot can also say what plays and how loud
R=$(post /contents -d name=Eve -d type=audio); AU2=$(echo "$R" | grep -o 'contents/[0-9]*' | grep -o '[0-9]*')
post /contents/$AU2/audio -d url=http://radio.example/live > /dev/null
has "a slot is given audio and a volume" "$(post /contents/$SC/schedule -d tz=UTC -d default=1 -d from=00:00 -d to=00:00 -d content=2 -d audio=$AU2 -d volume=30)" "ok=saved"
ok "the screen plays what the slot says, that loud" "$(snd '.audio.title + " " + (.volume|tostring) + " " + .content.type')" "Eve 30 web"
post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=$SC -d volume=60 > /dev/null
ok "the slot's volume goes before the screen's own" "$(snd '.volume')" 30
has "a slot may name the audio and leave the volume" "$(post /contents/$SC/schedule -d tz=UTC -d default=1 -d from=00:00 -d to=00:00 -d content=2 -d audio=$AU2 -d volume=)" "ok=saved"
ok "...the screen's own volume then holds" "$(snd '.audio.title + " " + (.volume|tostring)')" "Eve 60"
post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=$SC -d audio_id=$AU2 > /dev/null
has "a slot may silence the screen" "$(post /contents/$SC/schedule -d tz=UTC -d default=1 -d from=00:00 -d to=00:00 -d content=2 -d audio=-1)" "ok=saved"
ok "...whose own audio then stops" "$(snd '.audio|type')" null
has "the screen's page says the schedule decides" "$(curl -s -b $J $B/devices/$ID)" "from schedule"
has "a slot that says nothing about sound is saved" "$(post /contents/$SC/schedule -d tz=UTC -d default=1 -d from=00:00 -d to=00:00 -d content=2)" "ok=saved"
ok "...and leaves the screen its own audio" "$(snd '.audio.title')" Eve
post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=$SC > /dev/null
has "the schedule is given audio for outside its slots" "$(post /contents/$SC/schedule -d tz=UTC -d default=1 -d default_audio=$AU2 -d default_volume=15 -d from=$(date -u -d '+2 hours' +%H:%M) -d to=$(date -u -d '+3 hours' +%H:%M) -d content=2 -d audio=-1 -d volume=)" "ok=saved"
ok "...which plays before the slot begins" "$(snd '.audio.title + " " + (.volume|tostring) + " " + .content.type')" "Eve 15 stream"
has "what is no audio cannot be picked as one, nor a volume of 250" "$(post /contents/$SC/schedule -d tz=UTC -d default=1 -d from=00:00 -d to=00:00 -d content=2 -d audio=1 -d volume=250)" "ok=saved"
ok "...both are saved as left to the screen" "$(snd '(.audio|type) + " " + (.volume|type)')" "null null"
post /contents/$SC/schedule -d tz=UTC -d default=1 -d from=00:00 -d to=00:00 -d content=2 -d audio=$AU2 -d volume=30 > /dev/null
PG=$(curl -s -b $J $B/schedules)
ok "the list of schedules names the audio and the volume" "$(echo "$PG" | grep -c 'bi-music-note-beamed"></i> Eve'):$(echo "$PG" | grep -c '30%')" "2:2"
ok "the schedule's page has them picked" "$(curl -s -b $J $B/contents/$SC | grep -c 'selected>Eve</option>\|value="30" selected')" 2
post /contents/$AU2/delete > /dev/null
ok "audio that was removed leaves the screen with its own; the volume stays" "$(snd '(.audio|type) + " " + (.volume|tostring)')" "null 30"
post /contents/$SC/schedule -d tz=UTC -d default=1 -d from=00:00 -d to=00:00 -d content=2 > /dev/null
ok "the device shows what the slot says" "$(now)" web
OTHER=$(( ($(date -u +%w) + 3) % 7 ))
has "the slot is limited to another weekday" "$(post /contents/$SC/schedule -d tz=UTC -d default=1 -d from=00:00 -d to=00:00 -d d0=$OTHER -d content=2)" "ok=saved"
ok "on other days the device shows the fallback" "$(sync '{"rev":"","wait":0}' | jq -r '.content.type + " " + .content.url')" "stream rtsp://10.0.0.5:8554/cam"
has "the slot is moved to later today" "$(post /contents/$SC/schedule -d tz=UTC -d default=0 -d from=$(date -u -d '+2 hours' +%H:%M) -d to=$(date -u -d '+3 hours' +%H:%M) -d content=2)" "ok=saved"
ok "before the slot the device shows the idle screen" "$(now)" blank
has "a schedule cannot show a schedule" "$(post /contents/$SC/schedule -d tz=UTC -d default=$SC -d from=00:00 -d to=00:00 -d content=$SC)" "ok=saved"
ok "...such a choice is saved as the idle screen" "$(now)" blank
has "a second slot is added below the first" "$(post /contents/$SC/schedule -d tz=UTC -d default=1 -d from=00:00 -d to=00:00 -d content=2 -d from=03:00 -d to=04:00 -d content=1)" "ok=saved"
ok "the page lists both slots and a row for another" "$(curl -s -b $J $B/contents/$SC | grep -c 'name="from"')" 3
has "a slot is removed with its button" "$(post /contents/$SC/schedule -d tz=UTC -d default=1 -d from=00:00 -d to=00:00 -d content=2 -d from=03:00 -d to=04:00 -d content=1 -d remove=0)" "ok=saved"
ok "the slot below it is what is left" "$(curl -s -b $J $B/contents/$SC | grep -o 'name="from" value="[0-9:]*"' | tr '\n' ' ')" 'name="from" value="03:00" name="from" value="" '
has "the schedule page renders in Indonesian" "$(curl -s -b "sf_lang=id; $(grep sf_session $J | awk '{print "sf_session="$7}')" $B/contents/$SC)" "Rentang waktu"
# The slot ends with the minute now running: a waiting screen must be told then, not at its next call.
END=$(date -u -d '+1 minute' +%H:%M)
if [ "$END" != "00:00" ] && [ "$(date -u +%S)" -lt 50 ]; then
  post /contents/$SC/schedule -d tz=UTC -d default=1 -d from=00:00 -d to=$END -d content=2 > /dev/null
  S=$(sync '{"rev":"","wait":0}'); REV=$(echo "$S" | jq -r .rev)
  ok "the slot holds until the minute it names" "$(echo "$S" | jq -r .content.type)" web
  for i in 1 2 3; do S=$(sync "{\"rev\":\"$REV\",\"wait\":30}"); [ "$(echo "$S" | jq -r .content.type)" != web ] && break; done
  SEC=$(date -u +%S.%N)
  ok "a waiting screen is told when the slot ends" "$(echo "$S" | jq -r .content.type)" stream
  ok "...within two seconds of that minute" "$(echo "$SEC < 2.0" | bc)" 1
else
  echo "skip  the end of a slot: too close to the next minute or to midnight to time it"
fi
has "removing the schedule works" "$(post /contents/$SC/delete)" "ok=removed"
ok "the device falls back to its group's content again" "$(now)" stream

# cameras, camera walls and browsers on the server (only where the helper programs are installed)
auth(){ code -H 'Content-Type: application/json' -d "$1" $B/internal/stream-auth; }
PAGE=$(curl -s -b $J $B/cameras)
has "the cameras page renders" "$PAGE" 'name="numbers"'
if ! echo "$PAGE" | grep -q 'alert-warning'; then
  has "a camera address the server cannot use is refused" "$(post /cameras -d name=Bad --data-urlencode 'url=file:///etc/passwd')" "err=cam_url"
  has "a bad list of channel numbers is refused" "$(post /cameras -d name=Cam --data-urlencode 'url=rtsp://h/{n}' -d numbers=abc)" "err=cam_numbers"
  has "cameras are added several at once" "$(post /cameras -d name=Cam --data-urlencode 'url=rtsp://viewer:s3cretpw@127.0.0.1:9/ch{n}' -d numbers=1-3,5)" "ok=saved"
  ok "each number became a camera" "$(curl -s -b $J $B/api/admin/streams | jq '.cameras|length')" 4
  ok "the panel never shows a camera's password" "$(curl -s -b $J $B/cameras | grep -c s3cretpw)" 0
  ok "a camera's picture needs a session" "$(code $B/cameras/1/snapshot.jpg)" 303
  R=$(post /contents -d name=Wall -d type=wall); W=$(echo "$R" | grep -o 'contents/[0-9]*' | grep -o '[0-9]*')
  has "a camera wall is created and opens its own page" "$R" "/contents/[0-9]*?ok=saved"
  has "the wall's layout is saved" "$(post /contents/$W/wall -d grid=2 -d fps=15 -d kbps=1500 -d cam=1 -d cam=2 -d cam=0 -d cam=999)" "ok=saved"
  PAGE=$(curl -s -b $J $B/contents/$W)
  ok "the wall page offers every camera to tick" "$(echo "$PAGE" | grep -c 'data-pick')" 4
  ok "...and shows what was saved: grid, rate, then the cameras cell by cell" "$(echo "$PAGE" | grep -o '<option value="[0-9]*" selected' | grep -o '[0-9]*' | tr '\n' ' ')" "2 15 1 2 "
  ok "a camera that does not exist is not kept in the layout" "$(curl -s -b $J $B/contents/$W | grep -c 'value="999"')" 0
  has "the device gets the wall" "$(post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=$W)" "ok=saved"
  S=$(sync '{"rev":"","wait":0}'); URL=$(echo "$S" | jq -r .content.url)
  ok "a wall reaches the device as a stream" "$(echo "$S" | jq -r .content.type)" stream
  has "its address is the relay, with the stream's key as the password" "$URL" "^rtsp://screen:[0-9a-f]\{32\}@127.0.0.1:18555/w$W\$"
  ok "no camera address reaches the device" "$(echo "$S" | grep -c 'ch1\|s3cretpw')" 0
  KEY=$(echo "$URL" | sed -E 's#.*screen:([0-9a-f]+)@.*#\1#')
  ok "the relay lets a screen with the key read" "$(auth "{\"action\":\"read\",\"ip\":\"10.1.2.3\",\"path\":\"w$W\",\"password\":\"$KEY\"}")" 200
  ok "...and nobody without it" "$(auth "{\"action\":\"read\",\"ip\":\"10.1.2.3\",\"path\":\"w$W\"}")" 401
  ok "a key opens only its own stream" "$(auth "{\"action\":\"read\",\"ip\":\"10.1.2.3\",\"path\":\"w999\",\"password\":\"$KEY\"}")" 401
  ok "a camera cannot be read from outside" "$(auth "{\"action\":\"read\",\"ip\":\"10.1.2.3\",\"path\":\"c1\",\"password\":\"$KEY\"}")" 401
  ok "nobody outside can publish" "$(auth "{\"action\":\"publish\",\"ip\":\"10.1.2.3\",\"path\":\"w$W\",\"password\":\"$KEY\"}")" 401
  ok "the server's own programs can" "$(auth "{\"action\":\"publish\",\"ip\":\"127.0.0.1\",\"path\":\"w$W\"}")" 200
  sleep 5
  ok "the server composes the wall while a screen shows it" "$(curl -s -b $J $B/api/admin/streams | jq -r ".walls[\"$W\"].state | type")" string
  R=$(post /contents -d name=WallByDay -d type=schedule -d tz=UTC); SW=$(echo "$R" | grep -o 'contents/[0-9]*' | grep -o '[0-9]*')
  post /contents/$SW/schedule -d tz=UTC -d default=0 -d from=00:00 -d to=00:00 -d content=$W > /dev/null
  has "the device gets a schedule that shows the wall" "$(post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=$SW)" "ok=saved"
  sync '{"rev":"","wait":0}' > /dev/null; sleep 5
  ok "the wall goes on being composed behind the schedule" "$(curl -s -b $J $B/api/admin/streams | jq -r ".walls[\"$W\"].state | type")" string
  has "...and reaches the device as a stream" "$(sync '{"rev":"","wait":0}' | jq -r .content.url)" "/w$W"
  post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=$W > /dev/null; post /contents/$SW/delete > /dev/null
  has "removing a camera works" "$(post /cameras/1/delete)" "ok=removed"
  ok "its cell in the wall becomes empty" "$(curl -s -b $J $B/contents/$W | grep -c '<option value="1" selected')" 0
  has "the wall page renders in Indonesian" "$(curl -s -b "sf_lang=id; $(grep sf_session $J | awk '{print "sf_session="$7}')" $B/contents/$W)" "Tata letak"
  has "removing the wall works" "$(post /contents/$W/delete)" "ok=removed"
  sleep 3
  ok "the server stops composing it" "$(curl -s -b $J $B/api/admin/streams | jq '.walls|length')" 0
  if curl -s -b $J $B/contents | grep -q '<option value="browser">'; then
    has "a browser with a bad address is refused" "$(post /contents -d name=Web -d type=browser -d url=ftp://x)" "err=url"
    R=$(post /contents -d name=Web -d type=browser --data-urlencode "url=$B/login"); BR=$(echo "$R" | grep -o 'contents/[0-9]*' | grep -o '[0-9]*')
    has "a browser on the server is created" "$R" "/contents/[0-9]*?ok=saved"
    has "one more than the server allows is refused" "$(post /contents -d name=Web2 -d type=browser -d url=https://example.com/)" "err=browser_limit"
    ok "working a browser needs the CSRF token" "$(code -b $J -d type=reload $B/contents/$BR/input)" 403
    has "an action the browser does not know is refused" "$(curl -s -b $J -d "csrf=$CSRF" -d type=key -d key=F13 $B/contents/$BR/input)" "error"
    has "an address that is not a web page is refused" "$(curl -s -b $J -d "csrf=$CSRF" -d type=nav --data-urlencode 'url=javascript:alert(1)' $B/contents/$BR/input)" "error"
    for i in $(seq 1 30); do [ "$(curl -s -b $J $B/api/admin/streams | jq -r ".browsers[\"$BR\"].url // \"\"")" != "" ] && break; sleep 1; done
    has "the browser opens its start page" "$(curl -s -b $J $B/api/admin/streams | jq -r ".browsers[\"$BR\"].url")" "/login"
    ok "its screen can be seen in the panel" "$(curl -s -b $J -o /dev/null -w '%{http_code} %{content_type}' $B/contents/$BR/preview.jpg)" "200 image/jpeg"
    has "typing into it is accepted" "$(curl -s -b $J -d "csrf=$CSRF" -d type=text --data-urlencode 'text=señal' $B/contents/$BR/input)" '"ok"'
    has "removing the browser works" "$(post /contents/$BR/delete)" "ok=removed"
  else
    echo "skip  browsers on the server: helper programs are not installed"
  fi
  # recorders: the server asks a device which channels it has. The device here is the
  # server's own relay, with a test picture published as w900.
  has "a recorder with a bad address is refused" "$(post /recorders -d name=NVR -d 'host=bad host')" "err=rec_host"
  has "a recorder that cannot be reached is still saved" "$(post /recorders -d name=NVR -d host=127.0.0.1 -d port=9 -d channels=1-4)" "/recorders/1"
  has "...and its page says why nothing was found" "$(curl -s -b $J $B/recorders/1)" "could not connect"
  post /recorders -d id=1 -d name=NVR -d host=127.0.0.1 -d port=18089 -d channels=1-4 > /dev/null
  has "a port that does not speak RTSP is told apart" "$(curl -s -b $J $B/recorders/1)" "not an RTSP service"
  ffmpeg -nostdin -loglevel error -re -f lavfi -i testsrc=size=320x180:rate=5 -c:v libx264 -preset ultrafast -g 5 -f rtsp -rtsp_transport tcp rtsp://127.0.0.1:18555/w900 > /dev/null 2>&1 & FF=$!
  sleep 3
  post /recorders -d id=1 -d name=NVR -d host=127.0.0.1 -d port=18555 --data-urlencode 'path=/w{n}00' -d channels=7-9 > /dev/null
  PAGE=$(curl -s -b $J $B/recorders/1)
  ok "fetching cameras finds the one channel that has video" "$(echo "$PAGE" | grep -c 'name="ch"')" 1
  has "...and its codec" "$PAGE" "H.264"
  ok "a picture of it can be fetched" "$(curl -s -b $J -o /dev/null -w '%{http_code} %{content_type}' $B/recorders/1/channel/9/snapshot.jpg)" "200 image/jpeg"
  ok "a channel that was not found has no picture" "$(code -b $J $B/recorders/1/channel/8/snapshot.jpg)" 404
  has "a found channel becomes a camera with the name given" "$(post /recorders/1/cameras -d ch=9 --data-urlencode 'name_9=Front door')" "/cameras?ok=saved"
  has "the camera says where it came from" "$(curl -s -b $J $B/cameras)" 'href="/recorders/1">NVR</a>'
  has "it is not offered twice" "$(post /recorders/1/cameras -d ch=9)" "err=rec_none_selected"
  post /recorders -d id=1 -d name=NVR -d host=127.0.0.1 -d port=18555 --data-urlencode 'path=/w{n}00' -d channels=7-9 -d username=viewer -d password=s3cretpw2 > /dev/null
  has "a changed account reaches the recorder's cameras" "$(curl -s -b $J $B/cameras)" 'rtsp://viewer:\*\*\*@127.0.0.1:18555/w900'
  ok "the recorder's password is never shown" "$(curl -s -b $J $B/cameras $B/recorders/1 | grep -c s3cretpw2)" 0
  # the other stream of a channel: offered only where the recorder's path says which one it names
  FD=$(curl -s -b $J $B/cameras | grep -B2 'value="Front door"' | grep -o 'name="id" value="[0-9]*"' | grep -o '[0-9]*')
  ok "a path that names no stream offers no choice of one" "$(curl -s -b $J $B/cameras | grep -c 'name="stream"')" 0
  post /recorders -d id=1 -d name=NVR -d host=127.0.0.1 -d port=18555 --data-urlencode 'path=/Streaming/Channels/{n}02' -d channels=7-9 > /dev/null
  has "a path with a sub stream in it is followed" "$(curl -s -b $J $B/cameras)" '127.0.0.1:18555/Streaming/Channels/902'
  ok "...and the camera is offered the main stream too" "$(curl -s -b $J $B/cameras | grep -c '<option value="sub" selected>')" 1
  has "the camera is moved to its main stream" "$(post /cameras -d id=$FD --data-urlencode 'name=Front door' -d enabled=1 -d stream=main)" "ok=saved"
  PAGE=$(curl -s -b $J $B/cameras)
  has "its address is now the main stream's" "$PAGE" '127.0.0.1:18555/Streaming/Channels/901'
  ok "...the choice is remembered, and it still follows its recorder" "$(echo "$PAGE" | grep -c '<option value="main" selected>'):$(echo "$PAGE" | grep -c 'href="/recorders/1">NVR</a> · ')" "1:1"
  post /recorders -d id=1 -d name=NVR -d host=127.0.0.1 -d port=18555 --data-urlencode 'path=/Streaming/Channels/{n}02' -d channels=7-9 -d username=viewer -d password=s3cretpw3 > /dev/null
  has "a changed account keeps the camera on its main stream" "$(curl -s -b $J $B/cameras)" 'rtsp://viewer:\*\*\*@127.0.0.1:18555/Streaming/Channels/901'
  has "the camera goes back to the sub stream" "$(post /cameras -d id=$FD --data-urlencode 'name=Front door' -d enabled=1 -d stream=sub)" "ok=saved"
  has "its address is the sub stream's again" "$(curl -s -b $J $B/cameras)" '127.0.0.1:18555/Streaming/Channels/902'
  post /cameras -d id=$FD --data-urlencode 'name=Front door' -d enabled=1 -d stream=main > /dev/null
  post /recorders -d id=1 -d name=NVR -d host=127.0.0.1 -d port=18555 --data-urlencode 'path=/w{n}00' -d channels=7-9 -d username=viewer -d password=s3cretpw2 > /dev/null
  has "back on a path without streams the camera has the one address" "$(curl -s -b $J $B/cameras)" 'rtsp://viewer:\*\*\*@127.0.0.1:18555/w900'
  # A recorder goes on describing a channel whose camera is gone. Such a camera
  # answers and sends nothing, and must not take a wall down with it.
  if command -v python3 > /dev/null; then
    python3 "$(dirname "$0")/silent-rtsp.py" 18556 > /dev/null 2>&1 & SIL=$!
    post /cameras -d name=Silent --data-urlencode 'url=rtsp://127.0.0.1:18556/live' > /dev/null
    R=$(post /contents -d name=Wall2 -d type=wall); W2=$(echo "$R" | grep -o 'contents/[0-9]*' | grep -o '[0-9]*')
    post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=$W2 > /dev/null; sync '{"rev":"","wait":0}' > /dev/null
    wallis(){ curl -s -b $J $B/api/admin/streams | jq -r ".walls[\"$W2\"].text"; }
    GOOD='^Running · [1-9][0-9]* fps · 1 cameras, 4 without signal$'
    for i in $(seq 1 60); do wallis | grep -q "$GOOD" && break; sleep 1; done
    has "a wall runs with the one camera that sends" "$(wallis)" "$GOOD"
    sleep 30 # longer than the relay waits for a camera that says nothing
    has "...and goes on running" "$(wallis)" "$GOOD"
    ok "the camera that only answers counts as having no signal" "$(curl -s -b $J $B/api/admin/streams | jq '[.cameras[] | select(.state == "live")] | length')" 1
    ok "the composer was not started again" "$(grep -c 'wall [0-9]*: ffmpeg stopped' $D/log)" 0
    post /devices/$ID -d name=Lobby -d group_id=1 -d content_id= > /dev/null
    post /contents/$W2/delete > /dev/null
    kill $SIL 2>/dev/null; wait $SIL 2>/dev/null
  else
    echo "skip  a camera that answers and never sends: python3 is not installed"
  fi
  kill $FF 2>/dev/null; wait $FF 2>/dev/null
  has "removing a recorder works" "$(post /recorders/1/delete)" "ok=removed"
  has "...and keeps its cameras" "$(curl -s -b $J $B/cameras)" 'value="Front door"'
  has "the device goes back to its group's content" "$(post /devices/$ID -d name=Lobby -d group_id=1 -d content_id=)" "ok=saved"
else
  echo "skip  camera walls: helper programs are not installed"
fi

has "removing the device works" "$(post /devices/$ID/delete)" "ok=removed"
ok "a removed device is told to register again" "$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "Authorization: Bearer $TOKEN" -d '{}' $B/api/v1/device/sync)" 401
# turning a waiting screen away: rejected goes back to asking, blocked stays out
reg(){ curl -s -X POST -H 'Content-Type: application/json' -d "{\"model\":\"$1\",\"install_id\":\"$2\"}" $B/api/v1/devices/register; }
dsync(){ curl -s -X POST -H "Authorization: Bearer $1" -d '{"rev":"","wait":0}' $B/api/v1/device/sync; }
pend(){ curl -s -b $J $B/devices | grep -o 'id="adopt-[0-9]*"' | sort -u | wc -l; }
rowof(){ curl -s -b $J $B/devices | grep -B2 -A12 "$1" | grep -o "devices/[0-9]*/$2" | head -1 | cut -d/ -f2; }
P0=$(pend)
TA=$(reg "Stray TV" install-aaaaaaaaaaaaaaaa | jq -r .token)
ok "a screen that registers waits for adoption" "$(pend)" $((P0+1))
TA2=$(reg "Stray TV" install-aaaaaaaaaaaaaaaa | jq -r .token)
ok "the same installation registering again is not listed twice" "$(pend)" $((P0+1))
ok "...and its earlier token is forgotten" "$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "Authorization: Bearer $TA" -d '{}' $B/api/v1/device/sync)" 401
RID=$(rowof "Stray TV" reject)
has "the waiting screen is rejected" "$(post /devices/$RID/reject)" "ok=rejected"
ok "a rejected screen is told so, and nothing else" "$(dsync $TA2 | jq -r '.status + " " + (.pairing_code|type) + " " + (.content|type)')" "rejected null null"
ok "it no longer waits in the panel" "$(pend)" $P0
has "rejecting it twice is refused" "$(post /devices/$RID/reject)" "err=gone"
ok "a rejected screen cannot be adopted" "$(post /devices/$RID/adopt -d code=AAAAAA -d name=X | grep -c err=gone)" 1
TB=$(reg "Stray TV" install-aaaaaaaaaaaaaaaa | jq -r .token)
ok "it may ask again, and waits once more" "$(pend) $(dsync $TB | jq -r .status)" "$((P0+1)) pending"
BID=$(rowof "Stray TV" block)
has "the waiting screen is blocked" "$(post /devices/$BID/block)" "ok=blocked"
ok "a blocked screen is told so" "$(dsync $TB | jq -r .status)" blocked
ok "it does not wait in the panel, and is listed as blocked" "$(pend) $(curl -s -b $J $B/devices | grep -c 'id="blocked"')" "$P0 1"
ok "the blocked installation cannot register again" "$(curl -s -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"install_id":"install-aaaaaaaaaaaaaaaa"}' $B/api/v1/devices/register)" 403
ok "another installation still can" "$(reg "Other TV" install-bbbbbbbbbbbbbbbb | jq -r '.token|length')" 64
has "unblocking works" "$(post /devices/$BID/delete)" "ok=unblocked"
ok "the list of blocked screens is gone with its last entry" "$(curl -s -b $J $B/devices | grep -c 'id="blocked"')" 0
ok "an unblocked screen with its old token registers again" "$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "Authorization: Bearer $TB" -d '{}' $B/api/v1/device/sync)" 401
ok "an install id that is not one is ignored" "$(reg "Odd TV" 'x y' | jq -r '.token|length')" 64
for i in $(seq 1 2); do curl -s -o /dev/null -X POST $B/api/v1/devices/register; done
ok "the eleventh registration from one address is refused" "$(code -X POST $B/api/v1/devices/register)" 429
ok "wrong password is refused" "$(curl -s -d 'username=tester&password=wrongwrongwrong' $B/login | grep -c alert-danger)" 1
# ---- more than one user, changing and forgetting passwords
J2=$D/jar2; J3=$D/jar3
PW2=$(head -c 12 /dev/urandom | base64); PW3=$(head -c 12 /dev/urandom | base64); PW4=$(head -c 12 /dev/urandom | base64)
newuser(){ post /users --data-urlencode "username=$1" --data-urlencode "password=$2" --data-urlencode "password2=${3:-$2}"; }
has "an administrator adds a user" "$(newuser second "$PW2")" "ok=user_added"
has "the same name in other letters is refused" "$(newuser SECOND "$PW2")" "err=user_taken"
has "a short password is refused" "$(newuser third short)" "err=password_short"
has "two different passwords are refused" "$(newuser third "$PW2" "${PW2}x")" "err=password_match"
has "a password over 72 characters is refused" "$(newuser third "$(printf 'a%.0s' $(seq 1 73))")" "err=password_long"
has "a bad user name is refused" "$(newuser 'x y' "$PW2")" "err=username"
ok "the new user signs in" "$(code -c $J2 --data-urlencode username=second --data-urlencode "password=$PW2" $B/login)" 303
ok "and again from a second browser" "$(code -c $J3 --data-urlencode username=second --data-urlencode "password=$PW2" $B/login)" 303
CSRF2=$(curl -s -b $J2 $B/devices | grep -o 'name="csrf" value="[0-9a-f]*"' | head -1 | cut -d'"' -f4)
post2(){ local path=$1; shift; curl -s -o /dev/null -w '%{http_code} %{redirect_url}' -b $J2 -d "csrf=$CSRF2" "$@" "$B$path"; }
has "both users are listed" "$(curl -s -b $J2 $B/users)" "tester"
SID=$(curl -s -b $J $B/users | grep -o 'action="/users/[0-9]*/delete"' | grep -o '[0-9]*')
ok "the other user's row has a delete button, one's own does not" "$(curl -s -b $J $B/users | grep -c 'action="/users/[0-9]*/delete"')" 1
has "the login page tells how to reset a forgotten password" "$(curl -s $B/login)" "sudo screenherd user reset"
ok "a wrong current password is refused" "$(curl -s -b $J2 -d "csrf=$CSRF2" -d current=wrongwrongwrong --data-urlencode "password=$PW3" --data-urlencode "password2=$PW3" $B/account | grep -c alert-danger)" 1
ok "the new password may not equal the current one" "$(curl -s -b $J2 -d "csrf=$CSRF2" --data-urlencode "current=$PW2" --data-urlencode "password=$PW2" --data-urlencode "password2=$PW2" $B/account | grep -c alert-danger)" 1
has "a user changes their own password" "$(post2 /account --data-urlencode "current=$PW2" --data-urlencode "password=$PW3" --data-urlencode "password2=$PW3")" "ok=password_changed"
ok "the browser that changed it stays signed in" "$(code -b $J2 $B/users)" 200
ok "another browser of the same user is signed out" "$(code -b $J3 $B/users)" 303
ok "the old password no longer works" "$(curl -s -d username=second --data-urlencode "password=$PW2" $B/login | grep -c alert-danger)" 1
ok "the new one does" "$(code -c $J3 --data-urlencode username=second --data-urlencode "password=$PW3" $B/login)" 303
has "one cannot remove oneself" "$(post2 /users/$SID/delete)" "err=self_delete"
has "another user's password can be set from the panel" "$(post /users/$SID/password --data-urlencode "password=$PW4" --data-urlencode "password2=$PW4")" "ok=password_reset"
ok "that user is signed out everywhere" "$(code -b $J2 $B/users) $(code -b $J3 $B/users)" "303 303"
ok "the password set for them works" "$(code -c $J2 --data-urlencode username=second --data-urlencode "password=$PW4" $B/login)" 303
ok "the administrator was not signed out by any of this" "$(code -b $J $B/users)" 200
DATA=$D/data
has "the console lists users" "$("$BIN" user list -data "$DATA")" "second"
OUT=$("$BIN" user reset second -data "$DATA"); has "the console makes up a new password" "$OUT" "New password:"
PW5=$(echo "$OUT" | sed -n 's/^New password: //p')
ok "a reset from the console signs the user out" "$(code -b $J2 $B/users)" 303
ok "the console's password works" "$(code -c $J2 --data-urlencode username=second --data-urlencode "password=$PW5" $B/login)" 303
ok "and the one before it does not" "$(curl -s -d username=second --data-urlencode "password=$PW4" $B/login | grep -c alert-danger)" 1
PW6=$(head -c 12 /dev/urandom | base64)
has "the console takes a chosen password from stdin" "$(echo "$PW6" | "$BIN" user reset second -stdin -data "$DATA")" "signed out everywhere"
ok "the chosen password works" "$(code -c $J2 --data-urlencode username=second --data-urlencode "password=$PW6" $B/login)" 303
ok "the console refuses a user that does not exist" "$("$BIN" user reset nobody -data "$DATA" 2>&1 | grep -c 'no user called')" 1
ok "the administrator is still signed in after console resets" "$(code -b $J $B/users)" 200
has "a user is removed" "$(post /users/$SID/delete)" "ok=user_removed"
ok "a removed user cannot sign in" "$(curl -s -d username=second --data-urlencode "password=$PW6" $B/login | grep -c alert-danger)" 1
ok "the updates page needs a sign-in" "$(code $B/update)" 303
ok "the updates page opens" "$(code -b $J $B/update)" 200
has "the updates page says checking is off" "$(curl -s -b $J $B/update)" "switched off on this server"
has "the menu has the updates entry" "$(curl -s -b $J $B/)" 'href="/update"'
has "the update state is reported" "$(curl -s -b $J $B/api/admin/update)" '"state":"idle"'
has "checking while it is off is refused" "$(post /update/check)" "err=update_off"
has "updating without a newer version is refused" "$(post /update/apply)" "err=update_none"
has "the dashboard offers the players" "$(curl -s -b $J $B/)" "Download the player"
ok "the console version flag works" "$("$BIN" -version | grep -c '^[0-9]')" 1
grep -iE "panic|error" $D/log | head -5
[ $FAIL = 0 ] && echo "ALL PASSED" || echo "SOME FAILED"
exit $FAIL
