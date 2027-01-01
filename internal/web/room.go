package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"presto-controls-server/internal/favorites"
	"presto-controls-server/internal/lights"
	"presto-controls-server/internal/ops"
)

// A phone's own pages: Overview, and the tabs Lights, Music and Settings.

const maxName = 60

func checkName(name string) error {
	if n := utf8.RuneCountInString(name); n < 1 || n > maxName || strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("Give the phone a name of 1 to %d letters.", maxName)
	}
	return nil
}

// setNames saves the phone's name here and the title on its home page. Both
// are checked before either is changed. They are stored one after the other,
// so if the second fails, the message says what was saved.
func (s *Server) setNames(ctx context.Context, who, id, name, title string) (string, error) {
	name, title = strings.TrimSpace(name), strings.TrimSpace(title)
	if err := checkName(name); err != nil {
		return "", err
	}
	doc, _ := json.Marshal(map[string]any{"home": map[string]string{"title": title}})
	if err := ops.Validate(string(doc)); err != nil {
		return "", err
	}
	old, err := s.Ops.Srv.Store.GetIdentity(ctx, id)
	if err != nil {
		return "", err
	}
	if old.Name != name {
		if err := s.Ops.Rename(ctx, who, id, name); err != nil {
			return "", err
		}
	}
	st, err := s.Ops.Srv.Store.GetDeviceState(ctx, id)
	if err != nil {
		return "", err
	}
	if ops.HomeTitle(st.SettingsJSON) == title {
		return "Names saved.", nil
	}
	msg, err := s.Ops.SetHomeTitle(ctx, who, id, title)
	if err != nil {
		return "", fmt.Errorf("The device name is saved. Home screen title: %w", err)
	}
	return strings.Replace(msg, "Saved.", "Names saved.", 1), nil
}

// room is what all tabs of a phone show.
type room struct {
	Device  device
	Tab     string
	Preview preview
}

func (s *Server) room(r *http.Request, d device, tab string) (room, error) {
	p := preview{Title: d.Title, Playlists: first(ops.Favorites(d.State.SettingsJSON), 3)}
	if m := d.Music(); m != nil {
		p.SignedIn = m.SignedIn
	}
	if l := s.Ops.Srv.Lights; l != nil {
		ls, err := l.DeviceSettings(r.Context(), d.ID)
		if err != nil {
			return room{}, err
		}
		p.Room, p.Presets = ls.Room != "", first(ls.Presets, 3)
	}
	return room{d, tab, p}, nil
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request, who string) {
	d, ok := s.phone(w, r)
	if !ok {
		return
	}
	var data struct {
		room
		Recent, Older []event
		Lights        *lightsNow
		Favorites     int
		Notes         []note
	}
	var err error
	if data.room, err = s.room(r, d, "overview"); err != nil {
		s.internal(w, err)
		return
	}
	events, err := s.Ops.Srv.Store.RecentEvents(r.Context(), d.ID, 20)
	if err != nil {
		s.internal(w, err)
		return
	}
	for i, e := range events {
		if i < 3 {
			data.Recent = append(data.Recent, describe(e))
		} else {
			data.Older = append(data.Older, describe(e))
		}
	}
	alerts, err := s.Ops.Srv.Store.RecentAlerts(r.Context(), true, 50)
	if err != nil {
		s.internal(w, err)
		return
	}
	for _, n := range notes([]device{d}, alerts, map[string]string{d.ID: d.Name}) {
		if n.Name != d.Name || n.To != "/device/"+d.ID {
			continue // another phone's, or the one about being offline, which every tab has
		}
		n.To = ""
		data.Notes = append(data.Notes, n)
	}
	data.Favorites = len(ops.Favorites(d.State.SettingsJSON))
	data.Lights = s.lightsNow(r, d.ID)
	f := outcome(w, r)
	s.render(w, "overview", page{Title: d.Name, Nav: "devices", Who: who, Notice: f.Notice, Error: f.Problem, Data: data})
}

