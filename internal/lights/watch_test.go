package lights

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type testPhones struct{ sent chan string }

func (p testPhones) ConnectedIDs() []string { return []string{"other", "mine", "unset"} }
func (p testPhones) Notify(id, typ string, body any) {
	b, _ := json.Marshal(body)
	p.sent <- id + "/" + typ + "/" + string(b)
}

func TestRoomSubscription(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s := newService(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/websocket" {
			http.NotFound(w, r)
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.CloseNow()
		var auth, sub map[string]any
		if wsjson.Write(ctx, ws, map[string]string{"type": "auth_required"}) != nil ||
			wsjson.Read(ctx, ws, &auth) != nil || auth["access_token"] != "test" ||
			wsjson.Write(ctx, ws, map[string]string{"type": "auth_ok"}) != nil ||
			wsjson.Read(ctx, ws, &sub) != nil || sub["event_type"] != "state_changed" {
			t.Error("handshake failed")
			return
		}
		for _, msg := range []string{
			`{"type":"result","id":1,"success":true}`,
			`{"type":"event","id":1,"event":{"data":{"entity_id":"light.hall","new_state":{"entity_id":"light.hall","state":"on","attributes":{"brightness":178,"private":"secret"}}}}}`,
		} {
			if err := ws.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
				t.Error(err)
			}
		}
		_, _, _ = ws.Read(ctx)
	}))
	defer ts.Close()
	c := connection{URL: ts.URL, Token: "test"}
	for key, v := range map[string]any{keyHA: c, keyDevice + "mine": Device{Room: "light.hall", Script: "script.secret"},
		keyDevice + "other": Device{Room: "light.den"}} {
		b, _ := json.Marshal(v)
		if err := s.Store.SetKV(ctx, key, string(b)); err != nil {
			t.Fatal(err)
		}
	}
	p := testPhones{make(chan string, 4)}
	done := make(chan error, 1)
	go func() { done <- s.subscribe(ctx, c, p) }()
	select {
	case got := <-p.sent:
		if !strings.HasPrefix(got, "mine/lights.state/") || strings.Contains(got, "secret") ||
			!strings.Contains(got, `"brightness_pct":70`) || !s.live.Load() {
			t.Error(got)
		}
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal("no state")
	}
	cancel()
	<-done
	if len(p.sent) != 0 || s.live.Load() {
		t.Fatal("unexpected recipient or stale subscription")
	}
}
