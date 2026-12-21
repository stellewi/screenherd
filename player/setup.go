package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"time"
)

var setupPage = template.Must(template.New("setup").Parse(`<!doctype html>
<html lang="{{.Lang}}" translate="no"><head><meta charset="utf-8"><title>Screenherd</title>
<meta name="google" content="notranslate">
<meta name="viewport" content="width=device-width, initial-scale=1">
<style>
body{margin:0;min-height:100vh;display:grid;place-items:center;background:#11161c;color:#e8eaed;font:18px/1.5 system-ui,sans-serif}
main{width:min(92vw,34rem)}
h1{font-size:1.7rem;margin:0 0 1.5rem}
label{display:block;margin-bottom:.5rem}
input{width:100%;box-sizing:border-box;font:inherit;padding:.7rem .9rem;border-radius:.5rem;border:1px solid #4a5563;background:#1b222b;color:inherit}
input:focus{outline:2px solid #6ea8fe;border-color:transparent}
button{margin-top:1.2rem;font:inherit;padding:.7rem 1.6rem;border:0;border-radius:.5rem;background:#0d6efd;color:#fff;cursor:pointer}
p.hint{color:#9aa4b0;font-size:.9rem;margin:.5rem 0 0}
p.err{color:#ff8a8a}
p.note{background:#3a2a10;border:1px solid #8a6417;border-radius:.5rem;padding:.8rem 1rem;margin:0 0 1.5rem}
</style></head><body><main>
<h1>{{.Title}}</h1>
{{if and .Note (not .Done)}}<p class="note" role="status">{{.Note}}</p>{{end}}
{{if .Done}}<p>{{.Done}}</p>{{else}}
<form method="post">
<label for="a">{{.Label}}</label>
<input id="a" name="address" value="{{.Address}}" autofocus autocomplete="off" spellcheck="false" required>
<p class="hint">{{.Hint}}</p>
{{if .Err}}<p class="err" role="alert">{{.Err}}</p>{{end}}
<button type="submit">{{.Go}}</button>
</form>{{end}}
</main></body></html>`))

// askServer asks for the server's address in a browser window on this
// machine, the first time the player runs. Without a browser it can only say
// how to start the player with the address.
func (p *Player) askServer(ctx context.Context, note string) bool {
	if p.browser == "" {
		p.text(`{\fs40\b1}Screenherd{\b0}`, assText(note), assText(p.t("setup_flag")))
		<-ctx.Done()
		return false
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Printf("setup: %v", err)
		return false
	}
	secret := make([]byte, 12)
	_, _ = rand.Read(secret)
	path := "/" + hex.EncodeToString(secret) + "/" // other pages on this machine cannot guess it
	found := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		view := map[string]string{"Lang": p.lang, "Title": p.t("setup_title"), "Label": p.t("setup_label"), "Hint": p.t("setup_hint"), "Go": p.t("setup_go"), "Note": note}
		if r.Method == http.MethodPost {
			if origin := r.Header.Get("Origin"); origin != "" {
				if u, err := url.Parse(origin); err != nil || u.Host != r.Host {
					http.Error(w, "forbidden", http.StatusForbidden)
					return
				}
			}
			view["Address"] = r.FormValue("address")
			base, ok := normalize(r.FormValue("address"))
			switch {
			case !ok:
				view["Err"] = p.t("setup_bad")
			case !newClient(base).isScreenherd(r.Context()):
				view["Err"] = p.t("setup_none")
			default:
				view["Done"] = p.t("setup_done")
				select {
				case found <- base:
				default:
				}
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = setupPage.Execute(w, view)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	page := "http://" + ln.Addr().String() + path
	w, h := 0, 0
	if p.main.Ensure() == nil {
		w, h = p.main.Int("display-width"), p.main.Int("display-height")
	}
	p.main.Stop() // nothing of the player may lie over the page
	for ctx.Err() == nil {
		cmd, err := startBrowser(p.browser, page, filepath.Join(p.dir, "browser"), !p.windowed, w, h)
		if err != nil {
			log.Printf("setup: %v", err)
			sleep(ctx, 10*time.Second)
			continue
		}
		gone := make(chan struct{})
		go func() { cmd.Wait(); close(gone) }()
		select {
		case <-ctx.Done():
			cmd.Kill()
			return false
		case base := <-found:
			time.Sleep(1200 * time.Millisecond) // long enough to read that it worked
			cmd.Kill()
			p.cfg.Server, p.cfg.Token, p.cfg.DeviceUID = base, "", ""
			p.cfg.save()
			log.Printf("server set to %s", base)
			return true
		case <-gone:
			cmd.Kill()
			if !p.kiosk && cmd.tracked() { // closed without an address: there is nothing to show
				log.Print("the window that asks for the server was closed")
				return false
			}
			sleep(ctx, 2*time.Second) // on a kiosk it opens again
		}
	}
	return false
}
