// Package web is the admins' page: phones and their status, approval,
// settings, lights, music, updates and the change log. Plain HTML without
// JavaScript, except for the Spotify sign-in.
package web

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"presto-controls-server/internal/api"
	"presto-controls-server/internal/favorites"
	"presto-controls-server/internal/ops"
	"presto-controls-server/internal/store"
	"presto-shared/login"
	"presto-shared/wire"
)

//go:embed pages.html style.css music.js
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
	Refresh                   int // reload every so many seconds
	Data                      any
}

type device struct {
	store.Identity
	Online  bool
	State   store.DeviceState
	Status  *api.Status
	Version string
}

// Handler returns the page's routes. Everything but /login needs a session.
func (s *Server) Handler() http.Handler {
	s.tmpl = template.Must(template.New("").Funcs(template.FuncMap{
		"gb":   func(b int64) string { return fmt.Sprintf("%.1f GB", float64(b)/1e9) },
		"when": func(t time.Time) string { return t.Local().Format("Mon 2 Jan 15:04:05") },
		"ago": func(t *time.Time) string {
			if t == nil {
				return "never"
			}
			return time.Since(*t).Round(time.Second).String() + " ago"
		},
		"id":  wire.FormatID,
		"add": func(a, b int) int { return a + b },
		"heat": func(n int) string {
			return []string{"normal", "light", "moderate", "severe", "critical", "emergency", "shutdown"}[min(max(n, 0), 6)]
		},
	}).ParseFS(files, "pages.html"))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) { s.render(w, "login", page{Title: "Log in"}) })
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("GET /style.css", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, files, "style.css") })
	mux.HandleFunc("GET /{$}", s.admin(s.home))
	mux.HandleFunc("GET /device/{id}", s.admin(s.device))
	mux.HandleFunc("GET /device/{id}/settings", s.admin(func(w http.ResponseWriter, r *http.Request, who string) {
		notice, problem := outcome(w, r)
		s.settings(w, r, who, notice, problem)
	}))
	mux.HandleFunc("GET /device/{id}/music", s.admin(s.musicPage))
	mux.HandleFunc("POST /device/{id}/music", s.admin(s.musicSignIn))
	mux.HandleFunc("GET /music/callback", s.musicCallback)
	mux.HandleFunc("GET /music.js", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, files, "music.js") })
	mux.HandleFunc("POST /device/{id}/{action}", s.admin(s.deviceAction))
	mux.HandleFunc("POST /enroll/{request}/{action}", s.admin(s.enroll))
	mux.HandleFunc("POST /lights/connection", s.admin(s.lightsConnection))
	mux.HandleFunc("GET /updates", s.admin(func(w http.ResponseWriter, r *http.Request, who string) {
		notice, problem := outcome(w, r)
		s.updates(w, r, who, notice, problem)
	}))
	mux.HandleFunc("POST /updates", s.admin(s.uploadUpdate))
	mux.HandleFunc("POST /updates/{id}/{action}", s.admin(s.updateAction))
	mux.HandleFunc("GET /log", s.admin(s.changeLog))
	mux.HandleFunc("GET /account", s.admin(func(w http.ResponseWriter, r *http.Request, who string) {
		s.render(w, "account", page{Title: "Account", Who: who})
	}))
	mux.HandleFunc("POST /account", s.admin(s.changePassword))
	mux.HandleFunc("POST /logout", s.admin(s.logout))
	// Addresses of buttons, opened as a page: an old tab, or a reload.
	mux.HandleFunc("GET /device/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/device/"+url.PathEscape(r.PathValue("id")), http.StatusSeeOther)
	})
	mux.Handle("GET /enroll/{request}/{action}", http.RedirectHandler("/", http.StatusSeeOther))
	mux.Handle("GET /updates/{id}/{action}", http.RedirectHandler("/updates", http.StatusSeeOther))
	mux.Handle("GET /logout", http.RedirectHandler("/", http.StatusSeeOther))

	// Refuses POSTs coming from other sites, on top of the SameSite cookie.
	csrf := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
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
	return d, nil
}

func (s *Server) home(w http.ResponseWriter, r *http.Request, who string) {
	ctx, st := r.Context(), s.Ops.Srv.Store
	ids, err := st.ListIdentities(ctx, wire.KindDevice)
	if err != nil {
		s.internal(w, err)
		return
	}
	var data struct {
		Devices  []device
		Requests []store.EnrollRequest
		Alerts   []store.Alert
		Names    map[string]string
		Storage  api.Storage
	}
	data.Names = map[string]string{"server": "Server"}
	for _, id := range ids {
		data.Names[id.ID] = id.Name
		if id.Revoked {
			continue
		}
		d, err := s.load(r, id)
		if err != nil {
			s.internal(w, err)
			return
		}
		data.Devices = append(data.Devices, d)
	}
	if data.Requests, err = st.ListEnrollRequests(ctx, wire.EnrollPending); err != nil {
		s.internal(w, err)
		return
	}
	if data.Alerts, err = st.RecentAlerts(ctx, true, 50); err != nil {
		s.internal(w, err)
		return
	}
	if data.Storage, err = s.Ops.Srv.StorageInfo(); err != nil {
		s.internal(w, err)
		return
	}
	notice, problem := outcome(w, r)
	s.render(w, "home", page{Title: "Devices", Who: who, Refresh: 15, Notice: notice, Error: problem, Data: data})
}

