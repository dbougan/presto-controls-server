// Package web is the admins' page: phones and their status, approval,
// settings, lights, music, updates and the change log. Everything works as
// plain HTML with forms; the small scripts add the light or dark theme and the
// editor for light presets. Only the Spotify sign-in needs its script.
package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"presto-controls-server/internal/api"
	"presto-controls-server/internal/ops"
	"presto-controls-server/internal/store"
	"presto-shared/login"
	"presto-shared/wire"
)

//go:embed pages style.css *.js fonts icons
var files embed.FS

// Server serves the admin page.
type Server struct {
	Ops ops.Ops
	Log *slog.Logger
	// SpotifyClientID is the Spotify app that phones sign in through; "" for none.
	SpotifyClientID string

	fails login.Failures
	tmpl  *template.Template
}

// page is what every template gets.
type page struct {
	Title, Who, Notice, Error string
	Nav                       string       // the part of the menu it belongs to
	Form                      bool         // a page for one task, which shows an error beside its buttons
	Refresh                   int          // reload every so many seconds
	Storage                   *api.Storage // for the menu
	Data                      any
}

type device struct {
	store.Identity
	Online  bool
	State   store.DeviceState
	Status  *api.Status
	Version string
	Title   string // on the phone's home page
	Scene   string // its picture
}

// pageCSP lets a page load only what this server has: no inline styles or
// scripts, and no connections (see musicCSP).
const pageCSP = "default-src 'none'; style-src 'self'; script-src 'self'; font-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// Handler returns the page's routes. Everything but /login needs a session.
func (s *Server) Handler() http.Handler {
	s.tmpl = template.Must(template.New("").Funcs(funcs()).ParseFS(files, "pages/*.html"))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, "login", page{Title: "Sign in to Presto", Form: true})
	})
	mux.HandleFunc("POST /login", s.login)
	for _, f := range []string{"style.css", "theme.js", "lights.js", "page.js", "music.js", "fonts/Inter_400Regular.ttf", "fonts/Inter_700Bold.ttf"} {
		mux.HandleFunc("GET /"+f, asset(f))
	}
	mux.HandleFunc("GET /{$}", s.admin(s.home))
	mux.HandleFunc("GET /device/{id}", s.admin(s.overview))
	mux.HandleFunc("GET /device/{id}/settings", s.admin(func(w http.ResponseWriter, r *http.Request, who string) {
		s.settings(w, r, who, r.URL.Query().Get("tab"), outcome(w, r))
	}))
	mux.HandleFunc("GET /device/{id}/offline", s.admin(s.offlinePage))
	mux.HandleFunc("GET /device/{id}/playlist", s.admin(func(w http.ResponseWriter, r *http.Request, who string) {
		s.playlistPage(w, r, who, "")
	}))
	mux.HandleFunc("GET /device/{id}/revoke", s.admin(func(w http.ResponseWriter, r *http.Request, who string) {
		s.confirmPage(w, r, who, "remove", "Remove %s?", "")
	}))
	mux.HandleFunc("GET /device/{id}/music", s.admin(s.musicPage))
	mux.HandleFunc("GET /device/{id}/music-signout", s.admin(func(w http.ResponseWriter, r *http.Request, who string) {
		s.confirmPage(w, r, who, "signout", "Sign %s out of Spotify?", "")
	}))
	mux.HandleFunc("POST /device/{id}/music", s.admin(s.musicSignIn))
	mux.HandleFunc("GET /music/callback", s.musicCallback)
	mux.HandleFunc("POST /device/{id}/{action}", s.admin(s.deviceAction))
	mux.HandleFunc("GET /enroll", s.admin(s.enrollList))
	for _, p := range []string{"GET /enroll/{request}", "GET /enroll/{request}/{action}"} {
		mux.HandleFunc(p, s.admin(func(w http.ResponseWriter, r *http.Request, who string) { s.enrollPage(w, r, who, "") }))
	}
	mux.HandleFunc("POST /enroll/{request}/{action}", s.admin(s.enroll))
	mux.HandleFunc("GET /server", s.admin(s.serverPage))
	mux.HandleFunc("GET /lights/connection", s.admin(func(w http.ResponseWriter, r *http.Request, who string) {
		s.connectionPage(w, r, who, "")
	}))
	mux.HandleFunc("POST /lights/connection", s.admin(s.lightsConnection))
	mux.HandleFunc("GET /updates", s.admin(s.updates))
	mux.HandleFunc("GET /updates/upload", s.admin(func(w http.ResponseWriter, _ *http.Request, who string) { s.uploadPage(w, who, "") }))
	mux.HandleFunc("POST /updates", s.admin(s.uploadUpdate))
	mux.HandleFunc("GET /updates/{id}/{action}", s.admin(s.updatePage))
	mux.HandleFunc("POST /updates/{id}/{action}", s.admin(s.updateAction))
	mux.HandleFunc("GET /log", s.admin(s.changeLog))
	mux.HandleFunc("GET /account", s.admin(func(w http.ResponseWriter, r *http.Request, who string) {
		s.render(w, "account", page{Title: "Account", Who: who})
	}))
	mux.HandleFunc("GET /account/password", s.admin(func(w http.ResponseWriter, r *http.Request, who string) {
		s.render(w, "password", page{Title: "Change password", Form: true, Who: who})
	}))
	mux.HandleFunc("POST /account", s.admin(s.changePassword))
	mux.HandleFunc("POST /logout", s.admin(s.logout))
	// Addresses of buttons, opened as a page: an old tab, or a reload.
	mux.HandleFunc("GET /device/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/device/"+url.PathEscape(r.PathValue("id")), http.StatusSeeOther)
	})
	mux.Handle("GET /logout", http.RedirectHandler("/", http.StatusSeeOther))

	// Refuses POSTs coming from other sites, on top of the SameSite cookie.
	csrf := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", pageCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		limit := int64(64 << 10)
		if r.Method == http.MethodPost && r.URL.Path == "/updates" {
			limit = ops.MaxUpdate + 1<<20 // read only after the login check
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		csrf.Handler(mux).ServeHTTP(w, r)
	})
}

