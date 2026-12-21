package main

import (
	"bufio"
	"crypto/rand"
	"flag"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const cliUsage = `Usage:
  screenherd user list                    list the people who can sign in to the panel
  screenherd user add NAME                add one (a password is made up and shown)
  screenherd user reset NAME              set a new password for one who forgot theirs

Options:
  -data DIR   the server's data directory (default: $SCREENHERD_DATA, else
              /var/lib/screenherd if the server is installed there, else ./data)
  -stdin      take the password from the first line of standard input
              instead of making one up

These commands work while the server runs. Anyone signed in as that user is
signed out when their password is reset.
`

// runCLI handles "screenherd user ..." and reports whether it did; the server
// itself starts only when it did not.
func runCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) (handled bool, code int) {
	if len(args) == 0 || args[0] != "user" {
		return false, 0
	}
	fail := func(format string, a ...any) (bool, int) {
		fmt.Fprintf(stderr, "screenherd: "+format+"\n", a...)
		return true, 1
	}
	if len(args) < 2 || args[1] == "-h" || args[1] == "-help" || args[1] == "--help" || args[1] == "help" {
		fmt.Fprint(stdout, cliUsage)
		return true, 0
	}
	cmd := args[1]
	if cmd == "reset-password" {
		cmd = "reset"
	}
	if cmd != "list" && cmd != "add" && cmd != "reset" {
		fmt.Fprintf(stderr, "screenherd: unknown command %q\n\n%s", "user "+args[1], cliUsage)
		return true, 2
	}
	fs := flag.NewFlagSet("user "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data", "", "data directory")
	fromStdin := fs.Bool("stdin", false, "read the password from standard input")
	rest, err := parseMixed(fs, args[2:])
	if err != nil {
		return true, 2
	}
	var name string
	if cmd != "list" {
		if len(rest) != 1 {
			return fail("%q needs exactly one user name\n\n%s", "user "+cmd, cliUsage)
		}
		name = rest[0]
	} else if len(rest) != 0 {
		return fail("%q takes no name", "user list")
	}

	dir := resolveDataDir(*dataDir)
	dbPath := filepath.Join(dir, "screenherd.db")
	if _, err := os.Stat(dbPath); err != nil {
		return fail("there is no database at %s. Pass the server's data directory with -data.", dbPath)
	}
	if err := dropToOwner(dbPath); err != nil { // so files it touches stay the server's own
		return fail("%v", err)
	}
	store, err := OpenStore(dbPath)
	if err != nil {
		return fail("cannot open the database: %v", err)
	}
	defer store.Close()

	if cmd == "list" {
		us, err := store.Users()
		if err != nil {
			return fail("%v", err)
		}
		if len(us) == 0 {
			fmt.Fprintln(stdout, "No users yet. Open the panel in a browser to create the first one.")
			return true, 0
		}
		fmt.Fprintf(stdout, "%-32s %-10s %s\n", "USER", "CREATED", "SIGNED IN")
		for _, u := range us {
			fmt.Fprintf(stdout, "%-32s %-10s %d session(s)\n", u.Username, time.Unix(u.CreatedAt, 0).Format("2006-01-02"), u.Sessions)
		}
		return true, 0
	}

	var pass string
	if *fromStdin {
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && line == "" {
			return fail("no password on standard input")
		}
		pass = strings.TrimRight(line, "\r\n")
		if e := checkPassword(pass, pass); e != "" {
			return fail("%s", translate("en", e))
		}
	} else if pass, err = randomPassword(); err != nil {
		return fail("%v", err)
	}
	hash, err := hashPassword(pass)
	if err != nil {
		return fail("%v", err)
	}
	shown := ""
	if !*fromStdin {
		shown = " " + pass
	}

	if cmd == "add" {
		if !usernameRE.MatchString(name) {
			return fail("%s", translate("en", "err.username"))
		}
		switch err := store.AddUser(name, hash); err {
		case nil:
		case ErrUserTaken:
			return fail("there is already a user called %q", name)
		default:
			return fail("%v", err)
		}
		fmt.Fprintf(stdout, "User %s added.%s\n", name, passwordNote(shown))
		return true, 0
	}

	id, _, err := store.UserByName(name)
	if err != nil {
		return fail("there is no user called %q. Try: screenherd user list", name)
	}
	if err := store.SetPassword(id, hash, ""); err != nil {
		return fail("%v", err)
	}
	fmt.Fprintf(stdout, "The password of %s is changed and they are signed out everywhere.%s\n", name, passwordNote(shown))
	return true, 0
}

func passwordNote(shown string) string {
	if shown == "" {
		return ""
	}
	return "\nNew password:" + shown + "\nSign in with it, then choose your name at the top right to change it."
}

// parseMixed parses flags that may come before or after the positional
// arguments, which Go's flag package does not do by itself.
func parseMixed(fs *flag.FlagSet, args []string) (positional []string, err error) {
	for {
		if err = fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// resolveDataDir finds the data directory when -data was not given.
func resolveDataDir(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if env := os.Getenv("SCREENHERD_DATA"); env != "" {
		return env
	}
	if _, err := os.Stat("/var/lib/screenherd/screenherd.db"); err == nil {
		return "/var/lib/screenherd"
	}
	return "./data"
}

// randomPassword makes a password of 16 characters without look-alikes
// (no 0/O, 1/l/I), about 80 bits of randomness.
func randomPassword() (string, error) {
	const alphabet = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	out := make([]byte, 16)
	for i := range out {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		out[i] = alphabet[n.Int64()]
	}
	return string(out), nil
}
