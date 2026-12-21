package main

import (
	"encoding/json"
	"testing"
	"time"
)

func at(t *testing.T, tz, stamp string) time.Time {
	t.Helper()
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	when, err := time.ParseInLocation("2006-01-02 15:04:05", stamp, loc)
	if err != nil {
		t.Fatal(err)
	}
	return when
}

func TestScheduleAt(t *testing.T) {
	// 2026-12-14 is a Monday.
	day := ScheduleConfig{TZ: "Asia/Jakarta", Default: 9, Slots: []Slot{{From: "06:00", To: "18:00", Content: 1}}}
	night := ScheduleConfig{TZ: "Asia/Jakarta", Default: 9, Slots: []Slot{{From: "18:00", To: "06:00", Content: 2}}}
	weekdays := ScheduleConfig{TZ: "Asia/Jakarta", Default: 9, Slots: []Slot{{From: "08:00", To: "17:00", Days: []int{1, 2, 3, 4, 5}, Content: 3}}}
	fridayNight := ScheduleConfig{TZ: "Asia/Jakarta", Default: 9, Slots: []Slot{{From: "22:00", To: "02:00", Days: []int{5}, Content: 4}}}
	allDay := ScheduleConfig{TZ: "Asia/Jakarta", Default: 9, Slots: []Slot{{From: "00:00", To: "00:00", Days: []int{0}, Content: 5}}}
	overlap := ScheduleConfig{TZ: "Asia/Jakarta", Default: 9, Slots: []Slot{{From: "12:00", To: "13:00", Content: 6}, {From: "06:00", To: "18:00", Content: 1}}}
	blank := ScheduleConfig{TZ: "Asia/Jakarta", Default: 9, Slots: []Slot{{From: "00:00", To: "05:00", Content: 0}}}
	for _, c := range []struct {
		name  string
		cfg   ScheduleConfig
		stamp string
		want  int64
	}{
		{"a slot begins on its first minute", day, "2026-12-14 06:00:00", 1},
		{"the minute before it the fallback shows", day, "2026-12-14 05:59:59", 9},
		{"it lasts until its last second", day, "2026-12-14 17:59:59", 1},
		{"and ends on the minute it names", day, "2026-12-14 18:00:00", 9},
		{"a slot past midnight holds in the evening", night, "2026-12-14 18:00:00", 2},
		{"and after midnight", night, "2026-12-15 05:59:59", 2},
		{"and is over in the morning", night, "2026-12-15 06:00:00", 9},
		{"a weekday slot holds on Monday", weekdays, "2026-12-14 10:00:00", 3},
		{"but not on Sunday", weekdays, "2026-12-13 10:00:00", 9},
		{"a night that began on Friday goes on into Saturday", fridayNight, "2026-12-19 01:30:00", 4},
		{"but a Saturday night does not count as Friday's", fridayNight, "2026-12-19 23:00:00", 9},
		{"nor does the early Friday before it began", fridayNight, "2026-12-18 01:30:00", 9},
		{"equal times mean the whole day", allDay, "2026-12-13 15:00:00", 5},
		{"of the days named only", allDay, "2026-12-14 00:00:00", 9},
		{"the slot higher up wins where two overlap", overlap, "2026-12-14 12:30:00", 6},
		{"and the lower one holds elsewhere", overlap, "2026-12-14 14:00:00", 1},
		{"a slot may show nothing", blank, "2026-12-14 03:00:00", 0},
	} {
		if got := c.cfg.At(at(t, "Asia/Jakarta", c.stamp)); got != c.want {
			t.Errorf("%s: at %s it shows %d, want %d", c.name, c.stamp, got, c.want)
		}
	}
	// The same moment read on the server's clock: 23:30 UTC is 06:30 in Jakarta.
	if got := day.At(at(t, "UTC", "2026-12-13 23:30:00")); got != 1 {
		t.Errorf("the schedule's own time zone decides: got %d, want 1", got)
	}
}

