// Package api is what the phones talk to: asking to join, renewing the
// certificate, the control channel, updates, the lights and the favorites.
package api

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"presto-controls-server/internal/favorites"
	"presto-controls-server/internal/hub"
	"presto-controls-server/internal/lights"
	"presto-controls-server/internal/store"
	"presto-shared/pki"
	"presto-shared/wire"
)

// MaxPendingEnrollments caps unapproved requests, since POST /v1/enroll
// needs no certificate.
const MaxPendingEnrollments = 20

// Server holds what the handlers need.
type Server struct {
	Store       *store.Store
	Hub         *hub.Hub
	EnrollCA    *x509.Certificate
	EnrollCAKey crypto.Signer
	UpdatesDir  string
	FloorBytes  int64 // keep this much of the disk free
	Log         *slog.Logger

	// Lights controls each phone's room through Home Assistant (nil: none).
	Lights *lights.Service

	// Favorites changes a phone's list of playlists and returns its settings
	// after that (ops.Ops.PhoneFavorite).
	Favorites func(ctx context.Context, device string, c favorites.Command) (wire.SettingsSet, error)

	// DiskFree replaces the statfs call (tests).
	DiskFree func() (total, free int64, err error)
}

type ctxKey int

const identityKey ctxKey = 0

// Caller is the authenticated client of a request.
type Caller struct {
	Kind string
	ID   string
	Cert *x509.Certificate
}

// TLSConfig returns the server's TLS settings: TLS 1.3, client certificates
// optional at the handshake (enrollment has none) and required per route.
func (s *Server) TLSConfig(cert tls.Certificate) *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(s.EnrollCA)
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		ClientAuth:   tls.VerifyClientCertIfGiven,
		ClientCAs:    pool,
	}
}

// Handler returns the HTTP routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "time": time.Now().UTC()})
	})
	mux.HandleFunc("POST /v1/enroll", s.enroll)
	mux.HandleFunc("GET /v1/enroll/{request_id}", s.enrollState)
	mux.Handle("POST /v1/renew", s.require(http.HandlerFunc(s.renew)))

	dev := func(h http.HandlerFunc) http.Handler { return s.require(h) }
	mux.Handle("GET /v1/device/channel", dev(s.channel))
	mux.Handle("GET /v1/device/updates/{update_id}", dev(s.getUpdate))
	mux.Handle("GET /v1/device/lights", dev(s.lightsState))
	mux.Handle("POST /v1/device/lights", dev(s.lightsDo))
	mux.Handle("POST /v1/device/favorites", dev(s.favorite))

	return mux
}

// lightsState and lightsDo serve the phone's Lights screen.
// The phone gets a short explanation. The log retains the underlying error.
func (s *Server) lightsState(w http.ResponseWriter, r *http.Request) {
	s.lightsReply(w, r, func(ctx context.Context, id string) (lights.State, error) { return s.Lights.State(ctx, id) })
}

func (s *Server) lightsDo(w http.ResponseWriter, r *http.Request) {
	var cmd lights.Command
	if err := readJSON(r, 4096, &cmd); err != nil {
		writeErr(w, http.StatusBadRequest, wire.ErrBadRequest, err.Error())
		return
	}
	s.lightsReply(w, r, func(ctx context.Context, id string) (lights.State, error) { return s.Lights.Do(ctx, id, cmd) })
}

func (s *Server) lightsReply(w http.ResponseWriter, r *http.Request, f func(context.Context, string) (lights.State, error)) {
	if s.Lights == nil {
		writeJSON(w, http.StatusOK, lights.State{Problem: "Lights not configured", Presets: []lights.Preset{}})
		return
	}
	id := caller(r).ID
	st, err := f(r.Context(), id)
	if err != nil && !errors.Is(err, lights.ErrNotSet) {
		s.Log.Warn("lights", "device", id, "err", err)
	}
	if err != nil {
		st.Available = false
		switch {
		case errors.Is(err, lights.ErrNotSet):
			st.Problem = "Lights not configured"
		case r.Method == http.MethodPost:
			st.Problem = "Couldn’t change lights"
		case st.Problem == "":
			st.Problem = "Check Home Assistant"
		}
	}
	if st.Presets == nil {
		st.Presets = []lights.Preset{}
	}
	writeJSON(w, http.StatusOK, st)
}