// settings has the tabs for what changes rarely; an unknown one means the
// general tab. After a problem it shows what was typed.
func (s *Server) settings(w http.ResponseWriter, r *http.Request, who, tab string, f flash) {
	d, ok := s.phone(w, r)
	if !ok {
		return
	}
	if tab != "lights" && tab != "music" {
		tab = "settings"
	}
	var data struct {
		room
		Name, HomeTitle   string // what was typed, after a problem
		MaxName, MaxTitle int
		Lights            *lightsForm
		Favorites         []favorites.Playlist
		Full              bool
		Flash             flash
	}
	var err error
	if data.room, err = s.room(r, d, tab); err != nil {
		s.internal(w, err)
		return
	}
	data.Flash = f
	p := page{Title: d.Name, Nav: "devices", Who: who, Notice: f.Notice, Error: f.Problem}
	if f.At != "" {
		p.Notice = "" // it is shown in the list
	}
	switch tab {
	case "lights":
		if data.Lights, err = s.lightsForm(r, d.ID, f.Problem != ""); err != nil {
			s.internal(w, err)
			return
		}
		if l := data.Lights; l != nil && l.Typed {
			data.Preview.Room, data.Preview.Presets = l.Room != "", first(l.Presets, 3)
		}
	case "music":
		data.Favorites = ops.Favorites(d.State.SettingsJSON)
		data.Full = len(data.Favorites) >= favorites.Max
	default:
		data.Name, data.HomeTitle, data.MaxName, data.MaxTitle = d.Name, d.Title, maxName, ops.MaxTitle
		if f.Problem != "" && r.PostForm.Has("name") {
			data.Name = r.PostForm.Get("name")
		}
		if f.Problem != "" && r.PostForm.Has("home_title") {
			data.HomeTitle = r.PostForm.Get("home_title")
			data.Preview.Title = data.HomeTitle
		}
	}
	p.Data = data
	s.render(w, tab, p)
}

// playlistPage adds a favorite, or edits the one in ?uri=.
func (s *Server) playlistPage(w http.ResponseWriter, r *http.Request, who, problem string) {
	d, ok := s.phone(w, r)
	if !ok {
		return
	}
	data := struct {
		Device  device
		Edit    *favorites.Playlist
		Name    string
		Link    string
		MaxName int
	}{Device: d, Name: r.PostFormValue("name"), Link: r.PostFormValue("link"), MaxName: favorites.MaxName}
	p := page{Title: "Add a playlist", Nav: "devices", Form: true, Who: who, Error: problem}
	if uri := r.FormValue("uri"); uri != "" {
		for _, f := range ops.Favorites(d.State.SettingsJSON) {
			if f.URI == uri {
				data.Edit = &f
			}
		}
		if data.Edit == nil {
			done(w, r, "/device/"+d.ID+"/settings?tab=music", "", errors.New("This playlist is no longer in the list."))
			return
		}
		p.Title = "Edit favorite"
		if problem == "" {
			data.Name = data.Edit.Name
		}
	}
	p.Data = data
	s.render(w, "playlist", p)
}

// favorite changes the list one step at a time.
func (s *Server) favorite(w http.ResponseWriter, r *http.Request, who, id string) {
	c := favorites.Command{Do: r.PostFormValue("do"), URI: r.PostFormValue("uri"), Name: r.PostFormValue("name")}
	asked := c.Do
	var err error
	switch asked {
	case "add":
		if c.URI, err = favorites.ParseLink(r.PostFormValue("link")); err == nil {
			err = s.newFavorite(r.Context(), id, c.URI)
		}
	case "up":
		c.Do, c.By = "move", -1
	case "down":
		c.Do, c.By = "move", 1
	}
	var msg string
	if err == nil {
		msg, err = s.Ops.Favorite(r.Context(), who, id, c)
	}
	switch {
	case err != nil && (asked == "add" || asked == "rename"):
		s.playlistPage(w, r, who, sentence(err))
		return
	case err != nil:
		s.settings(w, r, who, "music", flash{Problem: sentence(err)})
		return
	}
	// The row that changed is in view again, and says so.
	at := strings.TrimPrefix(c.URI, "spotify:playlist:")
	to := "/device/" + id + "/settings?tab=music"
	if asked == "remove" {
		leave(w, r, to, flash{Notice: strings.Replace(msg, "Saved.", "Playlist removed.", 1)})
		return
	}
	leave(w, r, to+"#pl-"+at, flash{Notice: msg, At: at})
}

// newFavorite refuses a playlist that is in the list already. The list itself
// takes that as done, for phones that ask twice; an admin would wonder where
// the new name went.
func (s *Server) newFavorite(ctx context.Context, id, uri string) error {
	st, err := s.Ops.Srv.Store.GetDeviceState(ctx, id)
	if err != nil {
		return err
	}
	for _, p := range ops.Favorites(st.SettingsJSON) {
		if p.URI == uri {
			return fmt.Errorf("this playlist is already in the list, as %q", p.Name)
		}
	}
	return nil
}

// Duplicate is true if several rooms or scripts have this name: then the list
// shows their IDs too.
func (f *lightsForm) Duplicate(list []lights.Room, name string) bool {
	n := 0
	for _, r := range list {
		if r.Name == name {
			n++
		}
	}
	return n > 1
}
