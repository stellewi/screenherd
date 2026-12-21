package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	sdpH264 = "v=0\r\no=- 1 1 IN IP4 0.0.0.0\r\ns=Media Presentation\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=1\r\nm=audio 0 RTP/AVP 8\r\na=rtpmap:8 PCMA/8000\r\n"
	sdpH265 = "v=0\r\ns=x\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H265/90000\r\n"
	sdpAudo = "v=0\r\ns=x\r\nm=audio 0 RTP/AVP 8\r\na=rtpmap:8 PCMA/8000\r\n"
)

// fakeNVR answers DESCRIBE the way a recorder does: a challenge first, then the
// stream's description, "not found" for inputs it does not have, and silence for
// one that hangs.
type fakeNVR struct {
	ln       net.Listener
	user     string
	pass     string
	scheme   string // "digest", "digest-qop", "basic" or "" for no account
	streams  map[string]string
	hang     string
	notRTSP  bool
	refused  atomic.Int32 // answers given to a wrong user name or password
	describe atomic.Int32
}

func newFakeNVR(t *testing.T, scheme string) *fakeNVR {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeNVR{ln: ln, user: "viewer", pass: "s3cret pass/word", scheme: scheme, streams: map[string]string{}}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	return f
}

func (f *fakeNVR) recorder(path string) *Recorder {
	host, port, _ := net.SplitHostPort(f.ln.Addr().String())
	p, _ := strconv.Atoi(port)
	return &Recorder{ID: 1, Name: "NVR", Host: host, Port: p, Username: f.user, Password: f.pass, Path: path}
}

func (f *fakeNVR) allowed(method, uri, header string) bool {
	scheme, rest, _ := strings.Cut(header, " ")
	switch strings.ToLower(scheme) {
	case "basic":
		return f.scheme == "basic" && rest == base64.StdEncoding.EncodeToString([]byte(f.user+":"+f.pass))
	case "digest":
		p := map[string]string{}
		for _, m := range authParam.FindAllStringSubmatch(rest, -1) {
			p[strings.ToLower(m[1])] = m[2] + m[3]
		}
		if p["username"] != f.user || p["uri"] != uri || p["nonce"] != "0123456789abcdef" {
			return false
		}
		if f.scheme == "digest-qop" {
			return p["qop"] == "auth" && p["response"] == digestResponse(f.user, f.pass, "IP Camera(C1234)", p["nonce"], method, uri, "auth", p["nc"], p["cnonce"])
		}
		return p["response"] == digestResponse(f.user, f.pass, "IP Camera(C1234)", p["nonce"], method, uri, "", "", "")
	}
	return false
}

func (f *fakeNVR) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		parts := strings.Fields(line)
		auth, cseq := "", ""
		for {
			h, err := r.ReadString('\n')
			if err != nil {
				return
			}
			h = strings.TrimSpace(h)
			if h == "" {
				break
			}
			if k, v, ok := strings.Cut(h, ":"); ok {
				switch strings.ToLower(k) {
				case "authorization":
					auth = strings.TrimSpace(v)
				case "cseq":
					cseq = strings.TrimSpace(v)
				}
			}
		}
		if f.notRTSP {
			_, _ = conn.Write([]byte("HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n"))
			return
		}
		if len(parts) != 3 || parts[0] != "DESCRIBE" {
			_, _ = conn.Write([]byte("RTSP/1.0 400 Bad Request\r\nCSeq: " + cseq + "\r\n\r\n"))
			return
		}
		f.describe.Add(1)
		u, _ := url.Parse(parts[1])
		path := u.RequestURI()
		if f.scheme != "" && !f.allowed(parts[0], parts[1], auth) {
			if auth != "" {
				f.refused.Add(1)
			}
			challenge := "WWW-Authenticate: Digest realm=\"IP Camera(C1234)\", nonce=\"0123456789abcdef\", stale=\"FALSE\"\r\nWWW-Authenticate: Basic realm=\"IP Camera(C1234)\"\r\n"
			switch f.scheme {
			case "digest-qop":
				challenge = "WWW-Authenticate: Digest realm=\"IP Camera(C1234)\", qop=\"auth\", nonce=\"0123456789abcdef\", algorithm=MD5\r\n"
			case "basic":
				challenge = "WWW-Authenticate: Basic realm=\"IP Camera(C1234)\"\r\n"
			}
			_, _ = conn.Write([]byte("RTSP/1.0 401 Unauthorized\r\nCSeq: " + cseq + "\r\n" + challenge + "\r\n"))
			continue
		}
		if path == f.hang {
			time.Sleep(3 * time.Second)
			return
		}
		sdp, ok := f.streams[path]
		if !ok {
			_, _ = conn.Write([]byte("RTSP/1.0 404 Not Found\r\nCSeq: " + cseq + "\r\n\r\n"))
			continue
		}
		_, _ = conn.Write([]byte("RTSP/1.0 200 OK\r\nCSeq: " + cseq + "\r\nContent-Type: application/sdp\r\nContent-Length: " + strconv.Itoa(len(sdp)) + "\r\n\r\n" + sdp))
	}
}

