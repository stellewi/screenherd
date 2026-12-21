#!/usr/bin/env python3
"""A camera that answers and never sends, for tools/smoke-test.sh.

A recorder goes on describing a channel whose camera is gone. This plays that
part: it answers OPTIONS, DESCRIBE, SETUP and PLAY like a camera with H.264
video, and then sends nothing at all.

Usage: silent-rtsp.py PORT
"""
import socketserver
import sys

SDP = (
    "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=silent\r\nc=IN IP4 0.0.0.0\r\nt=0 0\r\n"
    "m=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\n"
    "a=fmtp:96 packetization-mode=1\r\na=control:trackID=0\r\n"
)


class Camera(socketserver.BaseRequestHandler):
    def read(self, n):
        data = b""
        while len(data) < n:
            part = self.request.recv(n - len(data))
            if not part:
                raise EOFError
            data += part
        return data

    def handle(self):
        try:
            while True:
                first = self.read(1)
                if first == b"$":  # the reader's own reports, sent inside the connection
                    head = self.read(3)
                    self.read(int.from_bytes(head[1:], "big"))
                    continue
                text = first
                while not text.endswith(b"\r\n\r\n"):
                    text += self.read(1)
                self.answer(text.decode("latin-1"))
        except (EOFError, OSError):
            pass

    def answer(self, text):
        lines = text.split("\r\n")
        method, url = (lines[0].split(" ") + ["", ""])[:2]
        heads = {k.strip().lower(): v.strip() for k, v in (l.split(":", 1) for l in lines[1:] if ":" in l)}
        out, body = ["RTSP/1.0 200 OK", "CSeq: " + heads.get("cseq", "0")], ""
        if method == "OPTIONS":
            out.append("Public: OPTIONS, DESCRIBE, SETUP, PLAY, GET_PARAMETER, TEARDOWN")
        elif method == "DESCRIBE":
            body = SDP
            out += ["Content-Base: " + url.rstrip("/") + "/", "Content-Type: application/sdp"]
        elif method == "SETUP":
            out += ["Transport: " + heads.get("transport", "RTP/AVP/TCP;unicast;interleaved=0-1"), "Session: 1;timeout=60"]
        else:
            out.append("Session: 1")
        out.append("Content-Length: %d" % len(body))
        self.request.sendall(("\r\n".join(out) + "\r\n\r\n" + body).encode("latin-1"))


class Server(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True


if __name__ == "__main__":
    Server(("127.0.0.1", int(sys.argv[1])), Camera).serve_forever()
