package main

import (
	"bufio"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A small RTSP client that only asks a device what a stream is (DESCRIBE).
// It is how the panel finds the channels of a recorder without playing them.

var (
	errRTSPAuth     = errors.New("rtsp: the device refused the user name or password")
	errRTSPNeedAuth = errors.New("rtsp: the device wants a user name and password")
	errRTSPProtocol = errors.New("rtsp: the device did not answer as an RTSP server")
)

type rtspReply struct {
	status  int
	headers map[string][]string // lower-case names
	body    string
}

func md5hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

var authParam = regexp.MustCompile(`([A-Za-z]+)\s*=\s*(?:"([^"]*)"|([^",\s]+))`)

// digestResponse is the answer to a Digest challenge (RFC 2617), with or without qop.
func digestResponse(user, pass, realm, nonce, method, uri, qop, nc, cnonce string) string {
	ha1, ha2 := md5hex(user+":"+realm+":"+pass), md5hex(method+":"+uri)
	if qop == "" {
		return md5hex(ha1 + ":" + nonce + ":" + ha2)
	}
	return md5hex(ha1 + ":" + nonce + ":" + nc + ":" + cnonce + ":" + qop + ":" + ha2)
}

// authorization builds the header that answers the device's challenges, preferring Digest.
func authorization(challenges []string, user, pass, method, uri string) string {
	basic := ""
	for _, ch := range challenges {
		scheme, rest, _ := strings.Cut(strings.TrimSpace(ch), " ")
		switch strings.ToLower(scheme) {
		case "digest":
			p := map[string]string{}
			for _, m := range authParam.FindAllStringSubmatch(rest, -1) {
				p[strings.ToLower(m[1])] = m[2] + m[3]
			}
			if alg := strings.ToUpper(p["algorithm"]); alg != "" && alg != "MD5" {
				continue
			}
			out := fmt.Sprintf(`Digest username="%s", realm="%s", nonce="%s", uri="%s", `, user, p["realm"], p["nonce"], uri)
			qop := ""
			for _, q := range strings.Split(p["qop"], ",") {
				if strings.TrimSpace(q) == "auth" {
					qop = "auth"
				}
			}
			if qop != "" {
				raw := make([]byte, 8)
				_, _ = rand.Read(raw)
				cnonce := hex.EncodeToString(raw)
				out += fmt.Sprintf(`qop=auth, nc=00000001, cnonce="%s", `, cnonce)
				out += fmt.Sprintf(`response="%s"`, digestResponse(user, pass, p["realm"], p["nonce"], method, uri, qop, "00000001", cnonce))
			} else {
				out += fmt.Sprintf(`response="%s"`, digestResponse(user, pass, p["realm"], p["nonce"], method, uri, "", "", ""))
			}
			if p["opaque"] != "" {
				out += fmt.Sprintf(`, opaque="%s"`, p["opaque"])
			}
			return out
		case "basic":
			basic = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
		}
	}
	return basic
}

func readRTSP(r *bufio.Reader) (*rtspReply, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(strings.TrimSpace(line), " ", 3)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "RTSP/") {
		return nil, errRTSPProtocol
	}
	status, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, errRTSPProtocol
	}
	reply := &rtspReply{status: status, headers: map[string][]string{}}
	for i := 0; ; i++ {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if i > 100 || len(line) > 8192 {
			return nil, errRTSPProtocol
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			k = strings.ToLower(strings.TrimSpace(k))
			reply.headers[k] = append(reply.headers[k], strings.TrimSpace(v))
		}
	}
	if cl := reply.headers["content-length"]; len(cl) > 0 {
		n, err := strconv.Atoi(cl[0])
		if err != nil || n < 0 || n > 256<<10 {
			return nil, errRTSPProtocol
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(r, body); err != nil {
			return nil, err
		}
		reply.body = string(body)
	}
	return reply, nil
}

