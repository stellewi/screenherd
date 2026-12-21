package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestCheckPassword(t *testing.T) {
	long := strings.Repeat("a", 73)
	for _, c := range []struct{ pass, again, want string }{
		{"short", "short", "err.password_short"},
		{"abcdefghi", "abcdefghi", "err.password_short"}, // nine
		{"abcdefghij", "abcdefghij", ""},                 // ten
		{"abcdefghij", "abcdefghik", "err.password_match"},
		{strings.Repeat("a", 72), strings.Repeat("a", 72), ""},
		{long, long, "err.password_long"}, // bcrypt would refuse it
	} {
		if got := checkPassword(c.pass, c.again); got != c.want {
			t.Errorf("checkPassword(%q…, %q…) = %q, want %q", c.pass[:min(len(c.pass), 6)], c.again[:min(len(c.again), 6)], got, c.want)
		}
	}
}

func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := OpenStore(filepath.Join(dir, "screenherd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, dir
}

func mustAdd(t *testing.T, s *Store, name, pass string) int64 {
	t.Helper()
	h, err := hashPassword(pass)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddUser(name, h); err != nil {
		t.Fatal(err)
	}
	id, _, err := s.UserByName(name)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestUserStore(t *testing.T) {
	s, _ := newTestStore(t)
	alice := mustAdd(t, s, "alice", "alice-password")
	bob := mustAdd(t, s, "bob", "bob-password-1")

	h, _ := hashPassword("x")
	for _, name := range []string{"alice", "ALICE", "Alice"} {
		if err := s.AddUser(name, h); !errors.Is(err, ErrUserTaken) {
			t.Errorf("AddUser(%q) = %v, want ErrUserTaken", name, err)
		}
	}

	// two sessions of bob and one of alice; a new password keeps only the named one
	for i, tok := range []string{"tok-b1", "tok-b2"} {
		if err := s.CreateSession(tok, bob, "csrf", time.Hour); err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
	}
	if err := s.CreateSession("tok-a1", alice, "csrf", time.Hour); err != nil {
		t.Fatal(err)
	}
	nh, _ := hashPassword("bob-new-password")
	if err := s.SetPassword(bob, nh, "tok-b2"); err != nil {
		t.Fatal(err)
	}
	for tok, want := range map[string]bool{"tok-b1": false, "tok-b2": true, "tok-a1": true} {
		if _, _, err := s.Session(tok); (err == nil) != want {
			t.Errorf("session %s alive = %v, want %v", tok, err == nil, want)
		}
	}
	if _, hash, _ := s.UserByName("bob"); bcrypt.CompareHashAndPassword([]byte(hash), []byte("bob-new-password")) != nil {
		t.Error("the new password does not match")
	}
	if err := s.SetPassword(bob, nh, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Session("tok-b2"); err == nil {
		t.Error("with no session to keep, every session of the user should go")
	}
	if err := s.SetPassword(9999, nh, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetPassword on a missing user = %v, want ErrNotFound", err)
	}

	us, err := s.Users()
	if err != nil || len(us) != 2 || us[0].Username != "alice" || us[0].Sessions != 1 || us[1].Sessions != 0 {
		t.Fatalf("Users() = %+v, %v", us, err)
	}

	if err := s.DeleteUser(bob); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UserNameByID(bob); !errors.Is(err, ErrNotFound) {
		t.Errorf("a removed user is still there: %v", err)
	}
	if err := s.DeleteUser(alice); !errors.Is(err, ErrLastUser) {
		t.Errorf("removing the last user = %v, want ErrLastUser", err)
	}
	if err := s.DeleteUser(9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("removing a missing user = %v, want ErrNotFound", err)
	}
	if n, _ := s.UserCount(); n != 1 {
		t.Errorf("%d users left, want 1", n)
	}
}

// runUser runs "screenherd user ..." and returns what it printed.
func runUser(stdin string, args ...string) (out, errOut string, code int) {
	var o, e bytes.Buffer
	handled, code := runCLI(append([]string{"user"}, args...), strings.NewReader(stdin), &o, &e)
	if !handled {
		return "", "not handled", -1
	}
	return o.String(), e.String(), code
}

func TestCLI(t *testing.T) {
	if handled, _ := runCLI([]string{"-listen", ":1"}, nil, nil, nil); handled {
		t.Fatal("server flags must not be taken for a user command")
	}
	s, dir := newTestStore(t)
	bob := mustAdd(t, s, "bob", "bob-password-1")
	if err := s.CreateSession("tok-b", bob, "csrf", time.Hour); err != nil {
		t.Fatal(err)
	}
	s.Close() // the command opens the database itself

	out, _, code := runUser("", "list", "-data", dir)
	if code != 0 || !strings.Contains(out, "bob") || !strings.Contains(out, "1 session") {
		t.Errorf("list: code %d, %q", code, out)
	}

	// a made-up password, with the flag before and after the name
	for _, args := range [][]string{{"reset", "bob", "-data", dir}, {"reset", "-data", dir, "bob"}} {
		out, errOut, code := runUser("", args...)
		if code != 0 {
			t.Fatalf("%v: code %d: %s", args, code, errOut)
		}
		i := strings.Index(out, "New password: ")
		if i < 0 {
			t.Fatalf("%v: no password in %q", args, out)
		}
		pass := strings.Fields(out[i+len("New password: "):])[0]
		if len(pass) != 16 {
			t.Errorf("made-up password %q is not 16 characters", pass)
		}
		st, _ := OpenStore(filepath.Join(dir, "screenherd.db"))
		_, hash, _ := st.UserByName("bob")
		okPass := bcrypt.CompareHashAndPassword([]byte(hash), []byte(pass)) == nil
		_, _, sessErr := st.Session("tok-b")
		st.Close()
		if !okPass {
			t.Errorf("%v: the printed password does not work", args)
		}
		if sessErr == nil {
			t.Errorf("%v: the user is still signed in after a reset", args)
		}
	}

	// the password from standard input
	out, errOut, code := runUser("my-chosen-password\n", "reset", "bob", "-stdin", "-data", dir)
	if code != 0 || strings.Contains(out, "my-chosen-password") {
		t.Errorf("-stdin: code %d, out %q, err %q (the password must not be echoed)", code, out, errOut)
	}
	st, _ := OpenStore(filepath.Join(dir, "screenherd.db"))
	_, hash, _ := st.UserByName("bob")
	st.Close()
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("my-chosen-password")) != nil {
		t.Error("-stdin: the chosen password was not set")
	}
	if _, errOut, code := runUser("short\n", "reset", "bob", "-stdin", "-data", dir); code != 1 || !strings.Contains(errOut, "10 characters") {
		t.Errorf("a short password from stdin: code %d, %q", code, errOut)
	}

	if _, errOut, code := runUser("", "reset", "nobody", "-data", dir); code != 1 || !strings.Contains(errOut, "no user called") {
		t.Errorf("unknown user: code %d, %q", code, errOut)
	}
	out, _, code = runUser("", "add", "carol", "-data", dir)
	if code != 0 || !strings.Contains(out, "New password:") {
		t.Errorf("add: code %d, %q", code, out)
	}
	if _, errOut, code := runUser("", "add", "CAROL", "-data", dir); code != 1 || !strings.Contains(errOut, "already") {
		t.Errorf("add twice: code %d, %q", code, errOut)
	}
	if _, errOut, code := runUser("", "add", "x y", "-data", dir); code != 1 {
		t.Errorf("a bad user name: code %d, %q", code, errOut)
	}
	if _, _, code := runUser("", "reset", "-data", dir); code != 1 {
		t.Errorf("reset without a name: code %d", code)
	}
	if _, errOut, code := runUser("", "list", "-data", filepath.Join(dir, "nope")); code != 1 || !strings.Contains(errOut, "no database") {
		t.Errorf("no database: code %d, %q", code, errOut)
	}
	if out, _, code := runUser(""); code != 0 || !strings.Contains(out, "Usage") {
		t.Errorf("no command shows the usage: code %d", code)
	}
	if _, _, code := runUser("", "frobnicate"); code != 2 {
		t.Errorf("unknown command: code %d, want 2", code)
	}
}

func TestRandomPassword(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		p, err := randomPassword()
		if err != nil || checkPassword(p, p) != "" || strings.ContainsAny(p, "0OIl1") || seen[p] {
			t.Fatalf("bad made-up password %q (%v)", p, err)
		}
		seen[p] = true
	}
}
