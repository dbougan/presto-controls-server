package web

import (
	"net/http"
	"strconv"
	"strings"

	"presto-controls-server/internal/store"
)

// change is one entry of the change log in readable words. Detail is the raw
// one, so nothing is hidden, also for actions this page doesn't know.
type change struct {
	store.AuditEntry
	Title, Icon string
	Where       string // the phone's name, or "Server"
	Open        bool
}

func describeChange(e store.AuditEntry, names map[string]string) change {
	c := change{AuditEntry: e, Icon: "settings-2", Where: names[e.DeviceID]}
	if e.DeviceID == "" {
		c.Where, c.Icon = "Server", "server"
	} else if c.Where == "" {
		c.Where = "Unknown phone"
	}
	version := e.Detail[strings.LastIndex(e.Detail, " ")+1:]
	switch e.Action {
	case "lights":
		c.Title, c.Icon = "Changed the lighting settings", "lightbulb"
	case "Home Assistant connection":
		c.Title, c.Icon = "Changed the Home Assistant connection", "house"
	case "favorites":
		c.Title, c.Icon = favoriteChange(e.Detail), "music-2"
	case "Spotify sign-in":
		c.Title, c.Icon = "Signed in to Spotify", "music-2"
	case "Spotify sign-out":
		c.Title, c.Icon = "Signed out of Spotify", "music-2"
	case "home page title":
		c.Title = "Changed the home screen title"
	case "settings":
		c.Title = "Changed the settings"
	case "rename":
		c.Title = "Renamed to " + e.Detail
	case "approve device":
		c.Title, c.Icon = "Approved a new phone", "smartphone"
	case "reject enrollment":
		c.Title, c.Icon = "Rejected a join request", "smartphone"
	case "revoke":
		c.Title, c.Icon = "Removed the phone", "trash-2"
	case "update uploaded":
		c.Title, c.Icon = "Uploaded system "+version, "upload"
	case "install update":
		c.Title, c.Icon = "Sent system "+version+" to the phone", "download"
	case "update deleted":
		c.Title, c.Icon = "Deleted system "+version, "trash-2"
	case "login":
		c.Title, c.Icon = "Signed in", "key-round"
	case "password changed":
		c.Title, c.Icon = "Changed the password", "key-round"
	default:
		c.Title = upperFirst(e.Action)
	}
	return c
}

// favoriteChange reads what favorites.Apply wrote: "added NAME = LINK, place …".
func favoriteChange(detail string) string {
	did, rest, _ := strings.Cut(detail, " ")
	name := rest
	if i := strings.LastIndex(rest, " = https://open.spotify.com/"); i >= 0 {
		name = rest[:i]
	}
	switch did {
	case "added":
		return "Added " + name + " to favorites"
	case "removed":
		return "Removed " + name + " from favorites"
	case "moved":
		return "Moved " + name + " in favorites"
	case "renamed":
		return "Renamed a favorite to " + name
	}
	return "Changed the favorites"
}

// changes returns the newest entries of the change log.
func (s *Server) changes(r *http.Request, limit int) ([]change, error) {
	es, err := s.Ops.Srv.Store.RecentAudit(r.Context(), limit)
	if err != nil {
		return nil, err
	}
	ids, err := s.Ops.Srv.Store.ListIdentities(r.Context(), "")
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, i := range ids {
		names[i.ID] = i.Name
	}
	out := make([]change, len(es))
	for i, e := range es {
		out[i] = describeChange(e, names)
	}
	return out, nil
}

// latest is the end of the Devices page: the last three changes. Signing in is
// no change; on that page it would nearly always be the newest entry.
func (s *Server) latest(r *http.Request) ([]change, error) {
	all, err := s.changes(r, 50)
	var out []change
	for _, c := range all {
		if c.Action != "login" && len(out) < 3 {
			out = append(out, c)
		}
	}
	return out, err
}

func (s *Server) changeLog(w http.ResponseWriter, r *http.Request, who string) {
	all, err := s.changes(r, 200)
	if err != nil {
		s.internal(w, err)
		return
	}
	for i := range all {
		all[i].Open = r.URL.Query().Get("open") == strconv.FormatInt(all[i].ID, 10)
	}
	s.render(w, "log", page{Title: "Activity", Nav: "activity", Who: who, Data: all})
}