func TestScheduleNext(t *testing.T) {
	cfg := ScheduleConfig{TZ: "Asia/Jakarta", Slots: []Slot{{From: "06:00", To: "18:00", Content: 1}}}
	for _, c := range []struct{ now, want string }{
		{"2026-12-14 05:00:00", "2026-12-14 06:00:00"},
		{"2026-12-14 06:00:00", "2026-12-14 18:00:00"}, // strictly after
		{"2026-12-14 17:59:59", "2026-12-14 18:00:00"},
		{"2026-12-14 18:00:00", "2026-12-15 06:00:00"},
	} {
		if got := cfg.Next(at(t, "Asia/Jakarta", c.now)); !got.Equal(at(t, "Asia/Jakarta", c.want)) {
			t.Errorf("after %s the next change is %s, want %s", c.now, got.Format("2006-01-02 15:04:05"), c.want)
		}
	}
	if !(ScheduleConfig{TZ: "UTC"}).Next(time.Now()).IsZero() {
		t.Error("a schedule without slots has no next change")
	}
}

func TestScheduleNormalize(t *testing.T) {
	c := parseSchedule(`{"tz":"Mars/Olympus","default":3,"slots":[
		{"from":"06:00","to":"18:00","days":[6,1,1,9,0,2,3,4,5],"content":1},
		{"from":"6","to":"18:00","content":2},
		{"from":"08:00","to":"09:00","days":[5,1],"content":4}]}`)
	if c.TZ != "UTC" {
		t.Errorf("an unknown time zone becomes UTC, got %q", c.TZ)
	}
	if len(c.Slots) != 2 {
		t.Fatalf("the slot with a bad time is dropped: %d slots left, want 2", len(c.Slots))
	}
	if len(c.Slots[0].Days) != 0 {
		t.Errorf("all seven days are stored as every day, got %v", c.Slots[0].Days)
	}
	if d := c.Slots[1].Days; len(d) != 2 || d[0] != 1 || d[1] != 5 {
		t.Errorf("days are kept in order, got %v", d)
	}
}

func TestScheduleSoundAt(t *testing.T) {
	seven, twenty := 7, 20
	cfg := ScheduleConfig{TZ: "Asia/Jakarta", Default: 9, Audio: silence, Slots: []Slot{
		{From: "08:00", To: "12:00", Content: 1, Audio: 5, Volume: &twenty},
		{From: "12:00", To: "18:00", Content: 1, Volume: &seven},
		{From: "18:00", To: "22:00", Content: 1},
	}}
	for _, c := range []struct {
		name, stamp string
		audio       int64
		volume      int
	}{
		{"a slot names its audio and volume", "2026-12-14 09:00:00", 5, 20},
		{"a slot may set the volume only", "2026-12-14 13:00:00", 0, 7},
		{"a slot that says nothing leaves both to the screen", "2026-12-14 19:00:00", 0, -1},
		{"outside the slots the schedule's own rule holds", "2026-12-14 23:00:00", silence, -1},
	} {
		audio, volume := cfg.SoundAt(at(t, "Asia/Jakarta", c.stamp))
		if audio != c.audio || volume != c.volume {
			t.Errorf("%s: at %s got audio %d volume %d, want %d and %d", c.name, c.stamp, audio, volume, c.audio, c.volume)
		}
	}
	// What is stored comes back the same, and nonsense is dropped.
	bad := 250
	raw, _ := json.Marshal(ScheduleConfig{TZ: "UTC", Audio: -7, Volume: &bad, Slots: []Slot{{From: "01:00", To: "02:00", Audio: 5, Volume: &twenty}}})
	back := parseSchedule(string(raw))
	if back.Audio != 0 || back.Vol() != -1 || back.Slots[0].Audio != 5 || back.Slots[0].Vol() != 20 {
		t.Errorf("stored and read back: %+v", back)
	}
	// A schedule from before slots had sound says nothing about it.
	old := parseSchedule(`{"tz":"UTC","default":1,"slots":[{"from":"00:00","to":"00:00","content":2}]}`)
	if a, v := old.SoundAt(time.Now()); a != 0 || v != -1 {
		t.Errorf("an old schedule sets audio %d volume %d", a, v)
	}
}
