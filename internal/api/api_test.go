package api_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"presto-controls-server/internal/api"
	"presto-controls-server/internal/favorites"
	"presto-controls-server/internal/hub"
	"presto-controls-server/internal/lights"
	"presto-controls-server/internal/lights/lightstest"
	"presto-controls-server/internal/store"
	"presto-shared/pki"
	"presto-shared/wire"
)

type env struct {
	t     *testing.T
	srv   *api.Server
	ts    *httptest.Server
	roots *x509.CertPool
}

func newEnv(t *testing.T) *env {
	t.Helper()
	root, rootKey, err := pki.NewRoot("Presto Test Root")
	if err != nil {
		t.Fatal(err)
	}
	ca, caKey, err := pki.NewEnrollmentCA(root, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	sc, sk, err := pki.NewServerCert(root, rootKey, []net.IP{net.ParseIP("127.0.0.1")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := &api.Server{Store: st, Hub: hub.New(st, log), EnrollCA: ca, EnrollCAKey: caKey,
		UpdatesDir: filepath.Join(dir, "updates"), Log: log}
	ts := httptest.NewUnstartedServer(srv.Handler())
	ts.TLS = srv.TLSConfig(tls.Certificate{Certificate: [][]byte{sc.Raw}, PrivateKey: sk, Leaf: sc})
	ts.StartTLS()
	t.Cleanup(ts.Close)
	roots := x509.NewCertPool()
	roots.AddCert(root)
	return &env{t: t, srv: srv, ts: ts, roots: roots}
}

func (e *env) client(cert *tls.Certificate) *http.Client {
	cfg := &tls.Config{RootCAs: e.roots, MinVersion: tls.VersionTLS13}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}, Timeout: 10 * time.Second}
}

func (e *env) do(c *http.Client, method, path string, body any, hdr map[string]string, out any) int {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, e.ts.URL+path, rd)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil {
		if w, ok := out.(*[]byte); ok {
			*w = data
		} else if err := json.Unmarshal(data, out); err != nil {
			e.t.Fatalf("%s %s: decode %q: %v", method, path, data, err)
		}
	}
	return resp.StatusCode
}

// enroll runs the whole enrollment flow and returns a client certificate.
func (e *env) enroll() (tls.Certificate, string) {
	e.t.Helper()
	const kind = wire.KindDevice
	key, _ := pki.GenerateKey()
	_, csrPEM, err := pki.NewCSR(key, "test "+kind)
	if err != nil {
		e.t.Fatal(err)
	}
	anon := e.client(nil)
	var acc wire.EnrollAccepted
	if code := e.do(anon, "POST", "/v1/enroll", wire.EnrollRequest{Kind: kind, CSR: string(csrPEM)}, nil, &acc); code != 202 {
		e.t.Fatalf("enroll: %d", code)
	}
	var st wire.EnrollState
	e.do(anon, "GET", "/v1/enroll/"+acc.RequestID, nil, nil, &st)
	if st.State != wire.EnrollPending {
		e.t.Fatalf("state %q, want pending", st.State)
	}
	if _, err := e.srv.Approve(context.Background(), acc.RequestID, "test "+kind); err != nil {
		e.t.Fatal(err)
	}
	e.do(anon, "GET", "/v1/enroll/"+acc.RequestID, nil, nil, &st)
	if st.State != wire.EnrollApproved || st.Chain == "" {
		e.t.Fatalf("after approve: %+v", st)
	}
	certs, err := pki.ParseCerts([]byte(st.Chain))
	if err != nil {
		e.t.Fatal(err)
	}
	k, id, err := wire.ParseIdentityURI(certs[0], kind)
	if err != nil || k != kind || id != acc.ID {
		e.t.Fatalf("identity %s %s %v", k, id, err)
	}
	tc := tls.Certificate{PrivateKey: key, Leaf: certs[0]}
	for _, c := range certs {
		tc.Certificate = append(tc.Certificate, c.Raw)
	}
	return tc, id
}

