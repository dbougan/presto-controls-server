package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"time"

	"presto-controls-server/internal/store"
	"presto-shared/login"
)

const (
	cookieName  = "__Host-presto"
	sessionTime = 12 * time.Hour
	minPassword = 12
)

// AddAdmin creates an admin (or resets the password) with a generated
// password, which it returns. It can be changed on the Account page.
func AddAdmin(ctx context.Context, st *store.Store, name string) (string, error) {
	if !login.ValidName.MatchString(name) {
		return "", errors.New("names use letters, digits, dot, dash and underscore (at most 32)")
	}
	raw := make([]byte, 15)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	pw := base64.RawURLEncoding.EncodeToString(raw)
	h, err := login.HashPassword(pw, minPassword)
	if err != nil {
		return "", err
	}
	return pw, st.PutAdmin(ctx, name, h)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	ctx, name := r.Context(), r.PostFormValue("name")
	fail := func(msg string) {
		s.renderStatus(w, http.StatusUnauthorized, "login", page{Title: "Sign in to Presto", Form: true, Error: msg})
	}
	if !login.ValidName.MatchString(name) { // also keeps junk out of the failure table
		fail("Wrong name or password.")
		return
	}
	if s.fails.Blocked(name) {
		fail("Too many wrong passwords. Wait a minute and try again.")
		return
	}
	hash, err := s.Ops.Srv.Store.AdminHash(ctx, name)
	if err != nil {
		hash = login.DummyHash()
	}
	if !login.CheckPassword(hash, r.PostFormValue("password")) || err != nil {
		s.fails.Add(name)
		s.Log.Warn("web login failed", "remote", r.RemoteAddr)
		fail("Wrong name or password.")
		return
	}
	s.fails.Clear(name)
	if err := s.startSession(w, r, name); err != nil {
		s.internal(w, err)
		return
	}
	_ = s.Ops.Srv.Store.Audit(ctx, name, "login", "", r.RemoteAddr)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, name string) error {
	tok, hash, err := login.NewToken()
	if err != nil {
		return err
	}
	if err := s.Ops.Srv.Store.AddSession(r.Context(), hash, name, time.Now().Add(sessionTime)); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: "/", MaxAge: int(sessionTime.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	return nil
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, _ string) {
	if c, err := r.Cookie(cookieName); err == nil {
		_ = s.Ops.Srv.Store.DeleteSession(r.Context(), login.TokenHash(c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request, who string) {
	ctx, st := r.Context(), s.Ops.Srv.Store
	fail := func(msg string) {
		s.render(w, "password", page{Title: "Change password", Form: true, Who: who, Error: msg})
	}
	hash, err := st.AdminHash(ctx, who)
	if err != nil {
		s.internal(w, err)
		return
	}
	if s.fails.Blocked(who) || !login.CheckPassword(hash, r.PostFormValue("old")) {
		s.fails.Add(who)
		fail("The current password is wrong.")
		return
	}
	if r.PostFormValue("new") != r.PostFormValue("again") {
		fail("The new passwords differ.")
		return
	}
	h, err := login.HashPassword(r.PostFormValue("new"), minPassword)
	if err != nil {
		fail(err.Error())
		return
	}
	if err := st.PutAdmin(ctx, who, h); err != nil { // also ends all sessions
		s.internal(w, err)
		return
	}
	_ = st.Audit(ctx, who, "password changed", "", "")
	if err := s.startSession(w, r, who); err != nil {
		s.internal(w, err)
		return
	}
	s.render(w, "account", page{Title: "Account", Who: who, Notice: "Password changed."})
}