// favorite takes one change to the phone's own list. The answer holds the
// phone's settings, as in a settings.set message.
func (s *Server) favorite(w http.ResponseWriter, r *http.Request) {
	var c favorites.Command
	if err := readJSON(r, 4096, &c); err != nil {
		writeErr(w, http.StatusBadRequest, wire.ErrBadRequest, err.Error())
		return
	}
	if s.Favorites == nil {
		writeErr(w, http.StatusNotFound, wire.ErrNotFound, "no favorites here")
		return
	}
	set, err := s.Favorites(r.Context(), caller(r).ID, c)
	switch {
	case errors.Is(err, favorites.ErrFull):
		writeErr(w, http.StatusConflict, wire.ErrConflict, err.Error())
	case errors.Is(err, favorites.ErrInvalid):
		writeErr(w, http.StatusBadRequest, wire.ErrBadRequest, err.Error())
	case err != nil:
		s.internal(w, err)
	default:
		writeJSON(w, http.StatusOK, set)
	}
}

// require checks the client certificate's identity, role and revocation.
func (s *Server) require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			writeErr(w, http.StatusUnauthorized, wire.ErrUnauthorized, "client certificate required")
			return
		}
		leaf := r.TLS.VerifiedChains[0][0]
		k, id, err := wire.ParseIdentityURI(leaf, wire.KindDevice)
		if err != nil {
			writeErr(w, http.StatusForbidden, wire.ErrUnauthorized, "wrong identity for this endpoint")
			return
		}
		ident, err := s.Store.GetIdentity(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, wire.ErrUnauthorized, "unknown identity")
			return
		}
		if ident.Revoked {
			writeErr(w, http.StatusForbidden, wire.ErrRevoked, "identity revoked")
			return
		}
		ctx := context.WithValue(r.Context(), identityKey, Caller{Kind: k, ID: id, Cert: leaf})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func caller(r *http.Request) Caller { return r.Context().Value(identityKey).(Caller) }

// ---------------------------------------------------------------- helpers

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, wire.ErrorBody{Error: wire.ErrorDetail{Code: errCode, Message: msg}})
}

func readJSON(r *http.Request, limit int64, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, limit))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func (s *Server) internal(w http.ResponseWriter, err error) {
	s.Log.Error("internal error", "err", err)
	writeErr(w, http.StatusInternalServerError, wire.ErrInternal, "internal error")
}

// ---------------------------------------------------------------- enrollment

func (s *Server) enroll(w http.ResponseWriter, r *http.Request) {
	var req wire.EnrollRequest
	if err := readJSON(r, 64<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, wire.ErrBadRequest, "invalid JSON")
		return
	}
	if req.Kind != wire.KindDevice {
		writeErr(w, http.StatusBadRequest, wire.ErrBadRequest, "kind must be device")
		return
	}
	csr, err := pki.ParseCSR([]byte(req.CSR))
	if err == nil {
		err = csr.CheckSignature()
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, wire.ErrBadRequest, "invalid CSR")
		return
	}
	pub, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve.Params().Name != "P-256" {
		writeErr(w, http.StatusBadRequest, wire.ErrBadRequest, "CSR key must be ECDSA P-256")
		return
	}
	id, err := wire.IdentityID(pub)
	if err != nil {
		s.internal(w, err)
		return
	}
	pending, err := s.Store.ListEnrollRequests(r.Context(), wire.EnrollPending)
	if err != nil {
		s.internal(w, err)
		return
	}
	if len(pending) >= MaxPendingEnrollments {
		writeErr(w, http.StatusTooManyRequests, wire.ErrConflict, "too many pending enrollment requests")
		return
	}
	info, _ := json.Marshal(req.Info)
	rid := wire.NewHexID()
	err = s.Store.AddEnrollRequest(r.Context(), store.EnrollRequest{
		RequestID: rid, Kind: req.Kind, IdentityID: id, CSRPEM: req.CSR, InfoJSON: string(info),
		State: wire.EnrollPending, CreatedAt: time.Now(),
	})
	if err != nil {
		s.internal(w, err)
		return
	}
	s.Log.Info("enrollment request", "request", rid, "kind", req.Kind, "id", wire.FormatID(id))
	_ = s.Store.AddEvent(r.Context(), id, "enroll_requested", wire.SeverityWarning,
		fmt.Sprintf(`{"request_id":%q}`, rid))
	writeJSON(w, http.StatusAccepted, wire.EnrollAccepted{RequestID: rid, ID: id})
}

func (s *Server) enrollState(w http.ResponseWriter, r *http.Request) {
	rid := r.PathValue("request_id")
	if !wire.ValidHexID(rid) {
		writeErr(w, http.StatusNotFound, wire.ErrNotFound, "no such request")
		return
	}
	er, err := s.Store.GetEnrollRequest(r.Context(), rid)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, wire.ErrNotFound, "no such request")
		return
	} else if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, wire.EnrollState{State: er.State, Chain: er.ChainPEM})
}

