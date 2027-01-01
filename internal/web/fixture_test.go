package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"presto-controls-server/internal/lights"
	"presto-controls-server/internal/store"
	"presto-shared/login"
	"presto-shared/wire"
)

// TestFixture isn't a test: scripts/fixture-server.sh runs it to look at the
// pages with the rooms of the design, and to compare them. It listens on
// FIXTURE, a local address, until it is stopped; nothing of it is in the server.
// Sign in as Derek with the password "fixture password".
func TestFixture(t *testing.T) {
	addr := os.Getenv("FIXTURE")
	if addr == "" {
		t.Skip("only for scripts/fixture-server.sh")
	}
	ctx, now := context.Background(), time.Now()
	s := newSite(t)
	s.api.DiskFree = func() (int64, int64, error) { return 64e9, 42e9, nil }
	h, err := login.HashPassword("fixture password", minPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.st.PutAdmin(ctx, "Derek", h); err != nil {
		t.Fatal(err)
	}
	s.exec(`DELETE FROM device_state; DELETE FROM identities`)

	rooms := []string{"Living Room", "Kitchen", "Bedroom", "Guest Bath"}
	var states []map[string]any
	for _, r := range rooms {
		id := strings.ReplaceAll(strings.ToLower(r), " ", "_")
		states = append(states, map[string]any{"entity_id": "light." + id, "state": "on", "attributes": map[string]any{
			"friendly_name": r, "is_hue_group": true, "brightness": 102, "color_mode": "color_temp", "color_temp_kelvin": 2700}},
			map[string]any{"entity_id": "script.restore_" + id, "state": "off", "attributes": map[string]any{"friendly_name": "Restore " + r + " lighting"}})
	}
	ha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/" || r.URL.Path == "/api/states" {
			var v any = states
			if r.URL.Path == "/api/" {
				v = map[string]string{}
			}
			_ = json.NewEncoder(w).Encode(v)
			return
		}
		for _, e := range states {
			if r.URL.Path == "/api/states/"+e["entity_id"].(string) {
				_ = json.NewEncoder(w).Encode(e)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ha.Close()
	// Called ha.home.lan on the pages, as in the design, but always the one above.
	s.api.Lights = &lights.Service{Store: s.st, AllowHTTP: true, HTTP: &http.Client{Transport: redirect(ha.Listener.Addr().String())}}
	if err := s.api.Lights.SetConnection(ctx, "Derek", "https://ha.home.lan", "secret"); err != nil {
		t.Fatal(err)
	}

	lists := [][2]string{{"Morning Jazz", ""}, {"Deep Focus", ""}, {"Wind Down", ""}, {"Dinner Party", ""}}
	for i := range lists { // playlists with the design's covers
		for n := 0; lists[i][1] == ""; n++ {
			if uri := fmt.Sprintf("spotify:playlist:ExamplePlaylist%07d", n); cover(uri) == fmt.Sprintf("cover%d", i) {
				lists[i][1] = uri
			}
		}
	}
	at := func(hour, minute, daysAgo int) time.Time {
		y, m, d := now.AddDate(0, 0, -daysAgo).Date()
		return time.Date(y, m, d, hour, minute, 0, 0, time.Local)
	}
	var ids []string
	for i, r := range rooms {
		id := []string{"2ad88c74", "d0139c52", "aa26317b", "8422b50f"}[i] + strings.Repeat("0", 24)
		ids = append(ids, id)
		if err := s.st.PutIdentity(ctx, store.Identity{ID: id, Kind: wire.KindDevice, Name: r, NotAfter: time.Date(2027, 7, 1, 12, 0, 0, 0, time.Local), CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		var settings struct {
			Home struct {
				Title string `json:"title"`
			} `json:"home"`
			Music struct {
				Playlists []map[string]string `json:"playlists"`
			} `json:"music"`
		}
		settings.Home.Title = r
		for _, l := range lists {
			settings.Music.Playlists = append(settings.Music.Playlists, map[string]string{"name": l[0], "uri": l[1]})
		}
		doc, _ := json.Marshal(settings)
		if _, err := s.st.SetSettings(ctx, id, string(doc)); err != nil {
			t.Fatal(err)
		}
		until := time.Date(2027, 6, 12, 12, 0, 0, 0, time.Local)
		status := fmt.Sprintf(`{"storage":{"free_bytes":%d,"total_bytes":128000000000},"power":{"battery_pct":%d,"temp_c":31,"charge_limit_pct":100,"on_battery":%t},
			"versions":{"os":%q},"music":{"signed_in":true,"signed_in_at":%q,"last_start":{"at":%q,"result":"playing","step":"","after_ms":1400}}}`,
			[]int64{91e9, 88e9, 93e9, 97e9}[i], []int{84, 96, 78, 62}[i], i == 3, []string{"20261231", "20261231", "20261228", "20261228"}[i],
			until.Add(-signInLasts).Format(time.RFC3339), at(9, 32, 0).Format(time.RFC3339))
		if err := s.st.SaveStatus(ctx, id, status); err != nil {
			t.Fatal(err)
		}
		slug := strings.ReplaceAll(strings.ToLower(r), " ", "_")
		if err := s.api.Lights.SetDevice(ctx, "Derek", id, "light."+slug, "Bright = white 4000 100%\nRelax = white 2700 40%\nNightlight = white 2000 5%", "script.restore_"+slug); err != nil {
			t.Fatal(err)
		}
		if i < 3 {
			ws := s.connect(id)
			go func() { // it takes whatever it is sent
				for {
					var env wire.Envelope
					_, b, err := ws.Read(ctx)
					if err != nil || json.Unmarshal(b, &env) != nil {
						return
					}
					ack, _ := wire.NewEnvelope(wire.TypeAck, wire.Ack{Ref: env.ID, OK: true})
					b, _ = json.Marshal(ack)
					_ = ws.Write(ctx, 1, b)
				}
			}()
		}
	}
	s.exec(`UPDATE identities SET last_seen=? WHERE id=?`, now.Add(-18*time.Minute-20*time.Second).Unix(), ids[3])
	if _, err := s.st.AddAlert(ctx, store.Alert{Key: "offline:" + ids[3], DeviceID: ids[3], Kind: "offline", Severity: wire.SeverityCritical, Text: "offline for 5 min"}, false); err != nil {
		t.Fatal(err)
	}
	s.exec(`UPDATE alerts SET raised_at=?`, now.Add(-13*time.Minute).Unix())
	if err := s.st.AddEnrollRequest(ctx, store.EnrollRequest{RequestID: "waiting", Kind: wire.KindDevice, IdentityID: "f42881c9" + strings.Repeat("0", 24),
		State: wire.EnrollPending, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.st.AddUpdate(ctx, store.Update{ID: "package", Kind: wire.UpdateOS, Version: "20261231", Size: 18e8}); err != nil {
		t.Fatal(err)
	}

	s.exec(`DELETE FROM audit; DELETE FROM events`)
	for _, a := range []struct {
		at                     time.Time
		action, device, detail string
	}{
		{at(18, 2, 1), "approve device", ids[3], "Guest Bath"},
		{at(20, 15, 1), "install update", ids[1], "os 20261231"},
		{at(9, 12, 0), "favorites", ids[2], "added Wind Down = https://open.spotify.com/playlist/ExamplePlaylist0000001, place 3 of 4"},
		{at(9, 41, 0), "lights", ids[0], `{"room":"light.living_room","presets":[{"name":"Relax","brightness_pct":40,"kelvin":2700}]}`},
	} {
		s.exec(`INSERT INTO audit(ts,who,action,device_id,detail) VALUES(?,?,?,?,?)`, a.at.Unix(), "Derek", a.action, a.device, a.detail)
	}
	for i, k := range []string{"update_installed", "disconnected", "connected"} {
		s.exec(`INSERT INTO events(device_id,ts,kind,severity,detail_json) VALUES(?,?,?,'info','{"version":"20261231"}')`, ids[0], at(9, []int{14, 32, 48}[i], 0).Unix(), k)
	}

	srv := &http.Server{Addr: addr, Handler: s.srv.Handler(), ReadHeaderTimeout: time.Minute, TLSConfig: s.ts.TLS.Clone()}
	t.Logf("https://%s, Derek / fixture password", addr)
	t.Fatal(srv.ListenAndServeTLS("", ""))
}

// redirect sends every request to one address, whatever its name says.
type redirect string

func (a redirect) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = "http", string(a)
	return http.DefaultTransport.RoundTrip(r)
}