// asset serves one of our own files. The browser keeps it, but asks each time
// whether it is still the same, so a new server version shows at once.
func asset(name string) http.HandlerFunc {
	b, err := files.ReadFile(name)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(b)
	tag := `"` + hex.EncodeToString(sum[:8]) + `"`
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", tag)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
	}
}

func (s *Server) admin(h func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(cookieName); err == nil {
			if who, err := s.Ops.Srv.Store.SessionAdmin(r.Context(), login.TokenHash(c.Value)); err == nil {
				h(w, r, who)
				return
			}
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	}
}

func (s *Server) render(w http.ResponseWriter, name string, p page) {
	s.renderStatus(w, http.StatusOK, name, p)
}

func (s *Server) renderStatus(w http.ResponseWriter, code int, name string, p page) {
	if p.Who != "" && p.Storage == nil {
		if st, err := s.Ops.Srv.StorageInfo(); err == nil {
			p.Storage = &st
		}
	}
	var b bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&b, name, p); err != nil {
		s.internal(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = b.WriteTo(w)
}

func (s *Server) internal(w http.ResponseWriter, err error) {
	s.Log.Error("web", "err", err)
	http.Error(w, "Something went wrong; see the server log.", http.StatusInternalServerError)
}

func (s *Server) load(r *http.Request, id store.Identity) (device, error) {
	d := device{Identity: id, Online: s.Ops.Srv.Hub.Online(id.ID)}
	var err error
	if d.State, err = s.Ops.Srv.Store.GetDeviceState(r.Context(), id.ID); err != nil {
		return d, err
	}
	var st api.Status
	if d.State.StatusJSON != "" && json.Unmarshal([]byte(d.State.StatusJSON), &st) == nil {
		d.Status = &st
		d.Version = st.Versions.OS
	}
	d.Title = ops.HomeTitle(d.State.SettingsJSON)
	labels := []string{d.Name, d.Title}
	if l := s.Ops.Srv.Lights; l != nil {
		if ls, err := l.DeviceSettings(r.Context(), id.ID); err == nil {
			labels = append(labels, ls.Room)
		}
	}
	d.Scene = sceneOf(labels...)
	return d, nil
}

// phone loads the phone with this ID (without one: the address's), or answers
// that there is none.
func (s *Server) phone(w http.ResponseWriter, r *http.Request, ids ...string) (device, bool) {
	want := r.PathValue("id")
	if len(ids) > 0 {
		want = ids[0]
	}
	id, err := s.Ops.Srv.Store.GetIdentity(r.Context(), want)
	if err != nil || id.Kind != wire.KindDevice {
		http.NotFound(w, r)
		return device{}, false
	}
	d, err := s.load(r, id)
	if err != nil {
		s.internal(w, err)
		return d, false
	}
	return d, true
}

// phones are all that may connect. names also has the removed ones.
func (s *Server) phones(r *http.Request) (out []device, names map[string]string, err error) {
	ids, err := s.Ops.Srv.Store.ListIdentities(r.Context(), wire.KindDevice)
	if err != nil {
		return nil, nil, err
	}
	names = map[string]string{"server": "Server"}
	for _, id := range ids {
		names[id.ID] = id.Name
		if id.Revoked {
			continue
		}
		d, err := s.load(r, id)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, d)
	}
	return out, names, nil
}

func online(ds []device) (n int) {
	for _, d := range ds {
		if d.Online {
			n++
		}
	}
	return n
}