func numbers(from, to int) (out []int) {
	for n := from; n <= to; n++ {
		out = append(out, n)
	}
	return
}

func TestDigestResponse(t *testing.T) {
	// the worked example of RFC 2617, section 3.5
	got := digestResponse("Mufasa", "Circle Of Life", "testrealm@host.com", "dcd98b7102dd2f0e8b11d0f600bfb0c093", "GET", "/dir/index.html", "auth", "00000001", "0a4f113b")
	if got != "6629fae49393a05397450978507c4ef1" {
		t.Fatalf("digest with qop: %s", got)
	}
	// and of RFC 2069, which has no qop
	got = digestResponse("Mufasa", "CircleOfLife", "testrealm@host.com", "dcd98b7102dd2f0e8b11d0f600bfb0c093", "GET", "/dir/index.html", "", "", "")
	if got != "1949323746fe6a43ef61f9606e7febea" {
		t.Fatalf("digest without qop: %s", got)
	}
}

func TestProbeFindsChannels(t *testing.T) {
	for _, scheme := range []string{"digest", "digest-qop", "basic", ""} {
		t.Run("scheme="+scheme, func(t *testing.T) {
			old := probeTimeout
			probeTimeout = 700 * time.Millisecond
			defer func() { probeTimeout = old }()
			f := newFakeNVR(t, scheme)
			f.streams["/Streaming/Channels/102"] = sdpH264
			f.streams["/Streaming/Channels/202"] = sdpH265
			f.streams["/Streaming/Channels/502"] = sdpH264
			f.streams["/Streaming/Channels/702"] = sdpAudo // sound only: not a camera
			f.hang = "/Streaming/Channels/602"
			rc := f.recorder(hikvisionSub)
			if scheme == "" {
				rc.Username, rc.Password = "", ""
			}
			found, err := probeChannels(context.Background(), rc, numbers(1, 8))
			if err != nil {
				t.Fatal(err)
			}
			want := []Channel{{1, "H.264"}, {2, "H.265"}, {5, "H.264"}}
			if len(found) != len(want) {
				t.Fatalf("found %v, want %v", found, want)
			}
			for i := range want {
				if found[i] != want[i] {
					t.Fatalf("found %v, want %v", found, want)
				}
			}
			if n := f.refused.Load(); n != 0 {
				t.Fatalf("%d refused sign-ins with the right password", n)
			}
		})
	}
}

