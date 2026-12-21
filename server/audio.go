package main

// Audio: sound a screen plays whatever it shows, such as music on an information
// board. It is assigned to a screen or a group next to the content, together
// with how loud the screen is.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// AudioConfig is what an audio content stores besides its tracks and address.
type AudioConfig struct {
	Shuffle bool `json:"shuffle"` // tracks in random order
}

func parseAudio(raw string) AudioConfig {
	var c AudioConfig
	_ = json.Unmarshal([]byte(raw), &c)
	return c
}

// validAudioURL accepts what a player can open as an audio stream over HTTP.
func validAudioURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}

// formVolume reads a volume from a form: 0 to 100, or -1 for "leave it alone".
func formVolume(r *http.Request, name string) int {
	n, err := strconv.Atoi(strings.TrimSpace(r.FormValue(name)))
	if err != nil || n < 0 || n > 100 {
		return -1
	}
	return n
}

// audioID reads the audio a form picked; anything that is not an audio content counts as none.
func (a *App) audioID(r *http.Request, name string) sql.NullInt64 {
	id := formID(r, name)
	if id.Valid {
		if c, err := a.store.Content(id.Int64); err != nil || c.Type != "audio" {
			return sql.NullInt64{}
		}
	}
	return id
}

// visualID reads the content a form picked for the picture; an audio content is not one.
func (a *App) visualID(r *http.Request, name string) sql.NullInt64 {
	id := formID(r, name)
	if id.Valid {
		if c, err := a.store.Content(id.Int64); err == nil && c.Type == "audio" {
			return sql.NullInt64{}
		}
	}
	return id
}

// EffectiveSound is what a screen plays besides its picture and how loud it is:
// its own audio and volume or, failing that, its group's, unless the schedule
// it shows says otherwise for this time of day. The volume is -1
// where nobody set one, and the screen is then left as it is.
func (s *Store) EffectiveSound(d *Device) (*Content, int, error) {
	id, volume := d.AudioID, d.Volume
	if d.GroupID.Valid && (!id.Valid || volume < 0) {
		var gid sql.NullInt64
		var gvol int
		err := s.db.QueryRow(`SELECT audio_id, volume FROM groups WHERE id=?`, d.GroupID.Int64).Scan(&gid, &gvol)
		switch {
		case err == nil:
			if !id.Valid {
				id = gid
			}
			if volume < 0 {
				volume = gvol
			}
		case !errors.Is(err, sql.ErrNoRows):
			return nil, -1, err
		}
	}
	// A schedule the screen shows may say what plays during a time slot and
	// how loud; that goes before what the screen and its group were given.
	if shown, err := s.assigned(d); err != nil {
		return nil, -1, err
	} else if shown != nil && shown.Type == "schedule" {
		audio, level := parseSchedule(shown.Config).SoundAt(time.Now())
		if level >= 0 {
			volume = level
		}
		switch {
		case audio == silence:
			id.Valid = false
		case audio > 0:
			if c, err := s.Content(audio); err == nil && c.Type == "audio" {
				return c, volume, nil
			} else if err != nil && !errors.Is(err, ErrNotFound) {
				return nil, -1, err
			} // an audio that is gone leaves the screen with its own
		}
	}
	if !id.Valid {
		return nil, volume, nil
	}
	c, err := s.Content(id.Int64)
	if errors.Is(err, ErrNotFound) || err == nil && c.Type != "audio" {
		return nil, volume, nil
	}
	return c, volume, err
}

// audioContent is the "audio" object a screen gets.
func (a *App) audioContent(c *Content) (map[string]any, error) {
	items, err := a.store.Items(c.ID)
	if err != nil {
		return nil, err
	}
	tracks := []map[string]any{}
	for _, it := range items {
		if it.Role == "audio" && it.Media.Kind == "audio" {
			tracks = append(tracks, map[string]any{"kind": "audio", "name": it.Media.Name, "size": it.Media.Size, "sha256": it.Media.SHA256,
				"url": "/api/v1/device/media/" + strconv.FormatInt(it.Media.ID, 10)})
		}
	}
	out := map[string]any{"title": c.Name, "shuffle": parseAudio(c.Config).Shuffle, "items": tracks}
	if c.URL != "" {
		out["url"] = c.URL
	}
	return out, nil
}

// handleAudioSave stores an audio content's stream address and playing order.
func (a *App) handleAudioSave(w http.ResponseWriter, r *http.Request, v View) {
	c, self, ok := a.contentOf(w, r, "audio")
	if !ok {
		return
	}
	address := clip(r.FormValue("url"), 500)
	if address != "" && !validAudioURL(address) {
		back(w, r, self, "err", "audio_url")
		return
	}
	c.URL = address
	if err := a.store.SaveContent(c); err != nil {
		a.fail(w, err)
		return
	}
	raw, _ := json.Marshal(AudioConfig{Shuffle: r.FormValue("shuffle") != ""})
	if err := a.store.SetContentConfig(c.ID, string(raw)); err != nil {
		a.fail(w, err)
		return
	}
	a.changed()
	back(w, r, self, "ok", "saved")
}

// Visuals are the contents a screen can show; Audios those it can play besides.
func (l *lists) Visuals() (out []Content) {
	for _, c := range l.Contents {
		if c.Type != "audio" {
			out = append(out, c)
		}
	}
	return
}

func (l *lists) Audios() (out []Content) {
	for _, c := range l.Contents {
		if c.Type == "audio" {
			out = append(out, c)
		}
	}
	return
}

// Volumes are the steps a volume can be set to in the panel: every step up to
// 10, where one step of a TV can be the difference between a whisper and a
// room full of sound, and every fifth from there.
func (l *lists) Volumes() (out []int) {
	for n := 0; n <= 100; n++ {
		if n <= 10 || n%5 == 0 {
			out = append(out, n)
		}
	}
	return
}

// hasSound tells whether a player of this version plays audio and sets the
// volume. Those came with 0.3.0; an unknown version is given the benefit of the doubt.
func hasSound(version string) bool {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return true
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	return err1 != nil || err2 != nil || major > 0 || minor >= 3
}
