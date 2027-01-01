package web

import (
	"errors"
	"net/http"
	"strings"

	"presto-controls-server/internal/store"
	"presto-shared/wire"
)

// Phones that ask to join: a list if there are several, and a page each to
// approve or reject one.

func (s *Server) enrollList(w http.ResponseWriter, r *http.Request, who string) {
	rs, err := s.Ops.Srv.Store.ListEnrollRequests(r.Context(), wire.EnrollPending)
	if err != nil {
		s.internal(w, err)
		return
	}
	if len(rs) == 1 {
		http.Redirect(w, r, "/enroll/"+rs[0].RequestID, http.StatusSeeOther)
		return
	}
	title := "Add a phone"
	if len(rs) > 1 {
		title = "Phones that want to join"
	}
	s.render(w, "enroll", page{Title: title, Nav: "devices", Form: true, Who: who, Data: rs})
}

// pending returns the request in the address. If someone else has decided it
// meanwhile, it says so on the Devices page instead.
func (s *Server) pending(w http.ResponseWriter, r *http.Request) (store.EnrollRequest, bool) {
	e, err := s.Ops.Srv.Store.GetEnrollRequest(r.Context(), r.PathValue("request"))
	switch {
	case err == nil && e.State == wire.EnrollPending:
		return e, true
	case err == nil:
		done(w, r, "/", "", errors.New("This join request was already "+e.State+"."))
	case errors.Is(err, store.ErrNotFound):
		done(w, r, "/", "", errors.New("This join request no longer exists."))
	default:
		s.internal(w, err)
	}
	return e, false
}

func (s *Server) enrollPage(w http.ResponseWriter, r *http.Request, who, problem string) {
	e, ok := s.pending(w, r)
	if !ok {
		return
	}
	p := page{Title: "Approve a new phone", Nav: "devices", Form: true, Who: who, Error: problem,
		Data: map[string]any{"Request": e, "Name": r.PostFormValue("name")}}
	if r.PathValue("action") == "reject" {
		p.Title = "Reject this request?"
		s.render(w, "reject", p)
		return
	}
	s.render(w, "approve", p)
}

func (s *Server) enroll(w http.ResponseWriter, r *http.Request, who string) {
	e, ok := s.pending(w, r)
	if !ok {
		return
	}
	switch r.PathValue("action") {
	case "approve":
		name := strings.TrimSpace(r.PostFormValue("name"))
		err := checkName(name)
		if err == nil && r.PostFormValue("match") != "yes" {
			err = errors.New("Compare the ID with the one on the phone, then tick the box.")
		}
		if err == nil {
			err = s.Ops.Approve(r.Context(), who, e.RequestID, name)
		}
		if err != nil {
			s.enrollPage(w, r, who, sentence(err))
			return
		}
		done(w, r, "/device/"+e.IdentityID+"/settings", "Phone approved. Choose a room in Lights and connect Spotify in Music.", nil)
	case "reject":
		done(w, r, "/", "Join request rejected.", s.Ops.Reject(r.Context(), who, e.RequestID))
	default:
		http.NotFound(w, r)
	}
}
