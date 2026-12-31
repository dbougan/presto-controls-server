package web

import (
	"errors"
	"io"
	"net/http"

	"presto-controls-server/internal/store"
	"presto-shared/wire"
)

// updates shows the packages and what each phone runs.
func (s *Server) updates(w http.ResponseWriter, r *http.Request, who, notice, problem string) {
	ctx, st := r.Context(), s.Ops.Srv.Store
	var data struct {
		Updates []store.Update
		Devices []device
	}
	var err error
	if data.Updates, err = st.ListUpdates(ctx); err != nil {
		s.internal(w, err)
		return
	}
	ids, err := st.ListIdentities(ctx, wire.KindDevice)
	if err != nil {
		s.internal(w, err)
		return
	}
	for _, id := range ids {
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
	s.render(w, "updates", page{Title: "Updates", Who: who, Notice: notice, Error: problem, Data: data})
}

// uploadUpdate streams the form to disk.
func (s *Server) uploadUpdate(w http.ResponseWriter, r *http.Request, who string) {
	mr, err := r.MultipartReader()
	if err != nil {
		s.updates(w, r, who, "", "Choose a file first.")
		return
	}
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			s.updates(w, r, who, "", "Choose a file first.")
			return
		}
		if err != nil {
			s.updates(w, r, who, "", "The upload was cut off.")
			return
		}
		if p.FormName() != "file" {
			continue
		}
		u, err := s.Ops.AddUpdate(r.Context(), who, p)
		if err != nil {
			s.updates(w, r, who, "", err.Error())
			return
		}
		done(w, r, "/updates", "Uploaded "+u.Version+". Nothing is installed until you say so below.", nil)
		return
	}
}

func (s *Server) updateAction(w http.ResponseWriter, r *http.Request, who string) {
	var msg string
	var err error
	switch r.PathValue("action") {
	case "install":
		msg, err = s.Ops.Install(r.Context(), who, r.PostFormValue("device"), r.PathValue("id"))
	case "delete":
		msg, err = "Deleted.", s.Ops.DeleteUpdate(r.Context(), who, r.PathValue("id"))
	default:
		http.NotFound(w, r)
		return
	}
	done(w, r, "/updates", msg, err)
}