// settings is the page for what changes rarely. After a problem it shows what was typed.
func (s *Server) settings(w http.ResponseWriter, r *http.Request, who, notice, problem string) {
	id, err := s.Ops.Srv.Store.GetIdentity(r.Context(), r.PathValue("id"))
	if err != nil || id.Kind != wire.KindDevice {
		http.NotFound(w, r)
		return
	}
	var data struct {
		Device    device
		HomeTitle string
		MaxTitle  int
		Favorites []favorites.Playlist
		MaxName   int
		Full      bool
		NewName   string // what was typed, after a problem
		NewLink   string
		Lights    *lightsForm
	}
	if data.Device, err = s.load(r, id); err != nil {
		s.internal(w, err)
		return
	}
	data.HomeTitle, data.MaxTitle = ops.HomeTitle(data.Device.State.SettingsJSON), ops.MaxTitle
	if problem != "" && r.PostForm.Has("home_title") {
		data.HomeTitle = r.PostForm.Get("home_title")
	}
	data.Favorites = ops.Favorites(data.Device.State.SettingsJSON)
	data.MaxName, data.Full = favorites.MaxName, len(data.Favorites) >= favorites.Max
	if problem != "" && r.PostForm.Get("do") == "add" {
		data.NewName, data.NewLink = r.PostForm.Get("name"), r.PostForm.Get("link")
	}
	if data.Lights, err = s.lightsForm(r, id.ID, problem != ""); err != nil {
		s.internal(w, err)
		return
	}
	s.render(w, "settings", page{Title: id.Name, Who: who, Notice: notice, Error: problem, Data: data})
}

func (s *Server) device(w http.ResponseWriter, r *http.Request, who string) {
	id, err := s.Ops.Srv.Store.GetIdentity(r.Context(), r.PathValue("id"))
	if err != nil || id.Kind != wire.KindDevice {
		http.NotFound(w, r)
		return
	}
	var data struct {
		Device device
		Events []event
		Lights *lightsNow
	}
	if data.Device, err = s.load(r, id); err != nil {
		s.internal(w, err)
		return
	}
	events, err := s.Ops.Srv.Store.RecentEvents(r.Context(), id.ID, 20)
	if err != nil {
		s.internal(w, err)
		return
	}
	for _, e := range events {
		data.Events = append(data.Events, describe(e))
	}
	data.Lights = s.lightsNow(r, id.ID)
	notice, problem := outcome(w, r)
	s.render(w, "device", page{Title: id.Name, Who: who, Notice: notice, Error: problem, Data: data})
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
	switch r.PathValue("action") {
	case "settings":
		if msg, err = s.Ops.SetHomeTitle(ctx, who, id, r.PostFormValue("home_title")); err != nil {
			s.settings(w, r, who, "", err.Error()) // not lost: the page comes back with what was typed
			return
		}
		to += "/settings"
	case "favorites":
		c := favorites.Command{Do: r.PostFormValue("do"), URI: r.PostFormValue("uri"), Name: r.PostFormValue("name")}
		switch c.Do {
		case "add":
			c.URI, err = favorites.ParseLink(r.PostFormValue("link"))
		case "up":
			c.Do, c.By = "move", -1
		case "down":
			c.Do, c.By = "move", 1
		}
		if err == nil {
			msg, err = s.Ops.Favorite(ctx, who, id, c)
		}
		if err != nil {
			s.settings(w, r, who, "", err.Error())
			return
		}
		to += "/settings#favorites"
	case "lights":
		if s.Ops.Srv.Lights == nil {
			http.NotFound(w, r)
			return
		}
		if err = s.Ops.Srv.Lights.SetDevice(ctx, who, id, r.PostFormValue("room"), r.PostFormValue("presets"), r.PostFormValue("adaptive")); err != nil {
			s.settings(w, r, who, "", err.Error())
			return
		}
		to, msg = to+"/settings#lights", "Lights saved. The phone uses them on its next refresh."
	case "music-signout":
		msg, err = s.Ops.MusicSignOut(ctx, who, id)
	case "rename":
		msg, err = "Renamed.", s.Ops.Rename(ctx, who, id, r.PostFormValue("name"))
		to += "/settings"
	case "revoke":
		to += "/settings"
		if r.PostFormValue("confirm") != "yes" {
			err = fmt.Errorf("tick the box to confirm")
		} else if err = s.Ops.Revoke(ctx, who, id); err == nil {
			to, msg = "/", "Removed."
		}
	default:
		http.NotFound(w, r)
		return
	}
	done(w, r, to, msg, err)
}

func (s *Server) enroll(w http.ResponseWriter, r *http.Request, who string) {
	var err error
	switch r.PathValue("action") {
	case "approve":
		err = s.Ops.Approve(r.Context(), who, r.PathValue("request"), r.PostFormValue("name"))
	case "reject":
		err = s.Ops.Reject(r.Context(), who, r.PathValue("request"))
	default:
		http.NotFound(w, r)
		return
	}
	done(w, r, "/", "", err)
}

func (s *Server) changeLog(w http.ResponseWriter, r *http.Request, who string) {
	es, err := s.Ops.Srv.Store.RecentAudit(r.Context(), 200)
	if err != nil {
		s.internal(w, err)
		return
	}
	s.render(w, "log", page{Title: "Change log", Who: who, Data: es})
}
