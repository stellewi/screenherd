package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// The update check reads the list of releases on GitHub now and then and tells
// the panel when there is a newer one. Updating itself is done by a small
// program with root rights that install.sh sets up (see the installer): this
// process only asks for it by writing a file, and cannot replace its own
// program because it runs as an ordinary user.

const (
	defaultReleasesAPI = "https://api.github.com/repos/stellewi/screenherd/releases?per_page=15"
	releasesPage       = "https://github.com/stellewi/screenherd/releases"
	installCommand     = "curl -fsSL https://raw.githubusercontent.com/stellewi/screenherd/main/install.sh | sudo bash"

	updateRequestFile = "update-request"  // written here, picked up by the updater
	updateStatusFile  = "update-status"   // written by the updater
	updateMarkerFile  = ".update-enabled" // written by the installer: the updater is set up
)

var (
	ErrUpdateBusy = errors.New("an update is already running")
	ErrNoUpdate   = errors.New("there is no newer version")
	ErrManual     = errors.New("one-click updates are not set up on this server")
)

// ---- versions

type semver struct {
	n   [3]int
	pre string
}

var semverRE = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$`)

func parseVersion(s string) (v semver, ok bool) {
	m := semverRE.FindStringSubmatch(s)
	if m == nil {
		return v, false
	}
	for i := 0; i < 3; i++ {
		if _, err := fmt.Sscanf(m[i+1], "%d", &v.n[i]); err != nil {
			return v, false
		}
	}
	v.pre = m[4]
	return v, true
}

// less orders versions; 0.3.4-dev is before 0.3.4.
func (a semver) less(b semver) bool {
	for i := 0; i < 3; i++ {
		if a.n[i] != b.n[i] {
			return a.n[i] < b.n[i]
		}
	}
	switch {
	case a.pre == b.pre:
		return false
	case a.pre == "":
		return false
	case b.pre == "":
		return true
	}
	return a.pre < b.pre
}

// ---- what the check keeps

type ReleaseAsset struct {
	Name string
	URL  string
	Size int64
}

type Release struct {
	Version string // 0.3.4, without the v
	URL     string // its page on GitHub
	Assets  []ReleaseAsset
	semver  semver
}

// Download is a file from a release that a screen can be set up with.
type Download struct {
	Key  string // the player it is, see downloadKinds
	URL  string
	File string
	Size int64
}

func (d Download) SizeMB() string { return fmt.Sprintf("%.1f MB", float64(d.Size)/1e6) }

func (d Download) Icon() string {
	switch {
	case d.Key == "android":
		return "bi-android2"
	case strings.HasPrefix(d.Key, "windows"):
		return "bi-windows"
	case d.Key == "linux_armv7":
		return "bi-cpu"
	}
	return "bi-terminal"
}

var downloadKinds = []struct {
	key string
	re  *regexp.Regexp
}{
	{"android", regexp.MustCompile(`^screenherd-player-.+-debug\.apk$`)},
	{"windows_amd64", regexp.MustCompile(`^screenherd-player-.+-windows-amd64\.exe$`)},
	{"windows_arm64", regexp.MustCompile(`^screenherd-player-.+-windows-arm64\.exe$`)},
	{"linux_amd64", regexp.MustCompile(`^screenherd-player-.+-linux-amd64$`)},
	{"linux_arm64", regexp.MustCompile(`^screenherd-player-.+-linux-arm64$`)},
	{"linux_armv7", regexp.MustCompile(`^screenherd-player-.+-linux-armv7$`)},
}

type UpdateInfo struct {
	Version string
	URL     string
}

type UpdateState struct {
	State   string // idle, requested, running or failed
	Message string
}

type Updater struct {
	enabled bool
	apiURL  string
	dataDir string
	client  *http.Client

	mu       sync.Mutex
	releases []Release // newest first
	checked  time.Time
	tried    time.Time
	lastErr  string
}

func NewUpdater(enabled bool, apiURL, dataDir string) *Updater {
	if apiURL == "" {
		apiURL = defaultReleasesAPI
	}
	return &Updater{enabled: enabled, apiURL: apiURL, dataDir: dataDir, client: &http.Client{Timeout: 20 * time.Second}}
}

func (u *Updater) path(name string) string { return filepath.Join(u.dataDir, name) }

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// statusPath is where the updater reports. The installer sets it up under /run,
// a place only root can write, so that a program running as an ordinary user
// cannot make the updater overwrite a file of its choice; the marker file holds
// that path. Without one the report is read from the data directory.
func (u *Updater) statusPath() string {
	if b, err := os.ReadFile(u.path(updateMarkerFile)); err == nil {
		if p := strings.TrimSpace(string(b)); filepath.IsAbs(p) && strings.HasPrefix(p, "/run/") && !strings.Contains(p, "..") {
			return p
		}
	}
	return u.path(updateStatusFile)
}

// Prepare clears what an earlier run left behind. A request still lying there
// was never picked up, and a finished update has nothing more to tell.
func (u *Updater) Prepare() {
	if exists(u.path(updateRequestFile)) {
		_ = os.Remove(u.path(updateRequestFile))
		log.Printf("update: removed a request nothing had picked up")
	}
	if b, err := os.ReadFile(u.statusPath()); err == nil {
		st, _ := os.Stat(u.statusPath())
		if strings.HasPrefix(string(b), "done") || (st != nil && time.Since(st.ModTime()) > 20*time.Minute) {
			_ = os.Remove(u.statusPath()) // fails where only root may, which is fine
		}
	}
}

// Run checks a little after the start and then every few hours.
func (u *Updater) Run() {
	if !u.enabled {
		return
	}
	time.Sleep(20 * time.Second)
	for {
		if err := u.Check(context.Background()); err != nil {
			log.Printf("update check: %v", err)
		}
		time.Sleep(6 * time.Hour)
	}
}

type apiRelease struct {
	Tag     string `json:"tag_name"`
	Draft   bool   `json:"draft"`
	HTMLURL string `json:"html_url"`
	Assets  []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

// Check reads the release list. Asking again within ten seconds reuses the answer.
func (u *Updater) Check(ctx context.Context) error {
	u.mu.Lock()
	if time.Since(u.tried) < 10*time.Second && !u.tried.IsZero() {
		defer u.mu.Unlock()
		if u.lastErr != "" {
			return errors.New(u.lastErr)
		}
		return nil
	}
	u.tried = time.Now()
	u.mu.Unlock()

	rels, err := u.fetch(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	if err != nil {
		u.lastErr = err.Error()
		return err
	}
	u.lastErr, u.releases, u.checked = "", rels, time.Now()
	return nil
}

func (u *Updater) fetch(ctx context.Context) ([]Release, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "screenherd/"+version)
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach the release list: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the release list answered %s", resp.Status)
	}
	var raw []apiRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&raw); err != nil {
		return nil, fmt.Errorf("the release list is not understood: %w", err)
	}
	return parseReleases(raw), nil
}

func parseReleases(raw []apiRelease) []Release {
	var out []Release
	for _, r := range raw {
		v := strings.TrimPrefix(r.Tag, "v")
		sv, ok := parseVersion(v)
		if r.Draft || !ok {
			continue
		}
		rel := Release{Version: v, URL: r.HTMLURL, semver: sv}
		for _, a := range r.Assets {
			rel.Assets = append(rel.Assets, ReleaseAsset{Name: a.Name, URL: a.URL, Size: a.Size})
		}
		out = append(out, rel)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[j].semver.less(out[i].semver) })
	return out
}

// Snapshot is what the pages need to know about the check.
type UpdateSnapshot struct {
	Enabled   bool
	Latest    *Release
	HasUpdate bool
	CheckedAt time.Time
	Err       string
}

func (u *Updater) Snapshot() UpdateSnapshot {
	u.mu.Lock()
	defer u.mu.Unlock()
	s := UpdateSnapshot{Enabled: u.enabled, CheckedAt: u.checked, Err: u.lastErr}
	if len(u.releases) > 0 {
		l := u.releases[0]
		s.Latest = &l
		if cur, ok := parseVersion(version); ok {
			s.HasUpdate = cur.less(l.semver)
		}
	}
	return s
}

// Available is the newer version the sidebar announces, or nil.
func (u *Updater) Available() *UpdateInfo {
	if s := u.Snapshot(); s.HasUpdate {
		return &UpdateInfo{Version: s.Latest.Version, URL: s.Latest.URL}
	}
	return nil
}

// Downloads picks, for each kind of player, its file from the newest release
// that has one: a release without players does not hide the ones before it.
func (u *Updater) Downloads() []Download {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []Download
	for _, k := range downloadKinds {
	find:
		for _, r := range u.releases {
			for _, a := range r.Assets {
				if k.re.MatchString(a.Name) {
					out = append(out, Download{Key: k.key, URL: a.URL, File: a.Name, Size: a.Size})
					break find
				}
			}
		}
	}
	return out
}

// CanApply tells whether the panel can update the server by itself.
func (u *Updater) CanApply() bool { return u.enabled && exists(u.path(updateMarkerFile)) }

var requestVersionRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`)

