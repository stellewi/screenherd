package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	maxPending   = 100
	onlineWindow = 75 // seconds since last sync before a device counts as offline
)

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// installIDPattern is what a player may call itself: random, and its own.
var installIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{16,64}$`)

func (a *App) handleRegister(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow(a.regTimes, ip, 10, time.Hour) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many registrations from this address"})
		return
	}
	if n, err := a.store.PendingCount(); err != nil || n >= maxPending {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many devices are waiting for adoption"})
		return
	}
	var in map[string]any
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in)
	hw := map[string]string{}
	for _, k := range []string{"platform", "model", "manufacturer", "os_version", "app_version", "resolution"} {
		if s, ok := in[k].(string); ok && s != "" {
			hw[k] = clip(s, 80)
		}
	}
	install, _ := in["install_id"].(string)
	if !installIDPattern.MatchString(install) {
		install = ""
	}
	if a.store.InstallBlocked(install) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "blocked"})
		return
	}
	uid, token := "d-"+randomHex(4), randomHex(32)
	if err := a.store.CreateDevice(uid, hashToken(token), newPairingCode(), hw, ip, install); err != nil {
		log.Printf("register: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not register"})
		return
	}
	log.Printf("device %s registered from %s (%s %s)", uid, ip, hw["manufacturer"], hw["model"])
	a.hub.Notify()
	writeJSON(w, http.StatusOK, map[string]string{"device_uid": uid, "token": token})
}

// deviceState is what a device should currently show, plus a revision of it.
func (a *App) deviceState(r *http.Request, d *Device) (map[string]any, error) {
	st := map[string]any{"status": d.Status}
	switch d.Status {
	case "pending":
		st["pairing_code"] = d.PairingCode
	case "rejected", "blocked": // nothing but the word: the player leaves
	default:
		st["name"] = d.Name
		content := map[string]any{"type": "blank"}
		c, err := a.store.EffectiveContent(d)
		if err != nil {
			return nil, err
		}
		switch {
		case c == nil || c.Type == "audio": // audio is no picture; it is assigned on its own
		case c.Type == "playlist":
			if content, err = a.playlistContent(c); err != nil {
				return nil, err
			}
		case c.Type == "wall" || c.Type == "browser":
			content = a.streamContent(r, c)
		default:
			content = map[string]any{"type": c.Type, "title": c.Name}
			if c.URL != "" {
				content["url"] = c.URL
			}
		}
		st["content"] = content
		audio, volume, err := a.store.EffectiveSound(d)
		if err != nil {
			return nil, err
		}
		if audio != nil {
			if st["audio"], err = a.audioContent(audio); err != nil {
				return nil, err
			}
		}
		if volume >= 0 {
			st["volume"] = volume
		}
	}
	b, _ := json.Marshal(st) // map keys are sorted, so this is stable
	sum := sha256.Sum256(b)
	st["rev"] = hex.EncodeToString(sum[:4])
	return st, nil
}

func (a *App) handleSync(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) != 64 {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing token"})
		return
	}
	th := hashToken(token)
	var in struct {
		Rev     string `json:"rev"`
		Wait    int    `json:"wait"`
		Version string `json:"app_version"` // sent since player 0.3.0, so an update is noticed
		Status  *struct {
			State  string `json:"state"`
			Detail string `json:"detail"`
		} `json:"status"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in)
	wait := time.Duration(min(max(in.Wait, 0), 30)) * time.Second
	deadline := time.Now().Add(wait)
	ip := clientIP(r)
	first := true
	for {
		ch := a.hub.Wait() // taken before reading, so no change is missed
		d, err := a.store.DeviceByToken(th)
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown device"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server error"})
			return
		}
		if first {
			first = false
			if v := clip(in.Version, 40); v != "" && v != d.HW["app_version"] {
				a.store.SetDeviceVersion(d, v)
			}
			if in.Status != nil {
				state := in.Status.State
				switch state {
				case "idle", "loading", "playing", "error":
				default:
					state = ""
				}
				a.store.TouchDevice(d.ID, ip, state, clip(in.Status.Detail, 200), true)
			} else {
				a.store.TouchDevice(d.ID, ip, "", "", false)
			}
		}
		st, err := a.deviceState(r, d)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server error"})
			return
		}
		left := time.Until(deadline)
		if st["rev"] != in.Rev || left <= 0 {
			a.store.TouchDevice(d.ID, ip, "", "", false)
			writeJSON(w, http.StatusOK, st)
			return
		}
		select {
		case <-ch:
		case <-time.After(left):
		case <-r.Context().Done():
			return
		}
	}
}
