package web

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"presto-controls-server/internal/lights"
	"presto-controls-server/internal/lights/lightstest"
	"presto-controls-server/internal/ops"
	"presto-controls-server/internal/store"
	"presto-shared/wire"
)

func (s *site) exec(q string, args ...any) {
	s.t.Helper()
	db, err := sql.Open("sqlite", "file:"+s.db+"?_pragma=busy_timeout(5000)")
	if err != nil {
		s.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(q, args...); err != nil {
		s.t.Fatal(err)
	}
}

func (s *site) withLights() *lightstest.Fake {
	s.t.Helper()
	s.api.Lights = &lights.Service{Store: s.st, HTTP: lights.NewHTTPClient(""), AllowHTTP: true}
	fake, ha := lightstest.New(s.t)
	if err := s.api.Lights.SetConnection(context.Background(), "tester", ha.URL, "good"); err != nil {
		s.t.Fatal(err)
	}
	return fake
}

var (
	link   = regexp.MustCompile(`(?:href|src)="(/[^"#]*)`)
	inline = regexp.MustCompile(`(?i)\sstyle=|<style|\son[a-z]+=|<script>|(?:src|action)="https?:`)
)

// Every page reached from the menu: no broken links, and nothing that the
// page's policy blocks.
func TestEveryLink(t *testing.T) {
	ctx := context.Background()
	s := newSite(t)
	s.withLights()
	s.login()
	s.exec(`UPDATE identities SET last_seen=? WHERE id=?`, time.Now().Add(-time.Hour).Unix(), devID)
	s.post("/device/"+devID+"/favorites", "do", "add", "name", "Jazz", "link", "spotify:playlist:ExamplePlaylist0000001")
	s.upload(map[string]string{"META-INF/com/android/metadata": "post-build-incremental=2026121510\n"})
	for i := range 2 {
		if err := s.st.AddEnrollRequest(ctx, store.EnrollRequest{RequestID: fmt.Sprintf("req%d", i), Kind: wire.KindDevice,
			IdentityID: strings.Repeat(fmt.Sprint(i), 32), State: wire.EnrollPending, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	seen, todo := map[string]bool{}, []string{"/"}
	for len(todo) > 0 {
		p := strings.ReplaceAll(todo[0], "&amp;", "&")
		todo = todo[1:]
		if seen[p] {
			continue
		}
		seen[p] = true
		r, err := s.c.Get(s.ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
		csp := r.Header.Get("Content-Security-Policy")
		if strings.Contains(csp, "unsafe") || strings.Contains(csp, "connect-src") != (p == "/device/"+devID+"/music") {
			t.Errorf("%s: policy %s", p, csp)
		}
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") {
			continue
		}
		_, _, body := s.get(p)
		if m := inline.FindString(body); m != "" {
			t.Errorf("%s has %q, which the policy blocks", p, m)
		}
		if strings.Count(body, "<h1") != 1 && !strings.Contains(p, "tab=lights") { // that one has a hidden question too
			t.Errorf("%s: %d main headings", p, strings.Count(body, "<h1"))
		}
		for _, m := range link.FindAllStringSubmatch(body, -1) {
			todo = append(todo, m[1])
		}
	}
	for _, p := range []string{"/enroll/req1/reject", "/updates/upload", "/account/password", "/server", "/device/" + devID + "/revoke",
		"/device/" + devID + "/offline?again", "/device/" + devID + "/settings?tab=music", "/theme.js"} {
		if !seen[p] {
			t.Errorf("no way to %s", p)
		}
	}
}

func TestAssets(t *testing.T) {
	s := newSite(t)
	for p, want := range map[string]string{"/style.css": "text/css", "/theme.js": "text/javascript", "/lights.js": "text/javascript", "/fonts/Inter_400Regular.ttf": "font/ttf"} {
		r, err := s.c.Get(s.ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), want) {
			t.Errorf("%s: %d %s", p, r.StatusCode, r.Header.Get("Content-Type"))
		}
		req, _ := http.NewRequest("GET", s.ts.URL+p, nil)
		req.Header.Set("If-None-Match", r.Header.Get("ETag"))
		if r, err = s.c.Do(req); err != nil || r.StatusCode != http.StatusNotModified {
			t.Errorf("%s is sent again: %v %v", p, r.StatusCode, err)
		}
		r.Body.Close()
	}
}

func TestEnrollPages(t *testing.T) {
	ctx := context.Background()
	s := newSite(t)
	s.login()
	if _, _, body := s.get("/enroll"); !strings.Contains(body, "Start Presto on the new phone") {
		t.Error("no help without a request")
	}
	add := func(id string) {
		t.Helper()
		if err := s.st.AddEnrollRequest(ctx, store.EnrollRequest{RequestID: id, Kind: wire.KindDevice,
			IdentityID: "f42881c9" + strings.Repeat("0", 24), State: wire.EnrollPending, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	add("one")
	if _, path, body := s.get("/enroll"); path != "/enroll/one" || !strings.Contains(body, "f428-81c9-0000") {
		t.Errorf("a single request: at %s", path)
	}
	for _, kv := range [][]string{{"name", "Office"}, {"match", "yes"}, {"name", " ", "match", "yes"}, {"name", strings.Repeat("x", 61), "match", "yes"}} {
		_, _, body := s.post("/enroll/one/approve", kv...)
		if e, _ := s.st.GetEnrollRequest(ctx, "one"); !strings.Contains(body, `role="alert"`) || e.State != wire.EnrollPending {
			t.Errorf("%v: no error, or approved", kv)
		}
		if kv[0] == "name" && !strings.Contains(body, `value="`+kv[1]+`"`) {
			t.Errorf("%v: what was typed is lost", kv)
		}
	}
	add("two")
	if _, path, body := s.get("/enroll"); path != "/enroll" || !strings.Contains(body, "/enroll/one") || !strings.Contains(body, "/enroll/two") {
		t.Error("several requests aren't listed")
	}
	if _, path, body := s.post("/enroll/one/reject"); path != "/" || !strings.Contains(body, "Join request rejected") {
		t.Errorf("rejecting: at %s", path)
	}
	for _, p := range []string{"/enroll/one", "/enroll/one/reject"} {
		if _, path, body := s.get(p); path != "/" || !strings.Contains(body, "already rejected") {
			t.Errorf("%s: a stale request at %s", p, path)
		}
	}
	if _, path, body := s.post("/enroll/one/approve", "name", "Office", "match", "yes"); path != "/" || !strings.Contains(body, "already rejected") {
		t.Errorf("approving a stale request: at %s", path)
	}
}

func TestOfflineAndNotes(t *testing.T) {
	ctx := context.Background()
	s := newSite(t)
	s.login()
	s.exec(`UPDATE identities SET name='Guest Bath', last_seen=? WHERE id=?`, time.Now().Add(-18*time.Minute).Unix(), devID)
	for _, a := range []store.Alert{{DeviceID: devID, Kind: "hot", Severity: "warning", Text: "phone is hot"},
		{DeviceID: devID, Kind: "offline", Severity: "critical", Text: "offline for 5 min"}, {DeviceID: "server", Kind: "cert_expiry", Severity: "critical", Text: "server certificate expires"}} {
		if _, err := s.st.AddAlert(ctx, a, false); err != nil {
			t.Fatal(err)
		}
	}
	_, _, body := s.get("/")
	if n := strings.Count(body, "is offline."); n != 1 {
		t.Errorf("%d notes about the same phone being offline", n)
	}
	for _, want := range []string{"Last seen 18 minutes ago.", "Offline · 18 min", "/device/" + devID + "/offline", "Phone is hot.", "Warning", "Critical"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q", want)
		}
	}
	if strings.Index(body, "Server certificate expires") > strings.Index(body, "Phone is hot") {
		t.Error("a warning comes before what is critical")
	}
	if _, _, body := s.get("/device/" + devID); !strings.Contains(body, "Phone is hot.") || strings.Contains(body, "Server certificate") || !strings.Contains(body, "Last reported") {
		t.Error("the phone's page: its alert is missing, or another one is there")
	}
	if _, _, body := s.get("/device/" + devID + "/offline?again"); !strings.Contains(body, "Still offline") || !strings.Contains(body, "No other phone is online") {
		t.Error("checking again says nothing")
	}
	s.connect(devID)
	if _, path, body := s.get("/device/" + devID + "/offline?again"); path != "/device/"+devID || !strings.Contains(body, "back online") {
		t.Errorf("a phone that is back: at %s", path)
	}
}

func TestNames(t *testing.T) {
	ctx, dev := context.Background(), "/device/"+devID
	s := newSite(t)
	s.login()
	if _, path, body := s.post(dev+"/names", "name", " Kitchen ", "home_title", "Cook"); path != dev+"/settings" ||
		!strings.Contains(body, "Names saved.") || !strings.Contains(body, `value="Kitchen"`) || !strings.Contains(body, `id="preview-title">Cook<`) {
		t.Errorf("saving both: at %s", path)
	}
	// One bad field saves neither, and loses neither.
	for _, kv := range [][2]string{{"", "New"}, {"New", strings.Repeat("x", ops.MaxTitle+1)}} {
		_, _, body := s.post(dev+"/names", "name", kv[0], "home_title", kv[1])
		i, _ := s.st.GetIdentity(ctx, devID)
		d, _ := s.st.GetDeviceState(ctx, devID)
		if i.Name != "Kitchen" || ops.HomeTitle(d.SettingsJSON) != "Cook" {
			t.Errorf("%q: stored %q, %q", kv, i.Name, ops.HomeTitle(d.SettingsJSON))
		}
		if !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `name="name" value="`+kv[0]+`"`) || !strings.Contains(body, `value="`+kv[1]+`"`) {
			t.Errorf("%q: no error, or what was typed is lost", kv)
		}
	}
	s.post(dev+"/names", "name", "Kitchen", "home_title", "")
	if d, _ := s.st.GetDeviceState(ctx, devID); ops.HomeTitle(d.SettingsJSON) != "" {
		t.Error("the title can't be cleared")
	}
}

func TestLightsTab(t *testing.T) {
	ctx, dev := context.Background(), "/device/"+devID
	s := newSite(t)
	fake := s.withLights()
	s.login()
	const odd = "Odd = white 2345 7%\nFire = orange #ff0102 33%\n"
	if _, _, body := s.post(dev+"/lights", "room", "light.living_room", "adaptive", "script.adapt", "presets", odd); !strings.Contains(body, `data-kelvin="2345"`) ||
		!strings.Contains(body, `data-colors="orange #ff0102"`) || !strings.Contains(body, odd) || !strings.Contains(body, "7% · 2345 K") {
		t.Error("presets don't come back as they were saved")
	}
	// Typed, but not saved: text that can't be read stays, and only as text.
	if _, _, body := s.post(dev+"/lights", "room", "light.kitchen", "presets", "Nope = 5"); !strings.Contains(body, "data-broken") || !strings.Contains(body, "data-typed") ||
		!strings.Contains(body, "Nope = 5") || !strings.Contains(body, `value="light.kitchen" selected`) || strings.Contains(body, "<li class=\"item\" data-name=") {
		t.Error("bad text is lost, or hidden")
	}
	s.post(dev+"/lights", "room", "light.living_room", "adaptive", "script.adapt", "presets", " \n")
	if d, _ := s.api.Lights.DeviceSettings(ctx, devID); len(d.Presets) != len(lights.DefaultPresets) {
		t.Error("empty text doesn't bring the defaults back")
	}
	// Home Assistant is gone: what is set stays chosen, also after saving fails.
	s.exec(`UPDATE kv SET v=replace(v,'"good"','"gone"') WHERE k='lights.ha'`)
	for _, body := range []string{func() string { _, _, b := s.get(dev + "/settings?tab=lights"); return b }(),
		func() string {
			_, _, b := s.post(dev+"/lights", "room", "light.living_room", "adaptive", "script.adapt", "presets", odd)
			return b
		}()} {
		if !strings.Contains(body, "refused the token") || !strings.Contains(body, `value="light.living_room" selected>light.living_room (not found now)`) || !strings.Contains(body, `value="script.adapt" selected`) {
			t.Error("the chosen room or script is lost while Home Assistant is away")
		}
	}
	_, _, body := s.get("/server")
	if !strings.Contains(body, "Not connected") || !strings.Contains(body, "Try again") || strings.Contains(body, "gone") {
		t.Error("the Server page calls a refused token connected, or shows it")
	}
	if fake.Took() != "" {
		t.Error("a page changed the lights")
	}
}

func TestFavoritePages(t *testing.T) {
	dev := "/device/" + devID
	s := newSite(t)
	s.login()
	add := func(name string, n int) (string, string) {
		_, path, body := s.post(dev+"/favorites", "do", "add", "name", name, "link", fmt.Sprintf("https://open.spotify.com/playlist/ExamplePlaylist%07d", n))
		return path, body
	}
	for i := range 4 {
		add(fmt.Sprintf("List %d", i), i)
	}
	if path, body := add("Again", 2); path != dev+"/favorites" || !strings.Contains(body, "already in the list") || !strings.Contains(body, `value="Again"`) {
		t.Errorf("a playlist twice: at %s", path)
	}
	uri := "spotify:playlist:ExamplePlaylist0000003"
	pic := cover(uri)
	_, _, body := s.get(dev + "/settings?tab=music")
	if strings.Count(body, "On Home") != 3 || !strings.Contains(body, `class="album `+pic+`"`) {
		t.Error("not three on Home, or no cover")
	}
	if _, path, body := s.post(dev+"/favorites", "do", "up", "uri", uri); path != dev+"/settings" || !strings.Contains(body, `role="status">On Home · Saved.`) ||
		strings.Count(body, `class="album `+pic+`"`) < 1 || strings.Contains(body, `class="note success"`) {
		t.Errorf("after moving: at %s, or the row doesn't say so", path)
	}
	edit := dev + "/playlist?uri=" + uri
	if _, _, body := s.get(edit); !strings.Contains(body, `value="List 3"`) || !strings.Contains(body, `href="https://open.spotify.com/playlist/ExamplePlaylist0000003"`) {
		t.Error("the favorite can't be edited")
	}
	if _, _, body := s.post(dev+"/favorites", "do", "rename", "uri", uri, "name", strings.Repeat("x", 31)); !strings.Contains(body, "Edit favorite") || !strings.Contains(body, strings.Repeat("x", 31)) {
		t.Error("a bad name leaves the page, or is lost")
	}
	if _, _, body := s.post(dev+"/favorites", "do", "remove", "uri", uri); !strings.Contains(body, "Playlist removed.") {
		t.Error("no word about removing")
	}
	if _, path, body := s.get(edit); path != dev+"/settings" || !strings.Contains(body, "no longer in the list") {
		t.Errorf("editing a removed one: at %s", path)
	}
}

func TestUpdatePages(t *testing.T) {
	s := newSite(t)
	s.login()
	for _, v := range []string{"11", "22"} {
		s.upload(map[string]string{"META-INF/com/android/metadata": "post-build-incremental=" + v + "\n"})
	}
	s.exec(`UPDATE updates SET created_at=created_at-90000 WHERE version='11'`)
	us, _ := s.st.ListUpdates(context.Background())
	old := us[1].ID
	if _, _, body := s.get("/updates"); !strings.Contains(body, "Phones and system 22") || !strings.Contains(body, "/updates?package="+old) {
		t.Error("the newest package isn't chosen, or the older one can't be")
	}
	s.connect(devID)
	if _, _, body := s.get("/updates?package=" + old); !strings.Contains(body, "/updates/"+old+"/install?device="+devID) {
		t.Error("an older package can't be installed")
	}
	if _, _, body := s.get("/updates/" + old + "/install?device=" + devID); !strings.Contains(body, "Update hall &lt;b&gt;phone&lt;/b&gt;?") || !strings.Contains(body, `name="device" value="`+devID+`"`) {
		t.Error("no question before installing")
	}
	if code, _, _ := s.get("/updates/" + old + "/install?device=nobody"); code != 404 {
		t.Errorf("an unknown phone: %d", code)
	}
	if us, _ := s.st.ListUpdates(context.Background()); len(us) != 2 {
		t.Error("opening a page deleted something")
	}
}

func TestActivity(t *testing.T) {
	s := newSite(t)
	s.login()
	ctx := context.Background()
	_ = s.st.Audit(ctx, "tester", "favorites", devID, "added Wind = Down = https://open.spotify.com/playlist/ExamplePlaylist0000001, place 1 of 1")
	_ = s.st.Audit(ctx, "tester", "something <new>", devID, "raw <detail>")
	_, _, body := s.get("/log")
	for _, want := range []string{"Added Wind = Down to favorites", "Something &lt;new&gt;", "raw &lt;detail&gt;", "Signed in", "hall &lt;b&gt;phone", "/device/" + devID} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q", want)
		}
	}
	if _, _, body := s.get("/log?open=3"); strings.Count(body, "open>") != 1 {
		t.Error("the change that was asked for isn't open")
	}
	if _, _, body := s.get("/"); strings.Contains(body, "<h3>Signed in</h3>") || !strings.Contains(body, "Something &lt;new&gt;") {
		t.Error("the Devices page shows sign-ins, or not the latest change")
	}
}

func TestScene(t *testing.T) {
	for want, labels := range map[string][]string{
		"living": {"Living Room"}, "kitchen": {"kitchen-2"}, "bed": {"Guest bedroom"}, "bath": {"Guest Bath"},
		"plain": {"Kitchen & Living"},
	} {
		if got := sceneOf(labels...); got != want {
			t.Errorf("%v: %s", labels, got)
		}
	}
	if got := sceneOf("presto-client-01", "", "light.living_room"); got != "living" {
		t.Errorf("by its lights: %s", got)
	}
	if got := sceneOf("Hall", "Studio"); got != "plain" {
		t.Errorf("unknown: %s", got)
	}
}

func TestTimes(t *testing.T) {
	now := time.Date(2027, 1, 5, 9, 48, 0, 0, time.Local)
	for _, c := range []struct {
		back        time.Duration
		clock, long string
	}{
		{20 * time.Second, "9:47 am", "just now"}, {time.Minute, "9:47 am", "1 minute ago"}, {18 * time.Minute, "9:30 am", "18 minutes ago"},
		{20 * time.Hour, "Yesterday", "20 hours ago"}, {10 * 24 * time.Hour, "Dec 26", "10 days ago"}, {400 * 24 * time.Hour, "Dec 1, 2025", "400 days ago"},
	} {
		at := now.Add(-c.back)
		if got := clock(at, now); got != c.clock {
			t.Errorf("%v: %s", c.back, got)
		}
		if got := ago(&at, now, true); got != c.long {
			t.Errorf("%v: %s", c.back, got)
		}
	}
}