// Request asks the updater to install the newest version.
func (u *Updater) Request() (string, error) {
	snap := u.Snapshot()
	switch {
	case !snap.HasUpdate:
		return "", ErrNoUpdate
	case !u.CanApply():
		return "", ErrManual
	case !requestVersionRE.MatchString(snap.Latest.Version):
		return "", fmt.Errorf("the version %q cannot be installed this way", snap.Latest.Version)
	}
	if st := u.State(); st.State == "requested" || st.State == "running" {
		return "", ErrUpdateBusy
	}
	_ = os.Remove(u.statusPath())
	tmp := u.path(updateRequestFile + ".tmp")
	if err := os.WriteFile(tmp, []byte(snap.Latest.Version+"\n"), 0o640); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, u.path(updateRequestFile)); err != nil {
		return "", err
	}
	return snap.Latest.Version, nil
}

// State reads what the updater has said about the update asked for.
func (u *Updater) State() UpdateState {
	if exists(u.path(updateRequestFile)) {
		return UpdateState{State: "requested"}
	}
	b, err := os.ReadFile(u.statusPath())
	if err != nil {
		return UpdateState{State: "idle"}
	}
	var age time.Duration
	if st, err := os.Stat(u.statusPath()); err == nil {
		age = time.Since(st.ModTime())
	}
	text := strings.TrimSpace(string(b))
	if len(text) > 500 {
		text = text[:500]
	}
	kind, msg, _ := strings.Cut(text, ":")
	msg = strings.TrimSpace(msg)
	switch kind {
	case "running":
		if age > 20*time.Minute {
			return UpdateState{State: "idle"} // the updater died without saying so
		}
		return UpdateState{State: "running", Message: msg}
	case "failed":
		if age > time.Hour {
			return UpdateState{State: "idle"}
		}
		return UpdateState{State: "failed", Message: msg}
	}
	return UpdateState{State: "idle"}
}

