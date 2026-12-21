package main

// Schedules: content that shows other content by the clock. The server works
// out what a schedule means at this moment, so a screen is only ever told the
// content to show now and needs to know nothing about schedules.

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxSlots = 24
	// warmUp is how long before a slot begins the server treats its content as
	// in use, so that a camera wall is already being built when screens switch.
	warmUp = 45 * time.Second
)

// Slot is one stretch of the day and what is shown during it.
type Slot struct {
	From    string `json:"from"`             // "HH:MM" on the schedule's clock
	To      string `json:"to"`               // the minute it ends; not later than From means that time on the next day
	Days    []int  `json:"days"`             // weekdays it begins on, 0 = Sunday; none means every day
	Content int64  `json:"content"`          // 0 shows the idle screen
	Audio   int64  `json:"audio,omitempty"`  // what plays besides: 0 leaves it to the screen, silence is -1
	Volume  *int   `json:"volume,omitempty"` // 0 to 100; without one the screen's own volume holds
}

// silence is the audio of a slot during which nothing plays.
const silence = -1

// Vol is the slot's volume, or -1 where it leaves the volume to the screen.
func (s Slot) Vol() int { return vol(s.Volume) }

func vol(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}

// level keeps a volume that makes sense and drops any other.
func level(p *int) *int {
	if p == nil || *p < 0 || *p > 100 {
		return nil
	}
	return p
}

// ScheduleConfig is what a schedule content stores.
type ScheduleConfig struct {
	TZ      string `json:"tz"`               // IANA name of the time zone the times are in
	Default int64  `json:"default"`          // shown outside every slot; 0 shows the idle screen
	Slots   []Slot `json:"slots"`            // the first one that applies wins
	Audio   int64  `json:"audio,omitempty"`  // outside every slot, as in a slot
	Volume  *int   `json:"volume,omitempty"` // outside every slot, as in a slot
}

// Vol is the volume outside every slot, or -1 where that is left to the screen.
func (c ScheduleConfig) Vol() int { return vol(c.Volume) }

