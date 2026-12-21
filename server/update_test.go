package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVersionOrder(t *testing.T) {
	order := []string{"0.3.3", "0.3.4-dev", "0.3.4", "0.3.10", "0.4.0", "1.0.0"}
	for i := range order {
		for j := range order {
			a, ok1 := parseVersion(order[i])
			b, ok2 := parseVersion(order[j])
			if !ok1 || !ok2 {
				t.Fatalf("%s or %s not understood", order[i], order[j])
			}
			if got, want := a.less(b), i < j; got != want {
				t.Errorf("%s < %s = %v, want %v", order[i], order[j], got, want)
			}
		}
	}
	for _, bad := range []string{"", "1", "1.2", "v1.2.3", "1.2.3.4", "a.b.c", "1.2.3-"} {
		if _, ok := parseVersion(bad); ok {
			t.Errorf("%q should not be a version", bad)
		}
	}
}

const sampleReleases = `[
 {"tag_name":"v0.3.4","draft":false,"html_url":"https://example.test/r/0.3.4","assets":[
   {"name":"screenherd-server-0.3.4-linux-amd64","browser_download_url":"https://example.test/a","size":10},
   {"name":"SHA256SUMS","browser_download_url":"https://example.test/s","size":5}]},
 {"tag_name":"v0.3.3","draft":false,"html_url":"https://example.test/r/0.3.3","assets":[
   {"name":"screenherd-player-0.3.2-debug.apk","browser_download_url":"https://example.test/apk","size":5000000},
   {"name":"screenherd-player-0.3.2-windows-amd64.exe","browser_download_url":"https://example.test/exe","size":9000000},
   {"name":"screenherd-player-0.3.2-windows-amd64-portable.exe","browser_download_url":"https://example.test/portable","size":99000000},
   {"name":"screenherd-player-0.3.2-linux-arm64","browser_download_url":"https://example.test/arm64","size":8000000}]},
 {"tag_name":"v0.3.2","draft":false,"html_url":"https://example.test/r/0.3.2","assets":[
   {"name":"screenherd-player-0.3.1-debug.apk","browser_download_url":"https://example.test/old-apk","size":1},
   {"name":"screenherd-player-0.3.1-linux-armv7","browser_download_url":"https://example.test/armv7","size":7000000}]},
 {"tag_name":"v0.9.0","draft":true,"html_url":"https://example.test/r/draft","assets":[]},
 {"tag_name":"nightly","draft":false,"html_url":"https://example.test/r/nightly","assets":[]}
]`

func fakeReleases(t *testing.T, body string, code int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ua := r.Header.Get("User-Agent"); !strings.HasPrefix(ua, "screenherd/") {
			t.Errorf("User-Agent = %q", ua)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestUpdaterCheckAndDownloads(t *testing.T) {
	old := version
	version = "0.3.3"
	defer func() { version = old }()
	srv := fakeReleases(t, sampleReleases, 200)
	u := NewUpdater(true, srv.URL, t.TempDir())
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := u.Snapshot()
	if s.Latest == nil || s.Latest.Version != "0.3.4" || !s.HasUpdate {
		t.Fatalf("snapshot = %+v", s)
	}
	if a := u.Available(); a == nil || a.Version != "0.3.4" || a.URL != "https://example.test/r/0.3.4" {
		t.Fatalf("Available = %+v", a)
	}
	// each player comes from the newest release that has it; the portable build is not offered
	got := map[string]string{}
	for _, d := range u.Downloads() {
		got[d.Key] = d.URL
	}
	want := map[string]string{"android": "https://example.test/apk", "windows_amd64": "https://example.test/exe",
		"linux_arm64": "https://example.test/arm64", "linux_armv7": "https://example.test/armv7"}
	if len(got) != len(want) {
		t.Fatalf("downloads = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("download %s = %q, want %q", k, got[k], v)
		}
	}
	version = "0.3.4"
	if u.Available() != nil {
		t.Error("an up-to-date server must not announce an update")
	}
	version = "0.4.0-dev"
	if u.Available() != nil {
		t.Error("a server ahead of the releases must not announce an update")
	}
}

func TestUpdaterCheckFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		code int
	}{"status": {"nope", 403}, "garbage": {"<html>", 200}} {
		srv := fakeReleases(t, tc.body, tc.code)
		u := NewUpdater(true, srv.URL, t.TempDir())
		if err := u.Check(context.Background()); err == nil {
			t.Errorf("%s: want an error", name)
		}
		if s := u.Snapshot(); s.Err == "" || s.HasUpdate {
			t.Errorf("%s: snapshot = %+v", name, s)
		}
	}
	// a server that cannot be reached keeps what it knew
	srv := fakeReleases(t, sampleReleases, 200)
	u := NewUpdater(true, srv.URL, t.TempDir())
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	u.tried = time.Time{}
	if err := u.Check(context.Background()); err == nil {
		t.Fatal("closed server: want an error")
	}
	if s := u.Snapshot(); s.Latest == nil || s.Err == "" {
		t.Errorf("snapshot after failure = %+v", s)
	}
}

