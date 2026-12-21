package main

import "testing"

func TestRecorderStreams(t *testing.T) {
	for _, c := range []struct{ path, is, main, sub string }{
		{"/Streaming/Channels/{n}02", "sub", "/Streaming/Channels/{n}01", "/Streaming/Channels/{n}02"},
		{"/Streaming/Channels/{n}01", "main", "/Streaming/Channels/{n}01", "/Streaming/Channels/{n}02"},
		{"/streaming/channels/102", "sub", "/streaming/channels/101", "/streaming/channels/102"},
		{"/cam/realmonitor?channel={n}&subtype=1", "sub", "/cam/realmonitor?channel={n}&subtype=0", "/cam/realmonitor?channel={n}&subtype=1"},
		{"/cam/realmonitor?subtype=0&channel={n}", "main", "/cam/realmonitor?subtype=0&channel={n}", "/cam/realmonitor?subtype=1&channel={n}"},
		{"/w{n}00", "", "/w{n}00", "/w{n}00"},
		{"/live/ch{n}", "", "/live/ch{n}", "/live/ch{n}"},
	} {
		if got := streamOf(c.path); got != c.is {
			t.Errorf("%s names the %q stream, want %q", c.path, got, c.is)
		}
		if got := withStream(c.path, "main"); got != c.main {
			t.Errorf("the main stream of %s is %s, want %s", c.path, got, c.main)
		}
		if got := withStream(c.path, "sub"); got != c.sub {
			t.Errorf("the sub stream of %s is %s, want %s", c.path, got, c.sub)
		}
		if got := withStream(c.path, ""); got != c.path {
			t.Errorf("no stream asked for leaves %s alone, got %s", c.path, got)
		}
	}
	rc := Recorder{Host: "10.0.0.9", Port: 554, Username: "viewer", Password: "p w", Path: "/Streaming/Channels/{n}02"}
	if got, want := rc.URLFor(16, "main"), "rtsp://viewer:p%20w@10.0.0.9:554/Streaming/Channels/1601"; got != want {
		t.Errorf("channel 16 on its main stream is %s, want %s", got, want)
	}
	if got, want := rc.URL(6), "rtsp://viewer:p%20w@10.0.0.9:554/Streaming/Channels/602"; got != want {
		t.Errorf("channel 6 as the recorder names it is %s, want %s", got, want)
	}
}