// minutes turns "HH:MM" into minutes after midnight.
func minutes(s string) (int, bool) {
	h, m, ok := strings.Cut(s, ":")
	if !ok || len(h) != 2 || len(m) != 2 {
		return 0, false
	}
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

func (c *ScheduleConfig) normalize() {
	if _, err := time.LoadLocation(c.TZ); err != nil || c.TZ == "" || c.TZ == "Local" {
		c.TZ = "UTC"
	}
	if c.Audio < silence {
		c.Audio = 0
	}
	c.Volume = level(c.Volume)
	var keep []Slot
	for _, s := range c.Slots {
		if s.Audio < silence {
			s.Audio = 0
		}
		s.Volume = level(s.Volume)
		_, ok1 := minutes(s.From)
		_, ok2 := minutes(s.To)
		if !ok1 || !ok2 || len(keep) == maxSlots {
			continue
		}
		on := map[int]bool{}
		for _, d := range s.Days {
			if d >= 0 && d <= 6 {
				on[d] = true
			}
		}
		s.Days = nil
		if len(on) < 7 { // all seven is the same as none: every day
			for d := range on {
				s.Days = append(s.Days, d)
			}
			sort.Ints(s.Days)
		}
		keep = append(keep, s)
	}
	c.Slots = keep
}

func parseSchedule(raw string) ScheduleConfig {
	var c ScheduleConfig
	_ = json.Unmarshal([]byte(raw), &c)
	c.normalize()
	return c
}

// newSchedule is the schedule a new content starts as: no slots, on the clock
// of the browser it was made in.
func newSchedule(tz string) string {
	c := ScheduleConfig{TZ: tz}
	if _, err := time.LoadLocation(tz); err != nil || tz == "" {
		c.TZ = time.Local.String()
	}
	c.normalize()
	raw, _ := json.Marshal(c)
	return string(raw)
}

func (c ScheduleConfig) loc() *time.Location {
	if l, err := time.LoadLocation(c.TZ); err == nil {
		return l
	}
	return time.UTC
}

func (s Slot) on(weekday int) bool {
	if len(s.Days) == 0 {
		return true
	}
	for _, d := range s.Days {
		if d == weekday {
			return true
		}
	}
	return false
}

// slotAt is the slot that applies at t, or nil outside every slot.
func (c ScheduleConfig) slotAt(t time.Time) *Slot {
	t = t.In(c.loc())
	m, day := t.Hour()*60+t.Minute(), int(t.Weekday())
	for i := range c.Slots {
		s := &c.Slots[i]
		from, _ := minutes(s.From)
		to, _ := minutes(s.To)
		if from < to {
			if s.on(day) && m >= from && m < to {
				return s
			}
			continue
		}
		// It runs past midnight, or around the clock when both times are the
		// same: the part before midnight belongs to the day it began on.
		if s.on(day) && m >= from || s.on((day+6)%7) && m < to {
			return s
		}
	}
	return nil
}

// At is the content the schedule shows at t; 0 is the idle screen.
func (c ScheduleConfig) At(t time.Time) int64 {
	if s := c.slotAt(t); s != nil {
		return s.Content
	}
	return c.Default
}

// SoundAt is what the schedule says about sound at t: the audio to play (0
// leaves that to the screen, silence stops it) and the volume (-1 leaves it).
func (c ScheduleConfig) SoundAt(t time.Time) (int64, int) {
	if s := c.slotAt(t); s != nil {
		return s.Audio, s.Vol()
	}
	return c.Audio, c.Vol()
}

// Next is the first moment after t at which a slot begins or ends, or the zero
// time when there are no slots.
func (c ScheduleConfig) Next(t time.Time) time.Time {
	var next time.Time
	t = t.In(c.loc())
	for _, s := range c.Slots {
		for _, hhmm := range []string{s.From, s.To} {
			m, _ := minutes(hhmm)
			at := time.Date(t.Year(), t.Month(), t.Day(), m/60, m%60, 0, 0, t.Location())
			if !at.After(t) {
				at = time.Date(t.Year(), t.Month(), t.Day()+1, m/60, m%60, 0, 0, t.Location())
			}
			if next.IsZero() || at.Before(next) {
				next = at
			}
		}
	}
	return next
}

// Resolve turns a schedule into the content it shows at the given moment. Any
// other content is returned as it is. A schedule never shows another schedule.
func (s *Store) Resolve(c *Content, at time.Time) (*Content, error) {
	if c == nil || c.Type != "schedule" {
		return c, nil
	}
	id := parseSchedule(c.Config).At(at)
	if id == 0 {
		return nil, nil
	}
	t, err := s.Content(id)
	if errors.Is(err, ErrNotFound) || err == nil && (t.Type == "schedule" || t.Type == "audio") {
		return nil, nil
	}
	return t, err
}

// schedules lists the schedule contents by id.
func (s *Store) schedules() (map[int64]ScheduleConfig, error) {
	rows, err := s.db.Query(`SELECT id, config FROM contents WHERE type='schedule'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]ScheduleConfig{}
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		out[id] = parseSchedule(raw)
	}
	return out, rows.Err()
}

// Clock tells screens and the stream helpers when a schedule moves on. It
// sleeps until the next slot begins or ends, or until something in the panel
// changed, which may have been a schedule's times.
func (a *App) Clock() {
	last := ""
	for {
		now := time.Now()
		wait := 30 * time.Second
		if all, err := a.store.schedules(); err == nil {
			ids := make([]int64, 0, len(all))
			for id := range all {
				ids = append(ids, id)
			}
			sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
			var sig strings.Builder
			for _, id := range ids {
				c := all[id]
				sig.WriteString(strconv.FormatInt(id, 10) + ":" + strconv.FormatInt(c.At(now), 10) + ":" + strconv.FormatInt(c.At(now.Add(warmUp)), 10))
				audio, volume := c.SoundAt(now)
				sig.WriteString(":" + strconv.FormatInt(audio, 10) + ":" + strconv.Itoa(volume) + ";")
				if next := c.Next(now); !next.IsZero() {
					for _, at := range []time.Time{next.Add(-warmUp), next} { // when its content warms up, and when it begins
						if d := at.Sub(now); d > 0 && d < wait {
							wait = d
						}
					}
				}
			}
			if s := sig.String(); s != last {
				if last != "" {
					a.hub.Notify()
					a.streams.Kick()
				}
				last = s
			}
		}
		t := time.NewTimer(wait + 20*time.Millisecond)
		select {
		case <-t.C:
		case <-a.clock:
			t.Stop()
		}
	}
}

// ---- the schedule's page

type dayBox struct {
	N  int // 0 = Sunday
	On bool
}

type slotRow struct {
	I int // its place in the form
	Slot
	Days []dayBox // Monday first
	New  bool     // the empty row another slot is added with
}

type scheduleView struct {
	Cfg     ScheduleConfig
	Rows    []slotRow
	Choices []Content // what a slot may show: everything but schedules
	Audios  []Content // what a slot may play
	Zones   []string
	Clock   string // the time on the schedule's clock
	Showing string // the name of what it shows at this moment; empty for the idle screen
	Sound   soundNote
}

// soundNote is what a schedule says about sound, in words.
type soundNote struct {
	Name   string // the audio it plays
	Silent bool   // it stops the screen's audio
	Vol    int    // the volume it sets; -1 where it sets none
}

// Set tells whether the schedule says anything about sound at all.
func (n soundNote) Set() bool { return n.Name != "" || n.Silent || n.Vol >= 0 }

func noteSound(audio int64, volume int, names map[int64]string) soundNote {
	return soundNote{Name: names[audio], Silent: audio == silence, Vol: volume}
}

// A short list to pick from; any other IANA name may be typed.
var commonZones = []string{"Asia/Jakarta", "Asia/Makassar", "Asia/Jayapura", "Asia/Singapore", "Asia/Kuala_Lumpur", "Asia/Bangkok",
	"Asia/Manila", "Asia/Ho_Chi_Minh", "Asia/Tokyo", "Asia/Seoul", "Asia/Shanghai", "Asia/Kolkata", "Asia/Dubai", "Asia/Riyadh",
	"Europe/London", "Europe/Berlin", "Europe/Paris", "Europe/Istanbul", "Africa/Cairo", "Africa/Lagos", "Africa/Johannesburg",
	"America/New_York", "America/Chicago", "America/Denver", "America/Los_Angeles", "America/Mexico_City", "America/Bogota",
	"America/Sao_Paulo", "Australia/Sydney", "Pacific/Auckland", "UTC"}

func (a *App) scheduleView(c *Content, all []Content) *scheduleView {
	v := &scheduleView{Cfg: parseSchedule(c.Config), Zones: commonZones}
	names := map[int64]string{}
	for _, other := range all {
		switch other.Type {
		case "schedule":
		case "audio":
			v.Audios = append(v.Audios, other)
			names[other.ID] = other.Name
		default:
			v.Choices = append(v.Choices, other)
			names[other.ID] = other.Name
		}
	}
	row := func(i int, s Slot, isNew bool) slotRow {
		r := slotRow{I: i, Slot: s, New: isNew}
		for _, d := range []int{1, 2, 3, 4, 5, 6, 0} {
			r.Days = append(r.Days, dayBox{N: d, On: s.on(d)})
		}
		return r
	}
	for i, s := range v.Cfg.Slots {
		v.Rows = append(v.Rows, row(i, s, false))
	}
	if len(v.Rows) < maxSlots {
		v.Rows = append(v.Rows, row(len(v.Rows), Slot{}, true))
	}
	now := time.Now()
	v.Clock = now.In(v.Cfg.loc()).Format("15:04")
	v.Showing = names[v.Cfg.At(now)]
	audio, volume := v.Cfg.SoundAt(now)
	v.Sound = noteSound(audio, volume, names)
	return v
}

// schedRow is a schedule as the list of schedules shows it.
type schedRow struct {
	Content
	TZ      string
	Lines   []schedLine
	Default string    // what it shows outside every slot; empty for the idle screen
	Clock   string    // the time on its clock
	Showing string    // what it shows at this moment; empty for the idle screen
	Sound   soundNote // outside every slot
	Playing soundNote // at this moment
}

// schedLine is one slot in words.
type schedLine struct {
	From, To string
	Days     []int  // the weekdays it is limited to, Monday first; none means every day
	Name     string // what it shows; empty for the idle screen
	Sound    soundNote
}

func scheduleRows(all []Content, now time.Time) (out []schedRow) {
	names := map[int64]string{}
	for _, c := range all {
		names[c.ID] = c.Name
	}
	for _, c := range all {
		if c.Type != "schedule" {
			continue
		}
		cfg := parseSchedule(c.Config)
		audio, volume := cfg.SoundAt(now)
		row := schedRow{Content: c, TZ: cfg.TZ, Default: names[cfg.Default],
			Clock: now.In(cfg.loc()).Format("15:04"), Showing: names[cfg.At(now)],
			Sound: noteSound(cfg.Audio, cfg.Vol(), names), Playing: noteSound(audio, volume, names)}
		for _, s := range cfg.Slots {
			line := schedLine{From: s.From, To: s.To, Name: names[s.Content], Sound: noteSound(s.Audio, s.Vol(), names)}
			if len(s.Days) > 0 {
				for _, d := range []int{1, 2, 3, 4, 5, 6, 0} {
					if s.on(d) {
						line.Days = append(line.Days, d)
					}
				}
				if len(line.Days) == 7 {
					line.Days = nil
				}
			}
			row.Lines = append(row.Lines, line)
		}
		out = append(out, row)
	}
	return
}

// handleSchedules lists the schedules on a page of their own: they are
// content like any other, but nobody looks for them among the pictures.
func (a *App) handleSchedules(w http.ResponseWriter, r *http.Request, v View) {
	l, err := a.load()
	if err != nil {
		a.fail(w, err)
		return
	}
	l.Schedules = scheduleRows(l.Contents, time.Now())
	v.Active, v.D = "schedules", l
	a.render(w, r, "schedules", v)
}

func (a *App) handleScheduleSave(w http.ResponseWriter, r *http.Request, v View) {
	c, self, ok := a.contentOf(w, r, "schedule")
	if !ok {
		return
	}
	all, err := a.store.Contents()
	if err != nil {
		a.fail(w, err)
		return
	}
	known, sounds := map[int64]bool{}, map[int64]bool{}
	for _, other := range all {
		known[other.ID] = other.Type != "schedule" && other.Type != "audio"
		sounds[other.ID] = other.Type == "audio"
	}
	play := func(raw string) int64 { // the audio of a slot: one that exists, silence, or the screen's own
		id, _ := strconv.ParseInt(raw, 10, 64)
		if id != silence && !sounds[id] {
			return 0
		}
		return id
	}
	loud := func(raw string) *int {
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return nil
		}
		return level(&n)
	}
	nth := func(list []string, i int) string { // a form from before slots had sound sends none
		if i < len(list) {
			return list[i]
		}
		return ""
	}
	pick := func(raw string) int64 {
		id, _ := strconv.ParseInt(raw, 10, 64)
		if !known[id] {
			return 0
		}
		return id
	}
	_ = r.ParseForm()
	cfg := ScheduleConfig{TZ: strings.TrimSpace(r.FormValue("tz")), Default: pick(r.FormValue("default")),
		Audio: play(r.FormValue("default_audio")), Volume: loud(r.FormValue("default_volume"))}
	if _, err := time.LoadLocation(cfg.TZ); err != nil || cfg.TZ == "" || cfg.TZ == "Local" {
		back(w, r, self, "err", "sched_tz")
		return
	}
	froms, tos, shows := r.Form["from"], r.Form["to"], r.Form["content"]
	for i := range froms {
		if i >= len(tos) || i >= len(shows) || len(cfg.Slots) == maxSlots {
			break
		}
		from, to := strings.TrimSpace(froms[i]), strings.TrimSpace(tos[i])
		if from == "" && to == "" || r.FormValue("remove") == strconv.Itoa(i) {
			continue // the row for a new slot left empty, or the slot being removed
		}
		_, ok1 := minutes(from)
		_, ok2 := minutes(to)
		if !ok1 || !ok2 {
			back(w, r, self, "err", "sched_time")
			return
		}
		s := Slot{From: from, To: to, Content: pick(shows[i]),
			Audio: play(nth(r.Form["audio"], i)), Volume: loud(nth(r.Form["volume"], i))}
		for _, raw := range r.Form["d"+strconv.Itoa(i)] {
			if d, err := strconv.Atoi(raw); err == nil {
				s.Days = append(s.Days, d)
			}
		}
		cfg.Slots = append(cfg.Slots, s)
	}
	cfg.normalize()
	raw, _ := json.Marshal(cfg)
	if err := a.store.SetContentConfig(c.ID, string(raw)); err != nil {
		a.fail(w, err)
		return
	}
	a.changed()
	back(w, r, self, "ok", "saved")
}