// ---- panel

type updatePage struct {
	Current     string
	Snap        UpdateSnapshot
	CheckedAgo  int64
	CanApply    bool
	State       UpdateState
	Command     string
	ReleasesURL string
}

func (a *App) handleUpdate(w http.ResponseWriter, r *http.Request, v View) {
	snap := a.updater.Snapshot()
	ago := int64(-1)
	if !snap.CheckedAt.IsZero() {
		ago = int64(time.Since(snap.CheckedAt).Seconds())
	}
	v.Active = "update"
	v.D = updatePage{Current: version, Snap: snap, CheckedAgo: ago, CanApply: a.updater.CanApply(),
		State: a.updater.State(), Command: installCommand, ReleasesURL: releasesPage}
	a.render(w, r, "update", v)
}

func (a *App) handleUpdateCheck(w http.ResponseWriter, r *http.Request, v View) {
	if !a.updater.enabled {
		back(w, r, "/update", "err", "update_off")
		return
	}
	if err := a.updater.Check(r.Context()); err != nil {
		http.Redirect(w, r, "/update", http.StatusSeeOther) // the page shows what went wrong
		return
	}
	back(w, r, "/update", "ok", "checked")
}

func (a *App) handleUpdateApply(w http.ResponseWriter, r *http.Request, v View) {
	ver, err := a.updater.Request()
	switch {
	case errors.Is(err, ErrManual):
		back(w, r, "/update", "err", "update_manual")
	case errors.Is(err, ErrNoUpdate):
		back(w, r, "/update", "err", "update_none")
	case errors.Is(err, ErrUpdateBusy):
		back(w, r, "/update", "err", "update_busy")
	case err != nil:
		a.fail(w, err)
	default:
		log.Printf("update to %s asked for by %q from %s", ver, v.User, clientIP(r))
		http.Redirect(w, r, "/update", http.StatusSeeOther)
	}
}

func (a *App) handleUpdateState(w http.ResponseWriter, r *http.Request, v View) {
	st := a.updater.State()
	writeJSON(w, http.StatusOK, map[string]string{"version": version, "state": st.State, "message": st.Message})
}
