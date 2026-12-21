package main

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Everyone who can sign in to the panel has full control, including over the
// other users. There are no roles.

var (
	ErrLastUser  = errors.New("the last user cannot be removed")
	ErrUserTaken = errors.New("that username is taken")
)

// User is one account that can sign in to the panel.
type User struct {
	ID        int64
	Username  string
	CreatedAt int64
	Sessions  int // sessions that have not expired
}

// bcrypt reads at most 72 bytes of a password and refuses longer ones.
const maxPasswordBytes = 72

// checkPassword returns the translation key of what is wrong with a new
// password and its repetition, or "" when it will do.
func checkPassword(pass, again string) string {
	switch {
	case len(pass) < 10:
		return "err.password_short"
	case len(pass) > maxPasswordBytes:
		return "err.password_long"
	case pass != again:
		return "err.password_match"
	}
	return ""
}

func hashPassword(pass string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	return string(h), err
}

// ---- store

func (s *Store) Users() ([]User, error) {
	rows, err := s.db.Query(`SELECT u.id, u.username, u.created_at,
		(SELECT COUNT(*) FROM sessions s WHERE s.user_id=u.id AND s.expires_at>?)
		FROM users u ORDER BY u.username COLLATE NOCASE`, now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.CreatedAt, &u.Sessions); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// AddUser creates an account; a name already in use, in any letter case, is refused.
func (s *Store) AddUser(username, hash string) error {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE username=? COLLATE NOCASE`, username).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrUserTaken
	}
	return s.CreateUser(username, hash)
}

// UserNameByID returns ErrNotFound for an id that does not exist.
func (s *Store) UserNameByID(id int64) (string, error) {
	var name string
	err := s.db.QueryRow(`SELECT username FROM users WHERE id=?`, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return name, err
}

// SetPassword replaces a password and signs the user out everywhere except in
// the session whose token hash is keepToken (empty keeps none).
func (s *Store) SetPassword(id int64, hash, keepToken string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE users SET pass_hash=? WHERE id=?`, hash, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id=? AND token_hash<>?`, id, keepToken); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteUser removes an account and its sessions, unless it is the only one.
func (s *Store) DeleteUser(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM users WHERE id=? AND (SELECT COUNT(*) FROM users)>1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var exists int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE id=?`, id).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			return ErrLastUser
		}
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- panel

type usersPage struct {
	Users []User
	Me    int64
}

func (a *App) handleUsers(w http.ResponseWriter, r *http.Request, v View) {
	us, err := a.store.Users()
	if err != nil {
		a.fail(w, err)
		return
	}
	me, _, _ := a.store.UserByName(v.User)
	v.Active, v.D = "users", usersPage{Users: us, Me: me}
	a.render(w, r, "users", v)
}

func (a *App) handleUserAdd(w http.ResponseWriter, r *http.Request, v View) {
	name := strings.TrimSpace(r.FormValue("username"))
	if !usernameRE.MatchString(name) {
		back(w, r, "/users", "err", "username")
		return
	}
	pass := r.FormValue("password")
	if e := checkPassword(pass, r.FormValue("password2")); e != "" {
		back(w, r, "/users", "err", strings.TrimPrefix(e, "err."))
		return
	}
	hash, err := hashPassword(pass)
	if err == nil {
		err = a.store.AddUser(name, hash)
	}
	switch {
	case errors.Is(err, ErrUserTaken):
		back(w, r, "/users", "err", "user_taken")
	case err != nil:
		a.fail(w, err)
	default:
		log.Printf("user %q added by %q from %s", name, v.User, clientIP(r))
		back(w, r, "/users", "ok", "user_added")
	}
}

// handleUserPassword lets a signed-in user set another user's password, for
// when that person has forgotten it. It signs the other user out everywhere.
func (a *App) handleUserPassword(w http.ResponseWriter, r *http.Request, v View) {
	id := pathID(r)
	name, err := a.store.UserNameByID(id)
	if errors.Is(err, ErrNotFound) {
		back(w, r, "/users", "err", "user_missing")
		return
	} else if err != nil {
		a.fail(w, err)
		return
	}
	if name == v.User { // one's own password asks for the old one, on its own page
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	}
	pass := r.FormValue("password")
	if e := checkPassword(pass, r.FormValue("password2")); e != "" {
		back(w, r, "/users", "err", strings.TrimPrefix(e, "err."))
		return
	}
	hash, err := hashPassword(pass)
	if err == nil {
		err = a.store.SetPassword(id, hash, "")
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	log.Printf("password of %q set by %q from %s", name, v.User, clientIP(r))
	back(w, r, "/users", "ok", "password_reset")
}

func (a *App) handleUserDelete(w http.ResponseWriter, r *http.Request, v View) {
	id := pathID(r)
	name, err := a.store.UserNameByID(id)
	if errors.Is(err, ErrNotFound) {
		back(w, r, "/users", "err", "user_missing")
		return
	} else if err != nil {
		a.fail(w, err)
		return
	}
	if name == v.User {
		back(w, r, "/users", "err", "self_delete")
		return
	}
	switch err := a.store.DeleteUser(id); {
	case errors.Is(err, ErrLastUser):
		back(w, r, "/users", "err", "last_user")
	case err != nil:
		a.fail(w, err)
	default:
		log.Printf("user %q removed by %q from %s", name, v.User, clientIP(r))
		back(w, r, "/users", "ok", "user_removed")
	}
}

func (a *App) handleAccount(w http.ResponseWriter, r *http.Request, v View) {
	v.Active = "account"
	if r.Method != http.MethodPost {
		a.render(w, r, "account", v)
		return
	}
	id, hash, err := a.store.UserByName(v.User)
	if err != nil {
		a.fail(w, err)
		return
	}
	key := "pw:" + v.User // wrong guesses of the old password count like failed sign-ins
	switch {
	case a.count(a.logins, key, 15*time.Minute) >= 10:
		v.Err = "err.too_many_logins"
	case bcrypt.CompareHashAndPassword([]byte(hash), []byte(r.FormValue("current"))) != nil:
		a.allow(a.logins, key, 1000, 15*time.Minute)
		v.Err = "err.password_current"
	default:
		pass := r.FormValue("password")
		if e := checkPassword(pass, r.FormValue("password2")); e != "" {
			v.Err = e
			break
		}
		if subtle.ConstantTimeCompare([]byte(pass), []byte(r.FormValue("current"))) == 1 {
			v.Err = "err.password_same"
			break
		}
		newHash, err := hashPassword(pass)
		if err == nil {
			var keep string
			if c, e := r.Cookie(sessionCookie); e == nil {
				keep = hashToken(c.Value)
			}
			err = a.store.SetPassword(id, newHash, keep)
		}
		if err != nil {
			a.fail(w, err)
			return
		}
		log.Printf("user %q changed their password from %s", v.User, clientIP(r))
		back(w, r, "/account", "ok", "password_changed")
		return
	}
	a.render(w, r, "account", v)
}