func TestProbeStopsAtAWrongPassword(t *testing.T) {
	f := newFakeNVR(t, "digest")
	f.streams["/Streaming/Channels/102"] = sdpH264
	rc := f.recorder(hikvisionSub)
	rc.Password = "wrong"
	_, err := probeChannels(context.Background(), rc, numbers(1, 32))
	if !errors.Is(err, errRTSPAuth) {
		t.Fatalf("err = %v", err)
	}
	// a recorder locks the account after a few of these: there must be exactly one
	if n := f.refused.Load(); n != 1 {
		t.Fatalf("%d refused sign-ins, want 1", n)
	}
}

func TestProbeWithoutAnAccount(t *testing.T) {
	f := newFakeNVR(t, "digest")
	rc := f.recorder(hikvisionSub)
	rc.Username, rc.Password = "", ""
	_, err := probeChannels(context.Background(), rc, numbers(1, 16))
	if !errors.Is(err, errRTSPNeedAuth) {
		t.Fatalf("err = %v", err)
	}
	if f.refused.Load() != 0 || f.describe.Load() != 1 {
		t.Fatalf("asked %d times, %d refused", f.describe.Load(), f.refused.Load())
	}
}

func TestProbeOtherFailures(t *testing.T) {
	f := newFakeNVR(t, "")
	f.notRTSP = true
	if _, err := probeChannels(context.Background(), f.recorder(hikvisionSub), numbers(1, 4)); !errors.Is(err, errRTSPProtocol) {
		t.Fatalf("not RTSP: err = %v", err)
	}
	closed := newFakeNVR(t, "")
	rc := closed.recorder(hikvisionSub)
	_ = closed.ln.Close()
	_, err := probeChannels(context.Background(), rc, numbers(1, 4))
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "dial" {
		t.Fatalf("closed port: err = %v", err)
	}
}

func TestRecorderURL(t *testing.T) {
	rc := Recorder{Host: "192.168.1.10", Port: 554, Username: "admin", Password: "p@ss:w/or d?#%", Path: "/cam/realmonitor?channel={n}&subtype=1"}
	raw := rc.URL(12)
	if !validCameraURL(raw) {
		t.Fatalf("the relay would refuse %q", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	pass, _ := u.User.Password()
	if u.User.Username() != "admin" || pass != rc.Password || u.Host != "192.168.1.10:554" || u.RequestURI() != "/cam/realmonitor?channel=12&subtype=1" {
		t.Fatalf("%q does not read back", raw)
	}
	if got := (Recorder{Host: "::1", Port: 8554, Path: "/live"}).URL(1); got != "rtsp://[::1]:8554/live" {
		t.Fatalf("IPv6: %q", got)
	}
}

func TestReadRecorder(t *testing.T) {
	form := func(v url.Values) (*Recorder, string) {
		r := httptest.NewRequest("POST", "/recorders", strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rc := &Recorder{}
		return rc, readRecorder(r, rc)
	}
	rc, key := form(url.Values{"name": {"Office"}, "host": {"rtsp://192.168.1.10:8554/"}, "port": {"554"}, "username": {"viewer"}, "password": {"x"}, "path": {"/Streaming/Channels/"}, "channels": {"1-8, 10"}})
	if key != "" || rc.Host != "192.168.1.10" || rc.Port != 8554 || rc.Path != hikvisionSub || rc.Channels != "1-8, 10" {
		t.Fatalf("key %q, recorder %+v", key, rc)
	}
	for want, v := range map[string]url.Values{
		"name":        {"host": {"h"}},
		"rec_host":    {"name": {"n"}, "host": {"192.168.1.10/evil path"}},
		"rec_port":    {"name": {"n"}, "host": {"h"}, "port": {"70000"}},
		"rec_path":    {"name": {"n"}, "host": {"h"}, "path": {"/a b"}},
		"rec_user":    {"name": {"n"}, "host": {"h"}, "username": {"a:b"}},
		"cam_numbers": {"name": {"n"}, "host": {"h"}, "channels": {"1-999"}},
	} {
		if _, key := form(v); key != want {
			t.Errorf("%v: key %q, want %q", v, key, want)
		}
	}
}