// A phone joins, connects, gets settings and an update, renews and is removed.
func TestPhone(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cert, id := e.enroll()
	c := e.client(&cert)
	st := e.srv.Store
	if _, err := st.SetSettings(ctx, id, `{"home":{"title":"One"}}`); err != nil {
		t.Fatal(err)
	}
	ws, _, err := websocket.Dial(ctx, "wss"+strings.TrimPrefix(e.ts.URL, "https")+"/v1/device/channel",
		&websocket.DialOptions{HTTPClient: c})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	send := func(typ string, body any) {
		t.Helper()
		env, _ := wire.NewEnvelope(typ, body)
		if err := wsjson.Write(ctx, ws, env); err != nil {
			t.Fatal(err)
		}
	}
	read := func() (env wire.Envelope) {
		t.Helper()
		if err := wsjson.Read(ctx, ws, &env); err != nil {
			t.Fatal(err)
		}
		return
	}
	send(wire.TypeHello, map[string]any{"app_version": "1", "os_build": "x", "settings_version": 0})
	var w map[string]json.RawMessage
	if env := read(); env.Type != wire.TypeWelcome || json.Unmarshal(env.Body, &w) != nil {
		t.Fatalf("got %+v", env)
	}
	if len(w) != 2 || string(w["settings"]) != `{"version":1,"settings":{"home":{"title":"One"}}}` {
		t.Fatalf("welcome: %s", w)
	}

	// A phone whose settings are newer (this server was restored from a backup)
	// gets this server's as newer ones; next time there is nothing to send.
	send(wire.TypeHello, map[string]any{"settings_version": 7})
	if env := read(); !strings.Contains(string(env.Body), `"settings":{"version":8,"settings":{"home":{"title":"One"}}}`) {
		t.Fatalf("welcome to a phone that is ahead: %s", env.Body)
	}
	send(wire.TypeHello, map[string]any{"settings_version": 8})
	if env := read(); strings.Contains(string(env.Body), "settings") {
		t.Fatalf("welcome to a phone that is up to date: %s", env.Body)
	}

	send(wire.TypeStatus, map[string]any{"power": map[string]any{"battery_pct": 80}, "other": 1})
	send(wire.TypeEvent, wire.Event{Kind: "low_battery_shutdown", Severity: wire.SeverityCritical})
	type result struct {
		ack wire.Ack
		err error
	}
	got := make(chan result, 1)
	go func() {
		ack, err := e.srv.Hub.Request(ctx, id, wire.TypeCommand, wire.Command{Name: "x"})
		got <- result{ack, err}
	}()
	env := read()
	send(wire.TypeAck, wire.Ack{Ref: env.ID, OK: true})
	if r := <-got; r.err != nil || !r.ack.OK || env.Type != wire.TypeCommand {
		t.Fatalf("command: %+v %+v", env, r)
	}
	// Messages are handled in order, so the status and event are stored by now.
	if ds, err := st.GetDeviceState(ctx, id); err != nil || !strings.Contains(ds.StatusJSON, `"battery_pct":80`) || ds.StatusAt == nil {
		t.Errorf("status: %+v %v", ds, err)
	}
	if es, _ := st.RecentEvents(ctx, id, 1); len(es) != 1 || es[0].Kind != "low_battery_shutdown" {
		t.Errorf("events: %+v", es)
	}

	// An update, also continued halfway; nothing without a certificate.
	uid := strings.Repeat("ab", 16)
	if err := os.MkdirAll(e.srv.UpdatesDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.srv.UpdatePath(uid), []byte("0123456789"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := st.AddUpdate(ctx, store.Update{ID: uid, Kind: wire.UpdateOS, Version: "2", Size: 10, SHA256: "x"}); err != nil {
		t.Fatal(err)
	}
	var data []byte
	if code := e.do(c, "GET", "/v1/device/updates/"+uid, nil, map[string]string{"Range": "bytes=4-"}, &data); code != 206 || string(data) != "456789" {
		t.Errorf("update: %d %q", code, data)
	}
	if code := e.do(c, "GET", "/v1/device/updates/"+strings.Repeat("0", 32), nil, nil, nil); code != 404 {
		t.Errorf("unknown update: %d", code)
	}
	for _, p := range []string{"/v1/device/updates/" + uid, "/v1/device/lights", "/v1/device/channel"} {
		if code := e.do(e.client(nil), "GET", p, nil, nil, nil); code != 401 {
			t.Errorf("%s without a certificate: %d", p, code)
		}
	}

	// Renewal keeps the identity.
	_, csr, _ := pki.NewCSR(cert.PrivateKey.(*ecdsa.PrivateKey), "x")
	var rr wire.RenewResponse
	if code := e.do(c, "POST", "/v1/renew", wire.RenewRequest{CSR: string(csr)}, nil, &rr); code != 200 {
		t.Fatalf("renew: %d", code)
	}
	if cs, err := pki.ParseCerts([]byte(rr.Chain)); err != nil {
		t.Error(err)
	} else if _, got, _ := wire.ParseIdentityURI(cs[0], wire.KindDevice); got != id {
		t.Errorf("renewed for %s", got)
	}

	// Removed: the connection ends, and a new one is refused.
	if err := st.Revoke(ctx, id); err != nil {
		t.Fatal(err)
	}
	e.srv.Hub.Kick(id)
	var last wire.Envelope
	if wsjson.Read(ctx, ws, &last) == nil {
		t.Error("still connected")
	}
	if code := e.do(c, "GET", "/v1/device/lights", nil, nil, nil); code != 403 {
		t.Errorf("after removal: %d", code)
	}
}

// Only phones can join here.
func TestOnlyPhones(t *testing.T) {
	e := newEnv(t)
	key, _ := pki.GenerateKey()
	_, csr, _ := pki.NewCSR(key, "x")
	if code := e.do(e.client(nil), "POST", "/v1/enroll", wire.EnrollRequest{Kind: "other", CSR: string(csr)}, nil, nil); code != 400 {
		t.Errorf("another kind: %d", code)
	}
}

func TestEnrollmentCap(t *testing.T) {
	e := newEnv(t)
	anon := e.client(nil)
	for i := 0; i <= api.MaxPendingEnrollments; i++ {
		key, _ := pki.GenerateKey()
		_, csr, _ := pki.NewCSR(key, "x")
		code := e.do(anon, "POST", "/v1/enroll", wire.EnrollRequest{Kind: "device", CSR: string(csr)}, nil, nil)
		want := http.StatusAccepted
		if i == api.MaxPendingEnrollments {
			want = http.StatusTooManyRequests
		}
		if code != want {
			t.Fatalf("request %d: %d, want %d", i, code, want)
		}
	}
}

func TestLights(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	cert, id := e.enroll()
	c := e.client(&cert)
	var st lights.State
	if code := e.do(c, "GET", "/v1/device/lights", nil, nil, &st); code != 200 || st.Available || st.Presets == nil {
		t.Fatalf("without lights: %d %+v", code, st)
	}
	fake, ha := lightstest.New(t)
	e.srv.Lights = &lights.Service{Store: e.srv.Store, HTTP: lights.NewHTTPClient(""), AllowHTTP: true}
	if e.do(c, "GET", "/v1/device/lights", nil, nil, &st); st.Available || st.Problem != "Lights not configured" || len(st.Presets) != 3 {
		t.Fatalf("not set up: %+v", st)
	}
	if err := e.srv.Lights.SetConnection(ctx, "tester", ha.URL, "good"); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.Lights.SetDevice(ctx, "tester", id, "light.living_room", "", ""); err != nil {
		t.Fatal(err)
	}
	if e.do(c, "GET", "/v1/device/lights", nil, nil, &st); !st.Available || st.Room != "Living room" || st.Brightness != 70 {
		t.Fatalf("state: %+v", st)
	}
	if code := e.do(c, "POST", "/v1/device/lights", lights.Command{Action: "preset", Preset: "Relax"}, nil, &st); code != 200 || !st.Available {
		t.Errorf("preset: %d %+v", code, st)
	}
	if got := fake.Took(); got != `turn_on {"brightness_pct":40,"color_temp_kelvin":2700,"entity_id":"light.living_room"}` {
		t.Errorf("sent %s", got)
	}
	if code := e.do(c, "POST", "/v1/device/lights", map[string]any{"action": "off", "entity_id": "light.kitchen"}, nil, nil); code != 400 {
		t.Errorf("a command with another light: %d", code)
	}
	if fake.Took() != "" {
		t.Error("it reached Home Assistant")
	}
	ha.Close()
	if e.do(c, "GET", "/v1/device/lights", nil, nil, &st); st.Available || st.Problem != "Check Home Assistant" || len(st.Presets) != 3 {
		t.Errorf("Home Assistant down: %+v", st)
	}
}

func TestFavorites(t *testing.T) {
	e := newEnv(t)
	cert, id := e.enroll()
	c := e.client(&cert)
	add := favorites.Command{Do: "add", URI: "spotify:playlist:ExamplePlaylist0000001", Name: "Christmas"}
	if code := e.do(c, "POST", "/v1/device/favorites", add, nil, nil); code != 404 {
		t.Errorf("without favorites: %d", code)
	}
	var problem error
	e.srv.Favorites = func(_ context.Context, device string, got favorites.Command) (wire.SettingsSet, error) {
		if device != id || got.Do != add.Do || got.URI != add.URI || got.Name != add.Name {
			t.Errorf("%s %+v", device, got)
		}
		return wire.SettingsSet{Version: 7, Settings: json.RawMessage(`{"home":{}}`)}, problem
	}
	var set wire.SettingsSet
	if code := e.do(c, "POST", "/v1/device/favorites", add, nil, &set); code != 200 || set.Version != 7 || string(set.Settings) != `{"home":{}}` {
		t.Errorf("%d %+v", code, set)
	}
	for err, want := range map[error]int{favorites.ErrFull: 409, favorites.ErrInvalid: 400, errors.New("disk"): 500} {
		problem = err
		if code := e.do(c, "POST", "/v1/device/favorites", add, nil, nil); code != want {
			t.Errorf("%v: %d", err, code)
		}
	}
	if code := e.do(c, "POST", "/v1/device/favorites", map[string]any{"do": "add", "device": "another"}, nil, nil); code != 400 {
		t.Errorf("unknown field: %d", code)
	}
	if code := e.do(e.client(nil), "POST", "/v1/device/favorites", add, nil, nil); code != 401 {
		t.Errorf("without a certificate: %d", code)
	}
}
