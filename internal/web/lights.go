package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"presto-controls-server/internal/lights"
)

// lightsForm is the Lights part of a phone's Settings tab.
type lightsForm struct {
	Address    string // Home Assistant; "" until connected
	Rooms      []lights.Room
	Scripts    []lights.Room
	Script     string
	RoomsError string
	Room       string
	Presets    string
	Colors     string // the color words presets can use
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
	f.Script, f.Room, f.Presets = d.Script, d.Room, lights.FormatPresets(d.Presets)
	if typed && r.PostForm.Has("presets") {
		f.Script, f.Room, f.Presets = r.PostForm.Get("adaptive"), r.PostForm.Get("room"), r.PostForm.Get("presets")
	}
	var words []string
	for _, c := range lights.Swatches {
		words = append(words, c.Name)
	}
	f.Colors = strings.Join(words, ", ")
	if f.Address != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if f.Rooms, f.Scripts, err = l.Choices(ctx); err != nil {
			f.RoomsError = err.Error()
		}
	}
	return f, nil
}

// lightsNow is the line on a phone's Overview tab.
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
		return &lightsNow{Set: true, Text: st.Room + ": off"}
	}
	t := fmt.Sprintf("%s: on, %d%%", st.Room, st.Brightness)
	if st.Kelvin != 0 {
		t += fmt.Sprintf(", white %d K", st.Kelvin)
	} else if st.Color != "" {
		t += ", color " + st.Color
	}
	return &lightsNow{Set: true, Text: t}
}

func (s *Server) lightsConnection(w http.ResponseWriter, r *http.Request, who string) {
	if s.Ops.Srv.Lights == nil {
		http.NotFound(w, r)
		return
	}
	to := "/"
	if dev := r.PostFormValue("device"); dev != "" {
		to = "/device/" + url.PathEscape(dev) + "/settings#lights"
	}
	err := s.Ops.Srv.Lights.SetConnection(r.Context(), who, r.PostFormValue("address"), r.PostFormValue("token"))
	done(w, r, to, "Connected to Home Assistant.", err)
}