// rtspDescribe asks hostport about path and returns the status and the stream's
// description. With a user it answers one authentication challenge, never more:
// recorders lock an account after a few wrong passwords.
func rtspDescribe(ctx context.Context, hostport, path, user, pass string) (*rtspReply, error) {
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", hostport)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	uri, r := "rtsp://"+hostport+path, bufio.NewReader(conn)
	ask := func(cseq int, auth string) (*rtspReply, error) {
		req := "DESCRIBE " + uri + " RTSP/1.0\r\nCSeq: " + strconv.Itoa(cseq) + "\r\nUser-Agent: Screenherd\r\nAccept: application/sdp\r\n"
		if auth != "" {
			req += "Authorization: " + auth + "\r\n"
		}
		if _, err := conn.Write([]byte(req + "\r\n")); err != nil {
			return nil, err
		}
		return readRTSP(r)
	}
	reply, err := ask(1, "")
	if err != nil {
		return nil, err
	}
	if reply.status != 401 {
		return reply, nil
	}
	if user == "" {
		return reply, errRTSPNeedAuth
	}
	auth := authorization(reply.headers["www-authenticate"], user, pass, "DESCRIBE", uri)
	if auth == "" {
		return reply, errRTSPAuth
	}
	reply, err = ask(2, auth)
	if err != nil {
		return nil, err
	}
	if reply.status == 401 {
		return reply, errRTSPAuth
	}
	return reply, nil
}

// videoCodec reads the codec of the first video track out of a stream description.
func videoCodec(sdp string) (codec string, hasVideo bool) {
	in := false
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "m="):
			if in {
				return codec, true
			}
			in = strings.HasPrefix(line, "m=video")
		case in && strings.HasPrefix(line, "a=rtpmap:"):
			if _, enc, ok := strings.Cut(line, " "); ok {
				name, _, _ := strings.Cut(enc, "/")
				switch strings.ToUpper(name) {
				case "H264":
					codec = "H.264"
				case "H265", "HEVC":
					codec = "H.265"
				default:
					codec = clip(name, 12)
				}
			}
		}
	}
	return codec, in
}

// probeTimeout is how long one channel may take to answer.
var probeTimeout = 4 * time.Second

// Channel is one stream a recorder answered for.
type Channel struct {
	N     int
	Codec string
}

// probeChannels asks the recorder about each channel number and returns those
// that carry video. The first channel is asked alone: when the device is
// unreachable or refuses the password, nothing else is tried.
func probeChannels(ctx context.Context, rc *Recorder, numbers []int) ([]Channel, error) {
	hostport := net.JoinHostPort(rc.Host, strconv.Itoa(rc.Port))
	one := func(n int) (Channel, bool, error) {
		c, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		reply, err := rtspDescribe(c, hostport, rc.PathFor(n), rc.Username, rc.Password)
		if err != nil {
			return Channel{}, false, err
		}
		if reply.status != 200 {
			return Channel{}, false, nil
		}
		codec, ok := videoCodec(reply.body)
		return Channel{N: n, Codec: codec}, ok, nil
	}
	refused := func(err error) bool { return errors.Is(err, errRTSPAuth) || errors.Is(err, errRTSPNeedAuth) }
	var found []Channel
	if len(numbers) == 0 {
		return nil, nil
	}
	ch, ok, err := one(numbers[0])
	var op *net.OpError
	if err != nil && (refused(err) || errors.Is(err, errRTSPProtocol) || (errors.As(err, &op) && op.Op == "dial")) {
		return nil, err
	}
	if ok {
		found = append(found, ch)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		first error
		jobs  = make(chan int)
	)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range jobs {
				if ctx.Err() != nil {
					continue
				}
				ch, ok, err := one(n)
				mu.Lock()
				if err != nil && refused(err) && first == nil && ctx.Err() == nil {
					first = err
					cancel()
				}
				if ok {
					found = append(found, ch)
				}
				mu.Unlock()
			}
		}()
	}
	for _, n := range numbers[1:] {
		jobs <- n
	}
	close(jobs)
	wg.Wait()
	if first != nil {
		return nil, first
	}
	sort.Slice(found, func(i, j int) bool { return found[i].N < found[j].N })
	return found, nil
}
