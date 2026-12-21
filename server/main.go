// Screenherd server: adopts screens, groups them and tells each one what to show.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
	_ "time/tzdata" // schedules need time zones, also where the system has none installed
)

var version = "0.3.4"

func main() {
	if handled, code := runCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); handled {
		os.Exit(code)
	}
	listen := flag.String("listen", ":8088", "address to listen on")
	dataDir := flag.String("data", "./data", "directory for the database, uploads and the media library")
	maxUploadMB := flag.Int64("max-upload-mb", 2048, "largest media file that may be uploaded, in megabytes")
	rtspListen := flag.String("rtsp-listen", ":8554", "address screens fetch camera walls and server-side browsers from")
	rtspPublic := flag.String("rtsp-public", "", "rtsp://host:port screens are told to use for those; default: the host they reach this server on")
	maxBrowsers := flag.Int("max-browsers", 4, "how many server-side browsers may exist")
	updateCheck := flag.Bool("update-check", true, "look on GitHub now and then for a newer release and say so in the panel")
	releasesURL := flag.String("releases-url", "", "where the list of releases comes from; default: this project's GitHub releases")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		_, _ = os.Stdout.WriteString(version + "\n")
		return
	}

	for _, sub := range []string{"uploads", "media"} {
		if err := os.MkdirAll(filepath.Join(*dataDir, sub), 0o750); err != nil {
			log.Fatalf("data directory: %v", err)
		}
	}
	adoptOldDatabase(*dataDir)
	store, err := OpenStore(filepath.Join(*dataDir, "screenherd.db"))
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	streams, err := NewStreams(store, *dataDir, StreamConfig{RTSPListen: *rtspListen, RTSPPublic: *rtspPublic,
		HookURL: "http://" + loopbackOf(*listen) + "/internal/stream-auth", MaxBrowsers: *maxBrowsers})
	if err != nil {
		log.Fatalf("streams: %v", err)
	}
	updater := NewUpdater(*updateCheck, *releasesURL, *dataDir)
	app, err := NewApp(store, *dataDir, *maxUploadMB<<20, streams, updater)
	if err != nil {
		log.Fatalf("startup: %v", err)
	}
	streams.Start()
	app.cleanUploads()
	srv := &http.Server{
		Addr:              *listen,
		Handler:           app.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	go app.Janitor()
	go app.Clock()
	updater.Prepare()
	go updater.Run()
	go func() {
		log.Printf("Screenherd %s listening on %s, data in %s", version, *listen, *dataDir)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen: %v", err)
		}
	}()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	app.hub.Notify() // release long-polls so shutdown is quick
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	streams.Close()
	_ = store.Close()
}

// loopbackOf turns the address the server listens on into one a program on
// this host can reach it at.
func loopbackOf(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// adoptOldDatabase moves the database of an installation from before the
// project was named Screenherd (it was called screenfleet.db) to its new name.
func adoptOldDatabase(dir string) {
	oldName, newName := filepath.Join(dir, "screenfleet.db"), filepath.Join(dir, "screenherd.db")
	if _, err := os.Stat(newName); err == nil {
		return
	}
	if _, err := os.Stat(oldName); err != nil {
		return
	}
	for _, suffix := range []string{"", "-wal", "-shm"} { // the journal goes along, or its changes are lost
		if err := os.Rename(oldName+suffix, newName+suffix); err != nil && !os.IsNotExist(err) {
			log.Fatalf("database: moving %s: %v", oldName+suffix, err)
		}
	}
	log.Printf("database: moved %s to %s", filepath.Base(oldName), filepath.Base(newName))
}