func (s *Server) home(w http.ResponseWriter, r *http.Request, who string) {
	ctx, st := r.Context(), s.Ops.Srv.Store
	var data struct {
		Devices  []device
		Online   int
		Requests []store.EnrollRequest
		Notes    []note
		Changes  []change
	}
	var names map[string]string
	var err error
	if data.Devices, names, err = s.phones(r); err != nil {
		s.internal(w, err)
		return
	}
	data.Online = online(data.Devices)
	if data.Requests, err = st.ListEnrollRequests(ctx, wire.EnrollPending); err != nil {
		s.internal(w, err)
		return
	}
	alerts, err := st.RecentAlerts(ctx, true, 50)
	if err != nil {
		s.internal(w, err)
		return
	}
	data.Notes = notes(data.Devices, alerts, names)
	if data.Changes, err = s.latest(r); err != nil {
		s.internal(w, err)
		return
	}
	storage, err := s.Ops.Srv.StorageInfo()
	if err != nil {
		s.internal(w, err)
		return
	}
	f := outcome(w, r)
	s.render(w, "home", page{Title: "Devices", Nav: "devices", Who: who, Refresh: 15, Storage: &storage, Notice: f.Notice, Error: f.Problem, Data: data})
}

// confirmPage asks before something that can't be undone. Its form posts to
// the page's own address.
func (s *Server) confirmPage(w http.ResponseWriter, r *http.Request, who, name, title, problem string) {
	if d, ok := s.phone(w, r); ok {
		s.render(w, name, page{Title: strings.Replace(title, "%s", d.Name, 1), Nav: "devices", Form: true, Who: who, Error: problem, Data: d})
	}
}

// offlinePage helps to get a phone back. It can't reach the phone either:
// "Check again" only looks whether it is back.
func (s *Server) offlinePage(w http.ResponseWriter, r *http.Request, who string) {
	d, ok := s.phone(w, r)
	if !ok {
		return
	}
	if d.Online {
		done(w, r, "/device/"+d.ID, d.Name+" is back online.", nil)
		return
	}
	all, _, err := s.phones(r)
	if err != nil {
		s.internal(w, err)
		return
	}
	p := page{Title: d.Name + " is offline", Nav: "devices", Form: true, Who: who, Data: map[string]any{"Device": d, "Others": online(all)}}
	if r.URL.Query().Has("again") {
		p.Error = "Still offline. Check the phone’s Wi-Fi connection."
	}
	s.render(w, "offline", p)
}

func (s *Server) deviceAction(w http.ResponseWriter, r *http.Request, who string) {
	ctx, id := r.Context(), r.PathValue("id")
	if i, err := s.Ops.Srv.Store.GetIdentity(ctx, id); err != nil || i.Kind != wire.KindDevice {
		http.NotFound(w, r)
		return
	}
	var msg string
	var err error
	to := "/device/" + id
	// After a problem the page comes back with what was typed.
	again := func(tab string) { s.settings(w, r, who, tab, flash{Problem: sentence(err)}) }
	switch r.PathValue("action") {
	case "settings":
		if msg, err = s.Ops.SetHomeTitle(ctx, who, id, r.PostFormValue("home_title")); err != nil {
			again("")
			return
		}
		to += "/settings"
	case "names":
		if msg, err = s.setNames(ctx, who, id, r.PostFormValue("name"), r.PostFormValue("home_title")); err != nil {
			again("")
			return
		}
		to += "/settings"
	case "favorites":
		s.favorite(w, r, who, id)
		return
	case "lights":
		if s.Ops.Srv.Lights == nil {
			http.NotFound(w, r)
			return
		}
		if err = s.Ops.Srv.Lights.SetDevice(ctx, who, id, r.PostFormValue("room"), r.PostFormValue("presets"), r.PostFormValue("adaptive")); err != nil {
			again("lights")
			return
		}
		to, msg = to+"/settings?tab=lights", "Lights saved. The phone uses them on its next refresh."
	case "music-signout":
		msg, err = s.Ops.MusicSignOut(ctx, who, id)
		to += "/settings?tab=music"
	case "rename":
		name := strings.TrimSpace(r.PostFormValue("name"))
		if err = checkName(name); err != nil {
			again("")
			return
		}
		msg, err = "Renamed.", s.Ops.Rename(ctx, who, id, name)
		to += "/settings"
	case "revoke":
		if r.PostFormValue("confirm") != "yes" {
			s.confirmPage(w, r, who, "remove", "Remove %s?", "Tick the box to confirm.")
			return
		}
		if err = s.Ops.Revoke(ctx, who, id); err == nil {
			to, msg = "/", "The phone was removed."
		}
	default:
		http.NotFound(w, r)
		return
	}
	done(w, r, to, msg, err)
}
