package main

import "testing"

func TestHasSound(t *testing.T) {
	for version, want := range map[string]bool{
		"0.2.0": false, "0.1.9": false, "0.3.0": true, "0.3.0-dev": true, "0.10.1": true, "1.0.0": true,
		"": true, "dev": true, // unknown: the benefit of the doubt
	} {
		if got := hasSound(version); got != want {
			t.Errorf("player %q plays audio: got %v, want %v", version, got, want)
		}
	}
}

func TestValidAudioURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://radio.example.com/jazz": true, "http://10.0.0.5:8000/stream.mp3": true,
		"rtsp://10.0.0.5/x": false, "radio.example.com/jazz": false, "file:///etc/passwd": false, "": false,
	} {
		if got := validAudioURL(raw); got != want {
			t.Errorf("%q as a stream address: got %v, want %v", raw, got, want)
		}
	}
}
