package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// mpvEvent is something mpv tells on its own, like a file that ended.
type mpvEvent struct {
	Name   string   `json:"event"`
	Reason string   `json:"reason"`
	Args   []string `json:"args"`
}

type mpvReply struct {
	ID    int             `json:"request_id"`
	Error string          `json:"error"`
	Data  json.RawMessage `json:"data"`
}

// MPV is one mpv process, driven over its JSON IPC channel.
type MPV struct {
	bin, name string
	args      []string
	onStart   func(*MPV)   // puts back what a fresh process forgot: volume, mute
	onMessage func(string) // a key the player bound in mpv was pressed

	mu     sync.Mutex
	cmd    *exec.Cmd
	conn   io.ReadWriteCloser
	next   int
	wait   map[int]chan mpvReply
	dead   chan struct{}
	events chan mpvEvent
}

var errNotRunning = errors.New("mpv is not running")

func newMPV(bin, name string, args []string) *MPV {
	dead := make(chan struct{})
	close(dead)
	return &MPV{bin: bin, name: name, args: args, dead: dead, events: make(chan mpvEvent, 64), wait: map[int]chan mpvReply{}}
}

// Alive tells whether the process runs and answers.
func (m *MPV) Alive() bool {
	select {
	case <-m.Dead():
		return false
	default:
		return true
	}
}

// Dead is closed once the running process is gone.
func (m *MPV) Dead() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dead
}

func (m *MPV) Events() <-chan mpvEvent { return m.events }

// Drain forgets the events of whatever played before.
func (m *MPV) Drain() {
	for {
		select {
		case <-m.events:
		default:
			return
		}
	}
}

// Ensure starts mpv unless it runs already.
func (m *MPV) Ensure() error {
	if m.Alive() {
		return nil
	}
	return m.Start()
}

func (m *MPV) Start() error {
	m.Stop()
	path := ipcPath(m.name)
	args := append([]string{"--input-ipc-server=" + path, "--idle=yes", "--no-terminal", "--no-config",
		"--no-input-default-bindings", "--input-media-keys=no"}, m.args...)
	cmd := exec.Command(m.bin, args...)
	prepare(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	adopt(cmd)
	gone := make(chan struct{})
	go func() { _ = cmd.Wait(); close(gone) }()
	var conn io.ReadWriteCloser
	var err error
	for deadline := time.Now().Add(15 * time.Second); ; {
		if conn, err = ipcDial(path); err == nil {
			break
		}
		select {
		case <-gone:
			return fmt.Errorf("mpv (%s) ended right after it started", m.name)
		case <-time.After(150 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			killTree(cmd)
			return fmt.Errorf("mpv (%s) does not answer: %w", m.name, err)
		}
	}
	dead := make(chan struct{})
	m.mu.Lock()
	m.cmd, m.conn, m.dead = cmd, conn, dead
	m.mu.Unlock()
	go m.read(conn, dead, gone)
	log.Printf("mpv (%s) started", m.name)
	if m.onStart != nil {
		m.onStart(m)
	}
	return nil
}

func (m *MPV) read(conn io.ReadWriteCloser, dead, gone chan struct{}) {
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := sc.Bytes()
		var r mpvReply
		if json.Unmarshal(line, &r) == nil && r.ID != 0 {
			m.mu.Lock()
			ch := m.wait[r.ID]
			delete(m.wait, r.ID)
			m.mu.Unlock()
			if ch != nil {
				ch <- r
			}
			continue
		}
		var ev mpvEvent
		if json.Unmarshal(line, &ev) == nil && ev.Name != "" {
			if ev.Name == "client-message" {
				if len(ev.Args) > 0 && m.onMessage != nil {
					go m.onMessage(ev.Args[0])
				}
				continue
			}
			select {
			case m.events <- ev:
			default: // nobody listens; the oldest gives way
				select {
				case <-m.events:
				default:
				}
				select {
				case m.events <- ev:
				default:
				}
			}
		}
	}
	_ = conn.Close()
	select { // the channel may close a moment before the process is gone
	case <-gone:
	case <-time.After(3 * time.Second):
	}
	close(dead)
	log.Printf("mpv (%s) is gone", m.name)
}

// Stop ends the process, kindly first.
func (m *MPV) Stop() {
	m.mu.Lock()
	cmd, conn, dead := m.cmd, m.conn, m.dead
	m.cmd, m.conn = nil, nil
	m.mu.Unlock()
	if cmd == nil {
		return
	}
	if conn != nil {
		_, _ = conn.Write([]byte(`{"command":["quit"]}` + "\n"))
	}
	select {
	case <-dead:
	case <-time.After(1500 * time.Millisecond):
	}
	killTree(cmd)
	if conn != nil {
		_ = conn.Close()
	}
	select {
	case <-dead:
	case <-time.After(3 * time.Second):
	}
}

func (m *MPV) send(command any) (json.RawMessage, error) {
	m.mu.Lock()
	if m.conn == nil {
		m.mu.Unlock()
		return nil, errNotRunning
	}
	m.next++
	id, ch, dead := m.next, make(chan mpvReply, 1), m.dead
	m.wait[id] = ch
	raw, _ := json.Marshal(map[string]any{"command": command, "request_id": id})
	_, err := m.conn.Write(append(raw, '\n'))
	m.mu.Unlock()
	forget := func() {
		m.mu.Lock()
		delete(m.wait, id)
		m.mu.Unlock()
	}
	if err != nil {
		forget()
		return nil, err
	}
	select {
	case r := <-ch:
		if r.Error != "success" {
			return nil, errors.New("mpv: " + r.Error)
		}
		return r.Data, nil
	case <-dead:
		forget()
		return nil, errNotRunning
	case <-time.After(8 * time.Second):
		forget()
		return nil, errors.New("mpv does not answer")
	}
}

// Cmd runs an mpv command such as loadfile.
func (m *MPV) Cmd(args ...any) error {
	_, err := m.send(args)
	return err
}

func (m *MPV) Set(property string, value any) error {
	return m.Cmd("set_property", property, value)
}

// Int reads a whole-number property; 0 when mpv does not know it.
func (m *MPV) Int(property string) int {
	raw, err := m.send([]any{"get_property", property})
	if err != nil {
		return 0
	}
	var f float64
	_ = json.Unmarshal(raw, &f)
	return int(f)
}

// Overlay draws text over whatever mpv shows; an empty text removes it. The
// text is in ASS, laid out on a screen 720 units high.
func (m *MPV) Overlay(id int, ass string) {
	format := "ass-events"
	if ass == "" {
		format = "none"
	}
	_, _ = m.send(map[string]any{"name": "osd-overlay", "id": id, "format": format, "data": ass, "res_x": 0, "res_y": 720})
}

// assText makes a text safe to put between ASS tags.
func assText(s string) string {
	s = strings.NewReplacer("\\", "\\\u2060", "{", "\\{", "}", "\\}", "\r", " ", "\n", " ").Replace(s)
	return s
}
