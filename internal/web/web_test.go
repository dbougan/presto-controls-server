package web

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"presto-controls-server/internal/api"
	"presto-controls-server/internal/hub"
	"presto-controls-server/internal/lights"
	"presto-controls-server/internal/lights/lightstest"
	"presto-controls-server/internal/ops"
	"presto-controls-server/internal/store"
	"presto-shared/login"
	"presto-shared/wire"
)

const devID = "0123456789abcdef0123456789abcdef"

type site struct {
	t   *testing.T
	db  string
	st  *store.Store
	ts  *httptest.Server
	c   *http.Client
	api *api.Server
	srv *Server
}

func newSite(t *testing.T) *site {
	t.Helper()
	ctx, dir := context.Background(), t.TempDir()
	st, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelError}))
	srv := &api.Server{Store: st, Hub: hub.New(st, log), UpdatesDir: filepath.Join(dir, "updates"), Log: log}
	web := &Server{Ops: ops.Ops{Srv: srv}, Log: log, SpotifyClientID: "testapp"}
	ts := httptest.NewTLSServer(web.Handler())
	t.Cleanup(ts.Close)
	if err := st.PutIdentity(ctx, store.Identity{ID: devID, Kind: wire.KindDevice, Name: "hall <b>phone</b>",
		NotAfter: time.Now().Add(time.Hour), CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveStatus(ctx, devID, `{"power":{"battery_pct":79},"versions":{"os":"v1"}}`); err != nil {
		t.Fatal(err)
	}
	c := ts.Client()
	c.Jar, _ = cookiejar.New(nil)
	return &site{t, filepath.Join(dir, "t.db"), st, ts, c, srv, web}
}

func (s *site) do(req *http.Request) (int, string, string) {
	s.t.Helper()
	res, err := s.c.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if ct := res.Header.Get("Content-Type"); res.Request.URL.Path != "/style.css" && res.StatusCode < 500 &&
		strings.Contains(string(b), "<html") && !strings.HasPrefix(ct, "text/html") {
		s.t.Errorf("%s: content type %q", req.URL.Path, ct)
	}
	return res.StatusCode, res.Request.URL.Path, string(b)
}

func (s *site) get(path string) (int, string, string) {
	s.t.Helper()
	req, _ := http.NewRequest("GET", s.ts.URL+path, nil)
	return s.do(req)
}

func (s *site) post(path string, kv ...string) (int, string, string) {
	s.t.Helper()
	f := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		f.Set(kv[i], kv[i+1])
	}
	req, _ := http.NewRequest("POST", s.ts.URL+path, strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return s.do(req)
}

func (s *site) login() string {
	s.t.Helper()
	pw, err := AddAdmin(context.Background(), s.st, "tester")
	if err != nil {
		s.t.Fatal(err)
	}
	if code, path, _ := s.post("/login", "name", "tester", "password", pw); code != 200 || path != "/" {
		s.t.Fatalf("login: %d at %s", code, path)
	}
	return pw
}

func TestNeedsLogin(t *testing.T) {
	s := newSite(t)
	for _, p := range []string{"/", "/log", "/account", "/account/password", "/server", "/lights/connection", "/enroll", "/enroll/x", "/enroll/x/reject",
		"/updates", "/updates/upload", "/updates/x/install", "/device/" + devID, "/device/" + devID + "/settings?tab=lights", "/device/" + devID + "/offline",
		"/device/" + devID + "/playlist", "/device/" + devID + "/revoke", "/device/" + devID + "/music-signout"} {
		if _, path, body := s.get(p); path != "/login" || strings.Contains(body, "phone") {
			t.Errorf("%s without a login landed on %s", p, path)
		}
	}
	s.post("/device/"+devID+"/rename", "name", "changed")
	if i, _ := s.st.GetIdentity(context.Background(), devID); i.Name == "changed" {
		t.Error("renamed without a login")
	}
	if code, _, _ := s.post("/login", "name", "nobody", "password", "wrong"); code != 401 {
		t.Errorf("wrong login: %d", code)
	}
	if code, _, _ := s.post("/login", "name", strings.Repeat("x", 5000), "password", "wrong"); code != 401 {
		t.Errorf("junk name: %d", code)
	}
}

func TestLockout(t *testing.T) {
	s := newSite(t)
	pw, _ := AddAdmin(context.Background(), s.st, "tester")
	for range login.MaxFailures {
		s.post("/login", "name", "tester", "password", "wrong")
	}
	if code, _, body := s.post("/login", "name", "tester", "password", pw); code != 401 || !strings.Contains(body, "Too many") {
		t.Errorf("not locked out: %d", code)
	}
}

func TestPagesAndActions(t *testing.T) {
	ctx := context.Background()
	s := newSite(t)
	s.login()
	if _, err := s.st.AddAlert(ctx, store.Alert{DeviceID: devID, Severity: "critical", Text: "sample alert", RaisedAt: time.Now()}, false); err != nil {
		t.Fatal(err)
	}
	_, _, body := s.get("/")
	for _, want := range []string{"hall &lt;b&gt;phone", "Sample alert", "Critical", "Waiting for first report", "79%"} {
		if !strings.Contains(body, want) {
			t.Errorf("home lacks %q", want)
		}
	}
	if code, _, css := s.get("/style.css"); code != 200 || css == "" {
		t.Error("no stylesheet")
	}

	dev := "/device/" + devID
	if code, _, body := s.post(dev+"/settings", "home_title", "Living <Room>"); code != 200 || !strings.Contains(body, `value="Living &lt;Room&gt;"`) {
		t.Errorf("settings: %d", code)
	}
	ds, _ := s.st.GetDeviceState(ctx, devID)
	if ops.HomeTitle(ds.SettingsJSON) != "Living <Room>" {
		t.Errorf("stored %s", ds.SettingsJSON)
	}
	if _, _, body := s.post(dev+"/settings", "home_title", strings.Repeat("x", 31)); !strings.Contains(body, `role="alert"`) || !strings.Contains(body, strings.Repeat("x", 31)) {
		t.Error("bad settings gave no error")
	}
	if after, _ := s.st.GetDeviceState(ctx, devID); after.SettingsJSON != ds.SettingsJSON {
		t.Error("bad settings were stored")
	}

	// Every action ends on a page that can be reloaded.
	if _, path, body := s.post(dev+"/rename", "name", "Hall"); path != dev+"/settings" || !strings.Contains(body, `class="note success"`) {
		t.Errorf("after renaming: %s", path)
	}
	if _, _, body := s.get(dev + "/settings"); strings.Contains(body, `class="note success"`) || !strings.Contains(body, `value="Hall"`) {
		t.Error("the notice stays, or the name is missing")
	}
	for p, want := range map[string]string{dev + "/settings": dev + "/settings", dev + "/rename": dev,
		"/enroll/x/approve": "/", "/updates/x/install": "/updates", "/logout": "/"} {
		if code, path, _ := s.get(p); code != 200 || path != want {
			t.Errorf("GET %s: %d at %s", p, code, path)
		}
	}
	if err := s.st.AddEvent(ctx, devID, "crash_loop", "critical", `{"crashes":6,"trace":"at <x>"}`); err != nil {
		t.Fatal(err)
	}
	if _, _, body := s.get(dev); !strings.Contains(body, "restarted itself: 6 crashes in 10 minutes") || !strings.Contains(body, "at &lt;x&gt;") {
		t.Error("the crash report isn't shown")
	}
	if _, _, body := s.get("/log"); !strings.Contains(body, "Renamed to Hall") || !strings.Contains(body, "tester") {
		t.Error("change log is incomplete")
	}
	s.post(dev + "/revoke")
	if i, _ := s.st.GetIdentity(ctx, devID); i.Revoked {
		t.Error("revoked without confirmation")
	}
	s.post(dev+"/revoke", "confirm", "yes")
	if i, _ := s.st.GetIdentity(ctx, devID); !i.Revoked {
		t.Error("not revoked")
	}
}

func TestCrossSite(t *testing.T) {
	s := newSite(t)
	s.login()
	req, _ := http.NewRequest("POST", s.ts.URL+"/device/"+devID+"/rename", strings.NewReader("name=changed"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if code, _, _ := s.do(req); code != 403 {
		t.Errorf("cross-site POST: %d", code)
	}
	if i, _ := s.st.GetIdentity(context.Background(), devID); i.Name == "changed" {
		t.Error("cross-site POST worked")
	}
}

func TestPasswordAndLogout(t *testing.T) {
	s := newSite(t)
	pw := s.login()
	const next = "a longer new password"
	if _, _, body := s.post("/account", "old", pw, "new", next, "again", next); !strings.Contains(body, "Password changed") {
		t.Fatal("password not changed")
	}
	if _, path, _ := s.get("/log"); path != "/log" {
		t.Error("logged out by the password change")
	}
	s.post("/logout")
	if _, path, _ := s.get("/"); path != "/login" {
		t.Error("still logged in")
	}
	if code, _, _ := s.post("/login", "name", "tester", "password", pw); code != 401 {
		t.Error("the old password still works")
	}
	if _, path, _ := s.post("/login", "name", "tester", "password", next); path != "/" {
		t.Error("the new password doesn't work")
	}
}

func (s *site) upload(files map[string]string) string {
	s.t.Helper()
	var z, b bytes.Buffer
	zw := zip.NewWriter(&z)
	for n, c := range files {
		w, _ := zw.Create(n)
		_, _ = io.WriteString(w, c)
	}
	zw.Close()
	mw := multipart.NewWriter(&b)
	fw, _ := mw.CreateFormFile("file", "x.zip")
	_, _ = fw.Write(z.Bytes())
	mw.Close()
	req, _ := http.NewRequest("POST", s.ts.URL+"/updates", &b)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	_, _, body := s.do(req)
	return body
}

func TestUpdates(t *testing.T) {
	ctx := context.Background()
	s := newSite(t)
	ota := map[string]string{"META-INF/com/android/metadata": "ota-type=AB\npost-build-incremental=2026121510\n"}
	s.upload(ota)
	if us, _ := s.st.ListUpdates(ctx); len(us) != 0 {
		t.Fatal("uploaded without a login")
	}
	s.login()
	for _, c := range []struct {
		files map[string]string
		want  string
	}{
		{ota, "Uploaded 2026121510"},
		{map[string]string{"META-INF/com/android/metadata": "ota-type=AB\n"}, "no build number"},
		{map[string]string{"AndroidManifest.xml": "x"}, "not a system update"},
	} {
		if body := s.upload(c.files); !strings.Contains(body, c.want) {
			t.Errorf("no %q after uploading %v", c.want, c.files)
		}
	}
	us, _ := s.st.ListUpdates(ctx)
	if len(us) != 1 || us[0].Version != "2026121510" || us[0].Kind != wire.UpdateOS {
		t.Fatalf("stored %+v", us)
	}
	dir := filepath.Join(filepath.Dir(s.db), "updates")
	if es, _ := os.ReadDir(dir); len(es) != 1 {
		t.Errorf("%d files left, want 1", len(es))
	}
	if _, _, body := s.post("/updates/"+us[0].ID+"/install", "device", devID); !strings.Contains(body, "offline") {
		t.Error("no word about the phone being offline")
	}
	if err := s.st.SaveStatus(ctx, devID, `{"update":{"kind":"os","version":"77","phase":"failed","error":"too <old>"}}`); err != nil {
		t.Fatal(err)
	}
	if _, _, body := s.get("/updates"); !strings.Contains(body, "System 77") || !strings.Contains(body, "too &lt;old&gt;") {
		t.Error("the phone's update state is missing")
	}
	if err := s.st.SaveStatus(ctx, devID, `{"update":{"kind":"os","version":"78","phase":"installing","progress":40}}`); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/updates", "/device/" + devID} {
		if _, _, body := s.get(path); !strings.Contains(body, "78: installing, 40%") {
			t.Errorf("%s does not show how far the update is", path)
		}
	}
	for _, u := range us {
		s.post("/updates/" + u.ID + "/delete")
	}
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Error("files left after deleting")
	}
}

func TestLightsSettings(t *testing.T) {
	s := newSite(t)
	s.api.Lights = &lights.Service{Store: s.st, HTTP: lights.NewHTTPClient(""), AllowHTTP: true}
	fake, ha := lightstest.New(t)
	s.login()
	set := "/device/" + devID + "/settings"
	if _, _, body := s.get(set + "?tab=lights"); !strings.Contains(body, "First connect to Home Assistant") {
		t.Fatal("no connection form")
	}
	if _, _, body := s.get("/device/" + devID); !strings.Contains(body, "Choose a room") {
		t.Error("overview doesn't say lights aren't set up")
	}
	if _, path, body := s.post("/lights/connection", "device", devID, "address", ha.URL, "token", "bad"); path != "/lights/connection" || !strings.Contains(body, "refused the token") ||
		!strings.Contains(body, ha.URL) || strings.Contains(body, `"bad"`) {
		t.Errorf("bad token: %s", path)
	}
	if _, _, body := s.post("/lights/connection", "device", devID, "address", ha.URL, "token", "good"); !strings.Contains(body, "Connected") ||
		!strings.Contains(body, `<option value="light.living_room">Living room</option>`) || strings.Contains(body, `value="good"`) {
		t.Error("connecting: no rooms, or the token is shown")
	}
	if _, _, body := s.post("/device/"+devID+"/lights", "room", "light.living_room", "presets", "Nope = white 50%"); !strings.Contains(body, `role="alert"`) ||
		!strings.Contains(body, "Nope = white 50%") {
		t.Error("bad presets: no error, or what was typed is lost")
	}
	if _, path, body := s.post("/device/"+devID+"/lights", "room", "light.living_room", "presets", "", "adaptive", "script.adapt"); path != set ||
		!strings.Contains(body, "Lights saved") || !strings.Contains(body, `value="light.living_room" selected`) || !strings.Contains(body, `value="script.adapt" selected`) || !strings.Contains(body, "Relax = white 2700 40%") {
		t.Errorf("saving: at %s", path)
	}
	if _, _, body := s.get("/device/" + devID); !strings.Contains(body, "Living room · On at 70% · 2700 K") {
		t.Error("overview doesn't show the lights")
	}
	if fake.Took() != "" {
		t.Error("the admin page changed the lights")
	}
	if _, _, body := s.get("/log"); !strings.Contains(body, "Home Assistant connection") || strings.Contains(body, `"good"`) {
		t.Error("change log: missing, or it holds the token")
	}
}
