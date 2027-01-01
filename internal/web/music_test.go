package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"presto-shared/wire"
)

// connect is a phone coming online. The caller answers what it is sent.
func (s *site) connect(id string) *websocket.Conn {
	s.t.Helper()
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ws, err := websocket.Accept(w, r, nil); err == nil {
			s.api.Hub.Serve(context.WithoutCancel(r.Context()), id, ws)
		}
	}))
	s.t.Cleanup(hub.Close)
	ws, _, err := websocket.Dial(context.Background(), hub.URL, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { ws.CloseNow() })
	for i := 0; !s.api.Hub.Online(id); i++ {
		if i == 200 {
			s.t.Fatal("not connected")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return ws
}

func TestMusicSignIn(t *testing.T) {
	s := newSite(t)
	// Without a login: the way back from Spotify works, the rest doesn't.
	if code, _, body := s.get("/music/callback?code=x&state=y"); code != 200 || !strings.Contains(body, `src="/music.js" data-client-id="testapp"`) || strings.Contains(body, devID) {
		t.Errorf("callback: %d", code)
	}
	post := func() (int, string, string) {
		r, err := s.c.Post(s.ts.URL+"/device/"+devID+"/music", "application/json", strings.NewReader(`{"client_id":"c","refresh_token":"SECRET"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b := make([]byte, 4096)
		n, _ := r.Body.Read(b)
		return r.StatusCode, string(b[:n]), r.Request.URL.Path
	}
	if _, _, path := post(); path != "/login" {
		t.Errorf("sign-in without a login went to %s", path)
	}
	s.login()
	r, err := s.c.Get(s.ts.URL + "/device/" + devID + "/music")
	if err != nil || r.StatusCode != http.StatusOK || !strings.Contains(r.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatalf("page: %v %v", r, err)
	}
	r.Body.Close()
	if _, _, body := s.get("/device/" + devID + "/music"); !strings.Contains(body, `data-device="`+devID+`"`) ||
		!strings.Contains(body, `data-client-id="testapp"`) || strings.Contains(body, "not set up") {
		t.Error("no sign-in button, or without the app's ID")
	}
	if code, body, _ := post(); code != http.StatusBadGateway || !strings.Contains(body, "offline") {
		t.Errorf("offline phone: %d %s", code, body)
	}
	if _, _, log := s.get("/log"); strings.Contains(log, "SECRET") {
		t.Error("token in the change log")
	}

	status := func(at time.Time, unlock bool) string {
		t.Helper()
		if err := s.st.SaveStatus(context.Background(), devID, fmt.Sprintf(
			`{"music":{"signed_in":true,"signed_in_at":%q},"security":{"oem_unlock_allowed":%t}}`, at.Format(time.RFC3339), unlock)); err != nil {
			t.Fatal(err)
		}
		_, _, tab := s.get("/device/" + devID + "/settings?tab=music")
		_, _, body := s.get("/device/" + devID)
		return body + tab
	}
	if b := status(time.Now(), true); !strings.Contains(b, "Signed in until") || strings.Contains(b, "Sign in again") || strings.Contains(b, "never lock") {
		t.Error("fresh sign-in shown wrong")
	}
	if b := status(time.Now().AddDate(0, 0, -160), false); !strings.Contains(b, "Sign in again before then") || !strings.Contains(b, "never lock") {
		t.Error("no warning 20 days before the end, or for a blocked unlock")
	}
	if b := status(time.Now().AddDate(0, 0, -200), true); !strings.Contains(b, "The sign-in has ended") || strings.Contains(b, "Spotify connected") {
		t.Error("an expired sign-in counts as valid")
	}
	if err := s.st.SaveStatus(context.Background(), devID, `{"music":{"signed_in":true,"signed_in_at":"2026-12-16T15:43:00Z",
		"last_start":{"at":"2026-12-16T16:00:00Z","result":"playing","step":"x","after_ms":4500,"why":"","trouble":""},
		"last_failure":{"at":"2026-12-16T15:45:00Z","result":"failed","step":"connecting to Spotify","after_ms":30000,"why":"no music after 30 s","trouble":"<b>x"}}}`); err != nil {
		t.Fatal(err)
	}
	if _, _, b := s.get("/device/" + devID + "/settings?tab=music"); !strings.Contains(b, "Playback started successfully at ") || !strings.Contains(b, "after 4.5 s.</p>") ||
		!strings.Contains(b, "Playback failed at ") || !strings.Contains(b, "after 30.0 s, at the step “connecting to Spotify”. no music after 30 s. Last error seen: &lt;b&gt;x.") {
		t.Error("the music report isn't shown")
	}
}

// Without a Spotify app in the configuration both pages say so and load no script.
func TestMusicWithoutApp(t *testing.T) {
	s := newSite(t)
	s.srv.SpotifyClientID = ""
	s.login()
	for _, path := range []string{"/device/" + devID + "/music", "/music/callback?code=x&state=y"} {
		if code, _, body := s.get(path); code != 200 || !strings.Contains(body, "not set up") ||
			strings.Contains(body, "music.js") || strings.Contains(body, "<button id=\"start\"") {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
}

func TestMusicSignOut(t *testing.T) {
	s := newSite(t)
	ctx, path := context.Background(), "/device/"+devID+"/music-signout"
	if _, at, _ := s.post(path); at != "/login" {
		t.Errorf("sign-out without a login went to %s", at)
	}
	s.login()
	button := func(music string) bool {
		t.Helper()
		if err := s.st.SaveStatus(ctx, devID, `{"music":`+music+`}`); err != nil {
			t.Fatal(err)
		}
		_, _, b := s.get("/device/" + devID + "/music")
		return strings.Contains(b, `href="`+path+`"`)
	}
	if button(`{"signed_in":false}`) {
		t.Error("a button on a phone without a sign-in")
	}
	if !button(`{"signed_in":false,"signed_in_at":"2026-01-01T00:00:00Z"}`) || !button(`{"signed_in":true,"signed_in_at":"2026-12-28T00:00:00Z"}`) {
		t.Error("no button, though the phone holds a sign-in")
	}
	if _, at, b := s.get(path); at != path || !strings.Contains(b, `action="`+path+`"`) || !strings.Contains(b, "Manage apps") {
		t.Errorf("no question before signing out: at %s", at)
	}
	if _, at, b := s.post(path); at != "/device/"+devID+"/settings" || !strings.Contains(b, "still signed in to Spotify") {
		t.Errorf("offline phone: at %s", at)
	}

	ws := s.connect(devID)
	for _, ok := range []bool{false, true} {
		got := make(chan string, 1)
		go func() {
			var env wire.Envelope
			if err := wsjson.Read(ctx, ws, &env); err != nil {
				got <- err.Error()
				return
			}
			ack, _ := wire.NewEnvelope(wire.TypeAck, wire.Ack{Ref: env.ID, OK: ok})
			_ = wsjson.Write(ctx, ws, ack)
			got <- env.Type
		}()
		_, _, b := s.post(path)
		if typ := <-got; typ != "music.signout" {
			t.Errorf("the phone got %q", typ)
		}
		if strings.Contains(b, "The phone is signed out of Spotify.") != ok || strings.Contains(b, "did not sign out") == ok {
			t.Errorf("answer %t shown wrong", ok)
		}
		if _, _, log := s.get("/log"); strings.Contains(log, "Signed out of Spotify") != ok {
			t.Errorf("answer %t: change log wrong", ok)
		}
	}
}
