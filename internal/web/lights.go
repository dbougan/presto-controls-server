package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"presto-controls-server/internal/api"
	"presto-controls-server/internal/lights"
	"presto-shared/wire"
)

// lightsForm is the Lights tab of a phone.
type lightsForm struct {
	Address    string // Home Assistant; "" until connected
	Rooms      []lights.Room
	Scripts    []lights.Room
	Script     string
	RoomsError string
	Room       string
	Text       string          // the presets as text, the form's only field for them
	Presets    []lights.Preset // the same, for the list
	Broken     bool            // what was typed can't be read: only the text is shown
	Typed      bool            // not saved yet
	Words      string          // the color words presets can use
}

func (s *Server) lightsForm(r *http.Request, id string, typed bool) (*lightsForm, error) {
	l := s.Ops.Srv.Lights
	if l == nil {
		return nil, nil
	}
	f := &lightsForm{}
	var err error
	if f.Address, err = l.Address(r.Context()); err != nil {
		return nil, err
	}
	d, err := l.DeviceSettings(r.Context(), id)
	if err != nil {
		return nil, err
	}
	f.Script, f.Room, f.Presets, f.Text = d.Script, d.Room, d.Presets, lights.FormatPresets(d.Presets)
	if typed && r.PostForm.Has("presets") {
		f.Typed = true
		f.Script, f.Room, f.Text = r.PostForm.Get("adaptive"), r.PostForm.Get("room"), r.PostForm.Get("presets")
		f.Presets, err = lights.ParsePresets(f.Text)
		f.Broken = err != nil
		if err == nil && len(f.Presets) == 0 {
			f.Presets = lights.DefaultPresets
		}
	}
	var words []string
	for _, c := range lights.Swatches {
		words = append(words, c.Name)
	}
	f.Words = strings.Join(words, ", ")
	if f.Address != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if f.Rooms, f.Scripts, err = l.Choices(ctx); err != nil {
			f.RoomsError = err.Error()
		}
	}
	return f, nil
}

// lightsNow is the line on a phone's Overview tab: what Home Assistant says
// about its room at this moment.
type lightsNow struct {
	Set   bool
	Text  string
	Error string
}

func (s *Server) lightsNow(r *http.Request, id string) *lightsNow {
	l := s.Ops.Srv.Lights
	if l == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	st, err := l.State(ctx, id)
	switch {
	case errors.Is(err, lights.ErrNotSet):
		return &lightsNow{}
	case err != nil:
		return &lightsNow{Set: true, Error: err.Error()}
	case !st.On:
		return &lightsNow{Set: true, Text: st.Room + " · Off"}
	}
	t := fmt.Sprintf("%s · On at %d%%", st.Room, st.Brightness)
	if st.Kelvin != 0 {
		t += fmt.Sprintf(" · %d K", st.Kelvin)
	} else if st.Color != "" {
		t += " · " + st.Color
	}
	return &lightsNow{Set: true, Text: t}
}

// connectionPage is the form for Home Assistant's address and token, which all
// phones share. device is where it was opened, and where it goes back to.
func (s *Server) connectionPage(w http.ResponseWriter, r *http.Request, who, problem string) {
	l := s.Ops.Srv.Lights
	if l == nil {
		http.NotFound(w, r)
		return
	}
	stored, err := l.Address(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	data := struct {
		Stored  bool
		Address string
		Device  string
		Back    string
	}{stored != "", stored, r.FormValue("device"), "/server"}
	if data.Device != "" {
		data.Back = "/device/" + url.PathEscape(data.Device) + "/settings?tab=lights"
	}
	if problem != "" { // what was typed comes back, but never the token
		data.Address = r.PostFormValue("address")
	}
	s.render(w, "connection", page{Title: "Home Assistant connection", Nav: "server", Form: true, Who: who, Error: problem, Data: data})
}

func (s *Server) lightsConnection(w http.ResponseWriter, r *http.Request, who string) {
	if s.Ops.Srv.Lights == nil {
		http.NotFound(w, r)
		return
	}
	to := "/server"
	if dev := r.PostFormValue("device"); dev != "" {
		to = "/device/" + url.PathEscape(dev) + "/settings?tab=lights"
	}
	if err := s.Ops.Srv.Lights.SetConnection(r.Context(), who, r.PostFormValue("address"), r.PostFormValue("token")); err != nil {
		s.connectionPage(w, r, who, sentence(err))
		return
	}
	done(w, r, to, "Connected to Home Assistant.", nil)
}

// serverPage is what all phones share. Whether Home Assistant is connected is
// asked there, not guessed from its address.
func (s *Server) serverPage(w http.ResponseWriter, r *http.Request, who string) {
	var data struct {
		Lights           bool
		Address, Problem string
		Storage          api.Storage
		Online, Waiting  int
	}
	ds, _, err := s.phones(r)
	if err != nil {
		s.internal(w, err)
		return
	}
	data.Online = online(ds)
	rs, err := s.Ops.Srv.Store.ListEnrollRequests(r.Context(), wire.EnrollPending)
	if err != nil {
		s.internal(w, err)
		return
	}
	data.Waiting = len(rs)
	if data.Storage, err = s.Ops.Srv.StorageInfo(); err != nil {
		s.internal(w, err)
		return
	}
	if l := s.Ops.Srv.Lights; l != nil {
		data.Lights = true
		if data.Address, err = l.Address(r.Context()); err != nil {
			s.internal(w, err)
			return
		}
		if data.Address != "" {
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			if _, _, err := l.Choices(ctx); err != nil {
				data.Problem = err.Error()
			}
		}
	}
	f := outcome(w, r)
	s.render(w, "server", page{Title: "Server", Nav: "server", Who: who, Storage: &data.Storage, Notice: f.Notice, Error: f.Problem, Data: data})
}
