package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS users(
  id INTEGER PRIMARY KEY, username TEXT NOT NULL UNIQUE, pass_hash TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS sessions(
  token_hash TEXT PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  csrf TEXT NOT NULL, expires_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS contents(
  id INTEGER PRIMARY KEY, name TEXT NOT NULL, type TEXT NOT NULL, url TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS groups(
  id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, description TEXT NOT NULL DEFAULT '',
  content_id INTEGER REFERENCES contents(id) ON DELETE SET NULL);
CREATE TABLE IF NOT EXISTS devices(
  id INTEGER PRIMARY KEY, uid TEXT NOT NULL UNIQUE, token_hash TEXT NOT NULL UNIQUE,
  status TEXT NOT NULL, pairing_code TEXT NOT NULL DEFAULT '', failed_codes INTEGER NOT NULL DEFAULT 0,
  name TEXT NOT NULL DEFAULT '', location TEXT NOT NULL DEFAULT '', notes TEXT NOT NULL DEFAULT '',
  photo TEXT NOT NULL DEFAULT '',
  group_id INTEGER REFERENCES groups(id) ON DELETE SET NULL,
  content_id INTEGER REFERENCES contents(id) ON DELETE SET NULL,
  hw TEXT NOT NULL DEFAULT '{}', remote_ip TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, adopted_at INTEGER NOT NULL DEFAULT 0, last_seen INTEGER NOT NULL DEFAULT 0,
  state TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS media(
  id INTEGER PRIMARY KEY, name TEXT NOT NULL, kind TEXT NOT NULL, mime TEXT NOT NULL, ext TEXT NOT NULL,
  size INTEGER NOT NULL, sha256 TEXT NOT NULL UNIQUE,
  duration_ms INTEGER NOT NULL DEFAULT 0, width INTEGER NOT NULL DEFAULT 0, height INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS content_items(
  id INTEGER PRIMARY KEY, content_id INTEGER NOT NULL REFERENCES contents(id) ON DELETE CASCADE,
  media_id INTEGER NOT NULL REFERENCES media(id) ON DELETE CASCADE,
  role TEXT NOT NULL, position INTEGER NOT NULL, seconds INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS content_items_by_content ON content_items(content_id, role, position);
CREATE TABLE IF NOT EXISTS cameras(
  id INTEGER PRIMARY KEY, name TEXT NOT NULL, url TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1);
CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS recorders(
  id INTEGER PRIMARY KEY, name TEXT NOT NULL, host TEXT NOT NULL, port INTEGER NOT NULL DEFAULT 554,
  username TEXT NOT NULL DEFAULT '', password TEXT NOT NULL DEFAULT '', path TEXT NOT NULL,
  channels TEXT NOT NULL DEFAULT '1-32');
`

// columns added after the first release; each is added once, to databases that lack it.
var addedColumns = []struct{ table, column, ddl string }{
	{"contents", "config", `ALTER TABLE contents ADD COLUMN config TEXT NOT NULL DEFAULT '{}'`},
	{"cameras", "recorder_id", `ALTER TABLE cameras ADD COLUMN recorder_id INTEGER REFERENCES recorders(id) ON DELETE SET NULL`},
	{"cameras", "channel", `ALTER TABLE cameras ADD COLUMN channel INTEGER NOT NULL DEFAULT 0`},
	{"cameras", "stream", `ALTER TABLE cameras ADD COLUMN stream TEXT NOT NULL DEFAULT ''`},
	{"devices", "audio_id", `ALTER TABLE devices ADD COLUMN audio_id INTEGER REFERENCES contents(id) ON DELETE SET NULL`},
	{"devices", "volume", `ALTER TABLE devices ADD COLUMN volume INTEGER NOT NULL DEFAULT -1`},
	{"groups", "audio_id", `ALTER TABLE groups ADD COLUMN audio_id INTEGER REFERENCES contents(id) ON DELETE SET NULL`},
	{"devices", "install_id", `ALTER TABLE devices ADD COLUMN install_id TEXT NOT NULL DEFAULT ''`},
	{"groups", "volume", `ALTER TABLE groups ADD COLUMN volume INTEGER NOT NULL DEFAULT -1`},
}

var ErrNotFound = errors.New("not found")

type Store struct{ db *sql.DB }

func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer; requests are short, long-polls hold no connection
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	for _, c := range addedColumns {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, c.table, c.column).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			if _, err := db.Exec(c.ddl); err != nil {
				return nil, err
			}
		}
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func now() int64 { return time.Now().Unix() }

// ---- users and sessions

func (s *Store) UserCount() (n int, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	return
}

func (s *Store) CreateUser(username, hash string) error {
	_, err := s.db.Exec(`INSERT INTO users(username, pass_hash, created_at) VALUES(?,?,?)`, username, hash, now())
	return err
}

func (s *Store) UserByName(username string) (id int64, hash string, err error) {
	err = s.db.QueryRow(`SELECT id, pass_hash FROM users WHERE username=?`, username).Scan(&id, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

func (s *Store) CreateSession(tokenHash string, userID int64, csrf string, ttl time.Duration) error {
	_, err := s.db.Exec(`INSERT INTO sessions(token_hash, user_id, csrf, expires_at) VALUES(?,?,?,?)`,
		tokenHash, userID, csrf, time.Now().Add(ttl).Unix())
	return err
}

func (s *Store) Session(tokenHash string) (username, csrf string, err error) {
	err = s.db.QueryRow(`SELECT u.username, s.csrf FROM sessions s JOIN users u ON u.id=s.user_id
		WHERE s.token_hash=? AND s.expires_at>?`, tokenHash, now()).Scan(&username, &csrf)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

func (s *Store) DeleteSession(tokenHash string) {
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, tokenHash)
}

// ---- contents

type Content struct {
	ID     int64
	Name   string
	Type   string
	URL    string
	Config string // JSON; what it holds depends on the type
}

func (s *Store) Contents() ([]Content, error) {
	rows, err := s.db.Query(`SELECT id, name, type, url, config FROM contents ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Content
	for rows.Next() {
		var c Content
		if err := rows.Scan(&c.ID, &c.Name, &c.Type, &c.URL, &c.Config); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Content(id int64) (*Content, error) {
	var c Content
	err := s.db.QueryRow(`SELECT id, name, type, url, config FROM contents WHERE id=?`, id).Scan(&c.ID, &c.Name, &c.Type, &c.URL, &c.Config)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &c, err
}

func (s *Store) SaveContent(c *Content) error {
	if c.ID == 0 {
		if c.Config == "" {
			c.Config = "{}"
		}
		res, err := s.db.Exec(`INSERT INTO contents(name, type, url, config) VALUES(?,?,?,?)`, c.Name, c.Type, c.URL, c.Config)
		if err == nil {
			c.ID, err = res.LastInsertId()
		}
		return err
	}
	_, err := s.db.Exec(`UPDATE contents SET name=?, type=?, url=? WHERE id=?`, c.Name, c.Type, c.URL, c.ID)
	return err
}

func (s *Store) DeleteContent(id int64) error {
	_, err := s.db.Exec(`DELETE FROM contents WHERE id=?`, id)
	return err
}

// ---- groups

type Group struct {
	ID          int64
	Name        string
	Description string
	ContentID   sql.NullInt64
	AudioID     sql.NullInt64 // what its screens play besides the picture
	Volume      int           // 0 to 100; -1 leaves the screens as they are
	Devices     int
}

func (s *Store) Groups() ([]Group, error) {
	rows, err := s.db.Query(`SELECT g.id, g.name, g.description, g.content_id, g.audio_id, g.volume,
		(SELECT COUNT(*) FROM devices d WHERE d.group_id=g.id) FROM groups g ORDER BY g.name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Group
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.ID, &g.Name, &g.Description, &g.ContentID, &g.AudioID, &g.Volume, &g.Devices); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) SaveGroup(g *Group) error {
	if g.ID == 0 {
		_, err := s.db.Exec(`INSERT INTO groups(name, description, content_id, audio_id, volume) VALUES(?,?,?,?,?)`, g.Name, g.Description, g.ContentID, g.AudioID, g.Volume)
		return err
	}
	_, err := s.db.Exec(`UPDATE groups SET name=?, description=?, content_id=?, audio_id=?, volume=? WHERE id=?`, g.Name, g.Description, g.ContentID, g.AudioID, g.Volume, g.ID)
	return err
}

func (s *Store) DeleteGroup(id int64) error {
	_, err := s.db.Exec(`DELETE FROM groups WHERE id=?`, id)
	return err
}

// ---- devices

type Device struct {
	ID          int64
	UID         string
	Status      string // pending | adopted | rejected | blocked
	InstallID   string // what a player calls itself across registrations; "" from players before 0.3.1
	PairingCode string
	FailedCodes int
	Name        string
	Location    string
	Notes       string
	Photo       string
	GroupID     sql.NullInt64
	ContentID   sql.NullInt64
	AudioID     sql.NullInt64 // what it plays besides the picture; without one, its group's
	Volume      int           // 0 to 100; -1 follows the group
	HW          map[string]string
	RemoteIP    string
	CreatedAt   int64
	AdoptedAt   int64
	LastSeen    int64
	State       string
	Detail      string
}

const deviceCols = `id, uid, status, pairing_code, failed_codes, name, location, notes, photo, group_id, content_id,
	hw, remote_ip, created_at, adopted_at, last_seen, state, detail, audio_id, volume, install_id`

type scanner interface{ Scan(dest ...any) error }

func scanDevice(r scanner) (*Device, error) {
	var d Device
	var hw string
	err := r.Scan(&d.ID, &d.UID, &d.Status, &d.PairingCode, &d.FailedCodes, &d.Name, &d.Location, &d.Notes, &d.Photo,
		&d.GroupID, &d.ContentID, &hw, &d.RemoteIP, &d.CreatedAt, &d.AdoptedAt, &d.LastSeen, &d.State, &d.Detail, &d.AudioID, &d.Volume, &d.InstallID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d.HW = map[string]string{}
	_ = json.Unmarshal([]byte(hw), &d.HW)
	return &d, nil
}

func (s *Store) Devices() ([]*Device, error) {
	rows, err := s.db.Query(`SELECT ` + deviceCols + ` FROM devices ORDER BY status DESC, name COLLATE NOCASE, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) Device(id int64) (*Device, error) {
	return scanDevice(s.db.QueryRow(`SELECT `+deviceCols+` FROM devices WHERE id=?`, id))
}

func (s *Store) DeviceByToken(tokenHash string) (*Device, error) {
	return scanDevice(s.db.QueryRow(`SELECT `+deviceCols+` FROM devices WHERE token_hash=?`, tokenHash))
}

func (s *Store) PendingCount() (n int, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*) FROM devices WHERE status='pending'`).Scan(&n)
	return
}

// CreateDevice records a screen that asks to be adopted. What the same
// installation left behind earlier, waiting or rejected, makes way for it, so
// a player that starts over does not show up twice.
func (s *Store) CreateDevice(uid, tokenHash, code string, hw map[string]string, ip, installID string) error {
	b, _ := json.Marshal(hw)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if installID != "" {
		if _, err := tx.Exec(`DELETE FROM devices WHERE install_id=? AND status IN ('pending','rejected')`, installID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO devices(uid, token_hash, status, pairing_code, hw, remote_ip, created_at, last_seen, install_id)
		VALUES(?,?,'pending',?,?,?,?,?,?)`, uid, tokenHash, code, string(b), ip, now(), now(), installID); err != nil {
		return err
	}
	return tx.Commit()
}

// InstallBlocked tells whether an administrator blocked this installation.
func (s *Store) InstallBlocked(installID string) bool {
	if installID == "" {
		return false
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM devices WHERE install_id=? AND status='blocked'`, installID).Scan(&n)
	return n > 0
}

// TurnAway ends a screen's wait for adoption: "rejected" sends it back to
// where it asks for a server, "blocked" also keeps it from asking here again.
func (s *Store) TurnAway(id int64, status string) error {
	_, err := s.db.Exec(`UPDATE devices SET status=?, pairing_code='', failed_codes=0 WHERE id=? AND status='pending'`, status, id)
	return err
}

func (s *Store) TouchDevice(id int64, ip, state, detail string, haveStatus bool) {
	if haveStatus {
		_, _ = s.db.Exec(`UPDATE devices SET last_seen=?, remote_ip=?, state=?, detail=? WHERE id=?`, now(), ip, state, detail, id)
		return
	}
	_, _ = s.db.Exec(`UPDATE devices SET last_seen=?, remote_ip=? WHERE id=?`, now(), ip, id)
}

// SetDeviceVersion records the player version a device reports after an update.
func (s *Store) SetDeviceVersion(d *Device, version string) {
	hw := map[string]string{}
	for k, v := range d.HW {
		hw[k] = v
	}
	hw["app_version"] = version
	raw, err := json.Marshal(hw)
	if err != nil {
		return
	}
	if _, err := s.db.Exec(`UPDATE devices SET hw=? WHERE id=?`, string(raw), d.ID); err == nil {
		d.HW = hw
	}
}

func (s *Store) Adopt(id int64, name, location string, groupID sql.NullInt64) error {
	_, err := s.db.Exec(`UPDATE devices SET status='adopted', pairing_code='', failed_codes=0, name=?, location=?,
		group_id=?, adopted_at=? WHERE id=? AND status='pending'`, name, location, groupID, now(), id)
	return err
}

// WrongCode counts a failed adoption attempt and, after five, replaces the code.
func (s *Store) WrongCode(id int64, newCode string) {
	_, _ = s.db.Exec(`UPDATE devices SET failed_codes=failed_codes+1 WHERE id=?`, id)
	_, _ = s.db.Exec(`UPDATE devices SET pairing_code=?, failed_codes=0 WHERE id=? AND failed_codes>=5`, newCode, id)
}

func (s *Store) UpdateDevice(d *Device) error {
	_, err := s.db.Exec(`UPDATE devices SET name=?, location=?, notes=?, photo=?, group_id=?, content_id=?, audio_id=?, volume=? WHERE id=?`,
		d.Name, d.Location, d.Notes, d.Photo, d.GroupID, d.ContentID, d.AudioID, d.Volume, d.ID)
	return err
}

func (s *Store) DeleteDevice(id int64) error {
	_, err := s.db.Exec(`DELETE FROM devices WHERE id=?`, id)
	return err
}

// PurgeStalePending removes never-adopted devices that stopped calling in:
// those still waiting, and those that were rejected and have been told so.
// Blocked ones stay, since the record is what keeps them out.
func (s *Store) PurgeStalePending(olderThan time.Duration) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM devices WHERE status IN ('pending','rejected') AND last_seen<?`, time.Now().Add(-olderThan).Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) PurgeSessions() { _, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at<?`, now()) }

// EffectiveContent is the device's own content or, failing that, its group's.
// A schedule counts as what it shows at this moment.
func (s *Store) EffectiveContent(d *Device) (*Content, error) {
	c, err := s.assigned(d)
	if err != nil || c == nil {
		return nil, err
	}
	return s.Resolve(c, time.Now())
}

// assigned is the content a screen was given, its own or its group's, as it
// is: a schedule is not yet turned into what it shows.
func (s *Store) assigned(d *Device) (*Content, error) {
	id := d.ContentID
	if !id.Valid && d.GroupID.Valid {
		if err := s.db.QueryRow(`SELECT content_id FROM groups WHERE id=?`, d.GroupID.Int64).Scan(&id); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if !id.Valid {
		return nil, nil
	}
	c, err := s.Content(id.Int64)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// ---- media library

// Media is one uploaded file: a video, a picture or a piece of music.
type Media struct {
	ID         int64
	Name       string
	Kind       string // video | image | audio
	Mime       string
	Ext        string
	Size       int64
	SHA256     string
	DurationMs int64
	Width      int
	Height     int
	CreatedAt  int64
	Uses       int // playlist entries that refer to it
}

// File is the name of the file in the media directory.
func (m Media) File() string { return m.SHA256 + "." + m.Ext }

const mediaCols = `m.id, m.name, m.kind, m.mime, m.ext, m.size, m.sha256, m.duration_ms, m.width, m.height, m.created_at`

func scanMedia(r scanner, m *Media, extra ...any) error {
	dest := append([]any{&m.ID, &m.Name, &m.Kind, &m.Mime, &m.Ext, &m.Size, &m.SHA256, &m.DurationMs, &m.Width, &m.Height, &m.CreatedAt}, extra...)
	return r.Scan(dest...)
}

func (s *Store) MediaList() ([]Media, error) {
	rows, err := s.db.Query(`SELECT ` + mediaCols + `, (SELECT COUNT(*) FROM content_items i WHERE i.media_id=m.id)
		FROM media m ORDER BY m.created_at DESC, m.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Media
	for rows.Next() {
		var m Media
		if err := scanMedia(rows, &m, &m.Uses); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) Media(id int64) (*Media, error) {
	var m Media
	err := scanMedia(s.db.QueryRow(`SELECT `+mediaCols+` FROM media m WHERE m.id=?`, id), &m)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &m, err
}

func (s *Store) MediaBySHA(sum string) (*Media, error) {
	var m Media
	err := scanMedia(s.db.QueryRow(`SELECT `+mediaCols+` FROM media m WHERE m.sha256=?`, sum), &m)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &m, err
}

func (s *Store) CreateMedia(m *Media) error {
	res, err := s.db.Exec(`INSERT INTO media(name, kind, mime, ext, size, sha256, duration_ms, width, height, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, m.Name, m.Kind, m.Mime, m.Ext, m.Size, m.SHA256, m.DurationMs, m.Width, m.Height, now())
	if err == nil {
		m.ID, err = res.LastInsertId()
	}
	return err
}

func (s *Store) RenameMedia(id int64, name string) error {
	_, err := s.db.Exec(`UPDATE media SET name=? WHERE id=?`, name, id)
	return err
}

func (s *Store) DeleteMedia(id int64) error {
	_, err := s.db.Exec(`DELETE FROM media WHERE id=?`, id)
	return err
}

// ---- playlist items

// Item is one entry of a playlist: something to look at ("visual") or
// background music ("audio").
type Item struct {
	ID       int64
	Role     string
	Position int
	Seconds  int // how long a picture stays; unused for video and audio
	Media    Media
}

func (s *Store) Items(contentID int64) ([]Item, error) {
	rows, err := s.db.Query(`SELECT i.id, i.role, i.position, i.seconds, `+mediaCols+`
		FROM content_items i JOIN media m ON m.id=i.media_id WHERE i.content_id=? ORDER BY i.role DESC, i.position, i.id`, contentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.ID, &it.Role, &it.Position, &it.Seconds, &it.Media.ID, &it.Media.Name, &it.Media.Kind, &it.Media.Mime,
			&it.Media.Ext, &it.Media.Size, &it.Media.SHA256, &it.Media.DurationMs, &it.Media.Width, &it.Media.Height, &it.Media.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ItemCounts gives the number of visual entries of every playlist.
func (s *Store) ItemCounts() (map[int64]int, error) {
	rows, err := s.db.Query(`SELECT content_id, COUNT(*) FROM content_items WHERE role='visual' GROUP BY content_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

func (s *Store) ItemCount(contentID int64) (n int, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*) FROM content_items WHERE content_id=?`, contentID).Scan(&n)
	return
}

func (s *Store) AddItem(contentID, mediaID int64, role string, seconds int) error {
	_, err := s.db.Exec(`INSERT INTO content_items(content_id, media_id, role, seconds, position)
		VALUES(?,?,?,?, (SELECT COALESCE(MAX(position),0)+1 FROM content_items WHERE content_id=? AND role=?))`,
		contentID, mediaID, role, seconds, contentID, role)
	return err
}

// MoveItem swaps an entry with its neighbour and renumbers that part of the playlist.
func (s *Store) MoveItem(contentID, itemID int64, up bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var role string
	if err := tx.QueryRow(`SELECT role FROM content_items WHERE id=? AND content_id=?`, itemID, contentID).Scan(&role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	rows, err := tx.Query(`SELECT id FROM content_items WHERE content_id=? AND role=? ORDER BY position, id`, contentID, role)
	if err != nil {
		return err
	}
	var ids []int64
	at := -1
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		if id == itemID {
			at = len(ids)
		}
		ids = append(ids, id)
	}
	rows.Close()
	to := at + 1
	if up {
		to = at - 1
	}
	if at >= 0 && to >= 0 && to < len(ids) {
		ids[at], ids[to] = ids[to], ids[at]
	}
	for i, id := range ids {
		if _, err := tx.Exec(`UPDATE content_items SET position=? WHERE id=?`, i+1, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) SetItemSeconds(contentID, itemID int64, seconds int) error {
	_, err := s.db.Exec(`UPDATE content_items SET seconds=? WHERE id=? AND content_id=?`, seconds, itemID, contentID)
	return err
}

func (s *Store) DeleteItem(contentID, itemID int64) error {
	_, err := s.db.Exec(`DELETE FROM content_items WHERE id=? AND content_id=?`, itemID, contentID)
	return err
}

func (s *Store) SetContentConfig(id int64, config string) error {
	_, err := s.db.Exec(`UPDATE contents SET config=? WHERE id=?`, config, id)
	return err
}

// ---- cameras

// Camera is a video source the server pulls in to build camera walls from.
// Its address may carry a password; it never leaves the server.
type Camera struct {
	ID         int64
	Name       string
	URL        string
	Enabled    bool
	RecorderID sql.NullInt64 // the recorder it was found on, if any
	Channel    int           // and its channel number there
	Stream     string        // "main" or "sub" where it differs from the recorder's own; otherwise empty
}

func (s *Store) Cameras() ([]Camera, error) {
	rows, err := s.db.Query(`SELECT id, name, url, enabled, recorder_id, channel, stream FROM cameras ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Camera
	for rows.Next() {
		var c Camera
		if err := rows.Scan(&c.ID, &c.Name, &c.URL, &c.Enabled, &c.RecorderID, &c.Channel, &c.Stream); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Camera(id int64) (*Camera, error) {
	var c Camera
	err := s.db.QueryRow(`SELECT id, name, url, enabled, recorder_id, channel, stream FROM cameras WHERE id=?`, id).Scan(&c.ID, &c.Name, &c.URL, &c.Enabled, &c.RecorderID, &c.Channel, &c.Stream)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &c, err
}

func (s *Store) SaveCamera(c *Camera) error {
	if c.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO cameras(name, url, enabled, recorder_id, channel, stream) VALUES(?,?,?,?,?,?)`, c.Name, c.URL, c.Enabled, c.RecorderID, c.Channel, c.Stream)
		if err == nil {
			c.ID, err = res.LastInsertId()
		}
		return err
	}
	_, err := s.db.Exec(`UPDATE cameras SET name=?, url=?, enabled=?, recorder_id=?, channel=?, stream=? WHERE id=?`, c.Name, c.URL, c.Enabled, c.RecorderID, c.Channel, c.Stream, c.ID)
	return err
}

func (s *Store) DeleteCamera(id int64) error {
	_, err := s.db.Exec(`DELETE FROM cameras WHERE id=?`, id)
	return err
}

func (s *Store) CameraCount() (n int, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*) FROM cameras`).Scan(&n)
	return
}

// ---- recorders

// Recorder is an NVR, DVR or IP camera whose streams differ only in a channel
// number. Its password never leaves the server.
type Recorder struct {
	ID       int64
	Name     string
	Host     string
	Port     int
	Username string
	Password string
	Path     string // "{n}" stands for the channel number
	Channels string // the channel numbers to look for, like "1-16"
}

func (s *Store) Recorders() ([]Recorder, error) {
	rows, err := s.db.Query(`SELECT id, name, host, port, username, password, path, channels FROM recorders ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Recorder
	for rows.Next() {
		var rc Recorder
		if err := rows.Scan(&rc.ID, &rc.Name, &rc.Host, &rc.Port, &rc.Username, &rc.Password, &rc.Path, &rc.Channels); err != nil {
			return nil, err
		}
		out = append(out, rc)
	}
	return out, rows.Err()
}

func (s *Store) Recorder(id int64) (*Recorder, error) {
	var rc Recorder
	err := s.db.QueryRow(`SELECT id, name, host, port, username, password, path, channels FROM recorders WHERE id=?`, id).
		Scan(&rc.ID, &rc.Name, &rc.Host, &rc.Port, &rc.Username, &rc.Password, &rc.Path, &rc.Channels)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &rc, err
}

// SaveRecorder stores the recorder and points the cameras found on it at its new address.
func (s *Store) SaveRecorder(rc *Recorder) error {
	if rc.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO recorders(name, host, port, username, password, path, channels) VALUES(?,?,?,?,?,?,?)`,
			rc.Name, rc.Host, rc.Port, rc.Username, rc.Password, rc.Path, rc.Channels)
		if err == nil {
			rc.ID, err = res.LastInsertId()
		}
		return err
	}
	if _, err := s.db.Exec(`UPDATE recorders SET name=?, host=?, port=?, username=?, password=?, path=?, channels=? WHERE id=?`,
		rc.Name, rc.Host, rc.Port, rc.Username, rc.Password, rc.Path, rc.Channels, rc.ID); err != nil {
		return err
	}
	cams, err := s.Cameras()
	if err != nil {
		return err
	}
	for _, c := range cams {
		if c.RecorderID.Valid && c.RecorderID.Int64 == rc.ID {
			if _, err := s.db.Exec(`UPDATE cameras SET url=? WHERE id=?`, rc.URLFor(c.Channel, c.Stream), c.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// DeleteRecorder forgets the recorder; the cameras found on it stay, with the address they have.
func (s *Store) DeleteRecorder(id int64) error {
	_, err := s.db.Exec(`DELETE FROM recorders WHERE id=?`, id)
	return err
}

// ---- settings

// Secret returns a random value kept under key, creating it on first use.
func (s *Store) Secret(key string, make func() string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if err == nil {
		return v, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	v = make()
	_, err = s.db.Exec(`INSERT INTO settings(key, value) VALUES(?,?)`, key, v)
	return v, err
}

// ContentUse tells, for every content shown by at least one adopted screen,
// when such a screen last called in. A schedule counts as what it shows now and
// as what it is about to show, so that the latter is ready when its time comes.
func (s *Store) ContentUse() (map[int64]int64, error) {
	rows, err := s.db.Query(`SELECT COALESCE(d.content_id, g.content_id), MAX(d.last_seen) FROM devices d
		LEFT JOIN groups g ON g.id=d.group_id
		WHERE d.status='adopted' AND COALESCE(d.content_id, g.content_id) IS NOT NULL GROUP BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var id, seen int64
		if err := rows.Scan(&id, &seen); err != nil {
			return nil, err
		}
		out[id] = seen
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	scheds, err := s.schedules()
	if err != nil {
		return nil, err
	}
	at := time.Now()
	for id, cfg := range scheds {
		seen, ok := out[id]
		if !ok {
			continue
		}
		delete(out, id)
		for _, target := range []int64{cfg.At(at), cfg.At(at.Add(warmUp))} {
			if _, nested := scheds[target]; target != 0 && !nested && out[target] < seen {
				out[target] = seen
			}
		}
	}
	return out, nil
}
