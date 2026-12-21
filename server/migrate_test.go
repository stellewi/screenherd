package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAdoptOldDatabase(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"screenfleet.db", "screenfleet.db-wal"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	adoptOldDatabase(dir)
	for f, want := range map[string]string{"screenherd.db": "screenfleet.db", "screenherd.db-wal": "screenfleet.db-wal"} {
		got, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v; want %q", f, got, err, want)
		}
	}
	for _, f := range []string{"screenfleet.db", "screenfleet.db-wal"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s is still there", f)
		}
	}

	// A database that already has the new name is left alone, old one included.
	if err := os.WriteFile(filepath.Join(dir, "screenfleet.db"), []byte("older"), 0o600); err != nil {
		t.Fatal(err)
	}
	adoptOldDatabase(dir)
	if got, _ := os.ReadFile(filepath.Join(dir, "screenherd.db")); string(got) != "screenfleet.db" {
		t.Errorf("the new database was overwritten: %q", got)
	}

	// Nothing there at all is fine.
	adoptOldDatabase(t.TempDir())
}