func TestUpdaterRequestAndState(t *testing.T) {
	old := version
	version = "0.3.3"
	defer func() { version = old }()
	dir := t.TempDir()
	srv := fakeReleases(t, sampleReleases, 200)
	u := NewUpdater(true, srv.URL, dir)

	if _, err := u.Request(); err != ErrNoUpdate {
		t.Fatalf("before any check: %v", err)
	}
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Request(); err != ErrManual {
		t.Fatalf("no marker: %v", err)
	}
	status := filepath.Join(dir, "reported")
	if err := os.WriteFile(filepath.Join(dir, updateMarkerFile), []byte(status+"\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if u.statusPath() == status { // not under /run: ignored, the data directory is used
		t.Fatal("a status path outside /run must not be accepted")
	}
	if !u.CanApply() {
		t.Fatal("marker present: CanApply")
	}
	ver, err := u.Request()
	if err != nil || ver != "0.3.4" {
		t.Fatalf("Request = %q, %v", ver, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, updateRequestFile))
	if strings.TrimSpace(string(b)) != "0.3.4" {
		t.Errorf("request file = %q", b)
	}
	if st := u.State(); st.State != "requested" {
		t.Errorf("state = %+v", st)
	}
	if _, err := u.Request(); err != ErrUpdateBusy {
		t.Errorf("second request = %v", err)
	}
	// the updater picks it up: the request goes, a report comes
	_ = os.Remove(filepath.Join(dir, updateRequestFile))
	report := u.statusPath()
	_ = os.WriteFile(report, []byte("running: Downloading 0.3.4\n"), 0o640)
	if st := u.State(); st.State != "running" || st.Message != "Downloading 0.3.4" {
		t.Errorf("state = %+v", st)
	}
	if _, err := u.Request(); err != ErrUpdateBusy {
		t.Errorf("request while running = %v", err)
	}
	_ = os.WriteFile(report, []byte("failed: the checksum did not match\n"), 0o640)
	if st := u.State(); st.State != "failed" || st.Message != "the checksum did not match" {
		t.Errorf("state = %+v", st)
	}
	old1 := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(report, old1, old1)
	if st := u.State(); st.State != "idle" {
		t.Errorf("an old failure should fade: %+v", st)
	}
	_ = os.WriteFile(report, []byte("running: x\n"), 0o640)
	_ = os.Chtimes(report, old1, old1)
	if st := u.State(); st.State != "idle" {
		t.Errorf("a report nobody updates should not hang the page: %+v", st)
	}
	_ = os.WriteFile(report, []byte("done: 0.3.4\n"), 0o640)
	if st := u.State(); st.State != "idle" {
		t.Errorf("done = %+v", st)
	}
	// a new request replaces an old failure
	_ = os.WriteFile(report, []byte("failed: old\n"), 0o640)
	if _, err := u.Request(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(report); err == nil {
		t.Error("the old report should be gone once a new request is made")
	}
}

func TestUpdaterRefusesOddVersions(t *testing.T) {
	old := version
	version = "0.3.3"
	defer func() { version = old }()
	dir := t.TempDir()
	srv := fakeReleases(t, `[{"tag_name":"v9.9.9-$(reboot)","draft":false,"html_url":"x","assets":[]},{"tag_name":"v0.4.0-a b","assets":[]}]`, 200)
	u := NewUpdater(true, srv.URL, dir)
	_ = u.Check(context.Background())
	if s := u.Snapshot(); s.Latest != nil {
		t.Fatalf("tags with odd characters must be ignored: %+v", s.Latest)
	}
}

func TestUpdaterPrepare(t *testing.T) {
	dir := t.TempDir()
	u := NewUpdater(true, "", dir)
	_ = os.WriteFile(filepath.Join(dir, updateRequestFile), []byte("0.3.4\n"), 0o640)
	_ = os.WriteFile(filepath.Join(dir, updateStatusFile), []byte("done: 0.3.4\n"), 0o640)
	u.Prepare()
	for _, f := range []string{updateRequestFile, updateStatusFile} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s should have been removed", f)
		}
	}
}

func TestUpdaterOffDoesNothing(t *testing.T) {
	u := NewUpdater(false, "http://127.0.0.1:1", t.TempDir())
	u.Run() // returns at once
	if u.CanApply() || u.Snapshot().Enabled || u.Available() != nil {
		t.Error("a disabled updater must stay quiet")
	}
}
