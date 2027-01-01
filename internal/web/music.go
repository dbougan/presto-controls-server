package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"presto-controls-server/internal/ops"
	"presto-shared/wire"
)

// musicCSP lets the two sign-in pages also reach Spotify's token address. No
// other page may connect to anything.
const musicCSP = pageCSP + "; connect-src 'self' https://accounts.spotify.com"

// SignInLasts is how long Spotify accepts a sign-in.
const signInLasts = 180 * 24 * time.Hour

type musicState struct {
	SignedIn bool
	Stored   bool // the phone holds a sign-in, even if it is no longer good
	Until    time.Time
	Soon     bool // expires within 30 days
	Last     *musicStart
	Failure  *musicStart // the last start that didn't work, if that isn't Last
}

// musicStart is how one start of the music went, as told by the phone.
type musicStart struct {
	At      time.Time `json:"at"`
	Result  string    `json:"result"` // playing, failed, cancelled
	Step    string    `json:"step"`
	AfterMS int64     `json:"after_ms"`
	Why     string    `json:"why"`
	Trouble string    `json:"trouble"` // the last error on the way, not always the cause
}

// Text is the start in one or two sentences.
func (m musicStart) Text() string {
	at := m.At.Local()
	when := at.Format("3:04 pm")
	if at.Format(time.DateOnly) != time.Now().Format(time.DateOnly) {
		when = at.Format("3:04 pm on Mon, Jan 2, 2006")
	}
	after := fmt.Sprintf(" at %s, after %.1f s", when, float64(m.AfterMS)/1000)
	t := "Playback started successfully" + after
	if m.Result != "playing" {
		t = "Playback " + m.Result + after + ", at the step “" + m.Step + "”"
	}
	if m.Why != "" {
		t += ". " + m.Why
	}
	if m.Trouble != "" && !strings.Contains(m.Why, m.Trouble) {
		t += ". Last error seen: " + m.Trouble
	}
	return strings.TrimSuffix(t, ".") + "."
}

// music reads what the phone says about its Spotify sign-in; nil if nothing.
func (d device) Music() *musicState {
	if d.Status == nil {
		return nil
	}
	var v struct {
		SignedIn   bool      `json:"signed_in"`
		SignedInAt time.Time `json:"signed_in_at"`

		LastStart   *musicStart `json:"last_start"`
		LastFailure *musicStart `json:"last_failure"`
	}
	if len(d.Status.Music) == 0 || json.Unmarshal(d.Status.Music, &v) != nil {
		return nil
	}
	m := &musicState{SignedIn: v.SignedIn, Stored: v.SignedIn || !v.SignedInAt.IsZero(), Until: v.SignedInAt.Add(signInLasts), Last: v.LastStart}
	if f := v.LastFailure; f != nil && (v.LastStart == nil || !f.At.Equal(v.LastStart.At)) {
		m.Failure = f
	}
	m.SignedIn = m.SignedIn && time.Now().Before(m.Until)
	m.Soon = m.SignedIn && time.Until(m.Until) < 30*24*time.Hour
	return m
}

// UnlockBlocked is true if the phone says its bootloader can't be unlocked
// : then it must not be locked, and can't be rescued if it is.
func (d device) UnlockBlocked() bool {
	return d.Status != nil && d.Status.Security.OEMUnlockAllowed != nil && !*d.Status.Security.OEMUnlockAllowed
}

// musicData is what the two sign-in pages get; Device is "" on the way back.
type musicData struct {
	Device, ClientID string
	Online           bool
	Music            *musicState
}

func (s *Server) musicPage(w http.ResponseWriter, r *http.Request, who string) {
	d, ok := s.phone(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Security-Policy", musicCSP)
	s.render(w, "spotify", page{Title: "Spotify on " + d.Name, Nav: "devices", Form: true, Who: who,
		Data: musicData{d.ID, s.SpotifyClientID, d.Online, d.Music()}})
}

// musicCallback is where Spotify sends the browser back to. It needs no
// session: the cookie isn't sent on the way back from another site, and the
// page holds nothing. The POST that follows does need one.
func (s *Server) musicCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", musicCSP)
	s.render(w, "spotify", page{Title: "Spotify", Form: true, Data: musicData{ClientID: s.SpotifyClientID}})
}

func (s *Server) musicSignIn(w http.ResponseWriter, r *http.Request, who string) {
	id := r.PathValue("id")
	if i, err := s.Ops.Srv.Store.GetIdentity(r.Context(), id); err != nil || i.Kind != wire.KindDevice {
		http.NotFound(w, r)
		return
	}
	var b ops.SignIn
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.ClientID == "" || b.RefreshToken == "" {
		http.Error(w, "Bad request.", http.StatusBadRequest)
		return
	}
	b.SignedInAt = time.Now().UTC().Truncate(time.Second)
	msg, err := s.Ops.MusicSignIn(r.Context(), who, id, b)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(msg))
}
