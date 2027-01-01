package web

import (
	"errors"
	"io"
	"net/http"
	"net/url"

	"presto-controls-server/internal/store"
)

// Busy is true while a phone downloads or installs an update.
func (d device) Busy() bool {
	return d.Online && d.Status != nil && d.Status.Update != nil &&
		(d.Status.Update.Phase == "downloading" || d.Status.Update.Phase == "installing")
}

// News is true if there is something to say about the phone's latest update
// that its version doesn't tell.
func (d device) News() bool {
	return d.Status != nil && d.Status.Update != nil && (d.Status.Update.Phase != "done" || d.Status.Update.Version != d.Version)
}

// updates shows the packages and what each phone runs. The phones are compared
// with the chosen package, at first the newest.
func (s *Server) updates(w http.ResponseWriter, r *http.Request, who string) {
	var data struct {
		Updates []store.Update
		Chosen  store.Update
		Newest  bool
		Devices []device
	}
	var err error
	if data.Updates, err = s.Ops.Srv.Store.ListUpdates(r.Context()); err != nil {
		s.internal(w, err)
		return
	}
	for i, u := range data.Updates {
		if i == 0 || u.ID == r.URL.Query().Get("package") {
			data.Chosen, data.Newest = u, i == 0
		}
	}
	if data.Devices, _, err = s.phones(r); err != nil {
		s.internal(w, err)
		return
	}
	f := outcome(w, r)
	p := page{Title: "Updates", Nav: "updates", Who: who, Notice: f.Notice, Error: f.Problem, Data: data}
	for _, d := range data.Devices {
		if d.Busy() {
			p.Refresh = 15
		}
	}
	s.render(w, "updates", p)
}

func (s *Server) uploadPage(w http.ResponseWriter, who, problem string) {
	s.render(w, "upload", page{Title: "Upload an update", Nav: "updates", Form: true, Who: who, Error: problem})
}

// uploadUpdate streams the form to disk.
func (s *Server) uploadUpdate(w http.ResponseWriter, r *http.Request, who string) {
	mr, err := r.MultipartReader()
	if err != nil {
		s.uploadPage(w, who, "Choose a file first.")
		return
	}
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			s.uploadPage(w, who, "Choose a file first.")
			return
		}
		if err != nil {
			s.uploadPage(w, who, "The upload was cut off.")
			return
		}
		if p.FormName() != "file" {
			continue
		}
		u, err := s.Ops.AddUpdate(r.Context(), who, p)
		if err != nil {
			s.uploadPage(w, who, sentence(err))
			return
		}
		done(w, r, "/updates", "Uploaded "+u.Version+". Nothing is installed until you choose a phone.", nil)
		return
	}
}

// updatePage asks before an update is sent to a phone or deleted. The address
// is the one the form posts to, so a reload there ends on a page too.
func (s *Server) updatePage(w http.ResponseWriter, r *http.Request, who string) {
	u, err := s.Ops.Srv.Store.GetUpdate(r.Context(), r.PathValue("id"))
	if err != nil {
		http.Redirect(w, r, "/updates", http.StatusSeeOther)
		return
	}
	p := page{Nav: "updates", Form: true, Who: who}
	switch r.PathValue("action") {
	case "install":
		d, ok := s.phone(w, r, r.URL.Query().Get("device"))
		if !ok {
			return
		}
		p.Title, p.Data = "Update "+d.Name+"?", map[string]any{"Update": u, "Device": d}
		s.render(w, "install", p)
	case "delete":
		p.Title, p.Data = "Delete system "+u.Version+"?", u
		s.render(w, "deletion", p)
	default:
		http.Redirect(w, r, "/updates", http.StatusSeeOther)
	}
}

func (s *Server) updateAction(w http.ResponseWriter, r *http.Request, who string) {
	var msg string
	var err error
	to := "/updates"
	switch r.PathValue("action") {
	case "install":
		msg, err = s.Ops.Install(r.Context(), who, r.PostFormValue("device"), r.PathValue("id"))
		to += "?package=" + url.QueryEscape(r.PathValue("id"))
	case "delete":
		msg, err = "The update file was deleted.", s.Ops.DeleteUpdate(r.Context(), who, r.PathValue("id"))
	default:
		http.NotFound(w, r)
		return
	}
	done(w, r, to, msg, err)
}