// Approve signs a pending request's CSR and stores the new identity.
func (s *Server) Approve(ctx context.Context, requestID, name string) (store.Identity, error) {
	er, err := s.Store.GetEnrollRequest(ctx, requestID)
	if err != nil {
		return store.Identity{}, err
	}
	if er.State != wire.EnrollPending {
		return store.Identity{}, fmt.Errorf("request is %s, not pending", er.State)
	}
	csr, err := pki.ParseCSR([]byte(er.CSRPEM))
	if err != nil {
		return store.Identity{}, err
	}
	cert, id, err := pki.SignCSR(s.EnrollCA, s.EnrollCAKey, csr, er.Kind)
	if err != nil {
		return store.Identity{}, err
	}
	if id != er.IdentityID {
		return store.Identity{}, errors.New("identity mismatch")
	}
	chain := string(pki.EncodeCerts(cert, s.EnrollCA))
	ident := store.Identity{ID: id, Kind: er.Kind, Name: name, CertPEM: chain, NotAfter: cert.NotAfter}
	if err := s.Store.PutIdentity(ctx, ident); err != nil {
		return store.Identity{}, err
	}
	if err := s.Store.DecideEnrollRequest(ctx, requestID, wire.EnrollApproved, chain); err != nil {
		return store.Identity{}, err
	}
	_ = s.Store.AddEvent(ctx, id, "enroll_approved", wire.SeverityInfo, "")
	return ident, nil
}

// Reject rejects a pending request.
func (s *Server) Reject(ctx context.Context, requestID string) error {
	return s.Store.DecideEnrollRequest(ctx, requestID, wire.EnrollRejected, "")
}

func (s *Server) renew(w http.ResponseWriter, r *http.Request) {
	c := caller(r)
	var req wire.RenewRequest
	if err := readJSON(r, 64<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, wire.ErrBadRequest, "invalid JSON")
		return
	}
	csr, err := pki.ParseCSR([]byte(req.CSR))
	if err != nil {
		writeErr(w, http.StatusBadRequest, wire.ErrBadRequest, "invalid CSR")
		return
	}
	cert, id, err := pki.SignCSR(s.EnrollCA, s.EnrollCAKey, csr, c.Kind)
	if err != nil {
		writeErr(w, http.StatusBadRequest, wire.ErrBadRequest, err.Error())
		return
	}
	if id != c.ID {
		writeErr(w, http.StatusBadRequest, wire.ErrBadRequest, "renewal must use the same key")
		return
	}
	ident, err := s.Store.GetIdentity(r.Context(), id)
	if err != nil {
		s.internal(w, err)
		return
	}
	chain := string(pki.EncodeCerts(cert, s.EnrollCA))
	ident.CertPEM, ident.NotAfter = chain, cert.NotAfter
	if err := s.Store.PutIdentity(r.Context(), ident); err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, wire.RenewResponse{Chain: chain})
}

// ---------------------------------------------------------------- device channel

func (s *Server) channel(w http.ResponseWriter, r *http.Request) {
	c := caller(r)
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	// The channel outlives the request context's deadlines.
	s.Hub.Serve(context.WithoutCancel(r.Context()), c.ID, ws)
}

// UpdatePath is where a package's file is.
func (s *Server) UpdatePath(id string) string { return filepath.Join(s.UpdatesDir, id) }

// getUpdate serves a package to a device, with Range support.
func (s *Server) getUpdate(w http.ResponseWriter, r *http.Request) {
	u, err := s.Store.GetUpdate(r.Context(), r.PathValue("update_id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, wire.ErrNotFound, "no such update")
		return
	}
	f, err := os.Open(s.UpdatePath(u.ID))
	if err != nil {
		s.internal(w, err)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", u.CreatedAt, f)
}

// Storage is how full the server's disk is.
type Storage struct {
	Total, Free int64
	UsedPct     float64
}

// StorageInfo returns it.
func (s *Server) StorageInfo() (Storage, error) {
	if s.DiskFree != nil {
		return storageOf(s.DiskFree())
	}
	var fs syscall.Statfs_t
	if err := os.MkdirAll(s.UpdatesDir, 0o750); err != nil {
		return Storage{}, err
	}
	if err := syscall.Statfs(s.UpdatesDir, &fs); err != nil {
		return Storage{}, err
	}
	return storageOf(int64(fs.Blocks)*fs.Bsize, int64(fs.Bavail)*fs.Bsize, nil)
}

func storageOf(total, free int64, err error) (Storage, error) {
	if err != nil || total == 0 {
		return Storage{}, err
	}
	return Storage{Total: total, Free: free, UsedPct: 100 * float64(total-free) / float64(total)}, nil
}
