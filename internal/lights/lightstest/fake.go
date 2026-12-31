// Package lightstest has a fake Home Assistant for tests.
package lightstest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Fake is a Home Assistant with a Hue room of three lights and a group.
type Fake struct {
	mu     sync.Mutex
	calls  []string
	states map[string]map[string]any
}

// New starts one. Its token is "good".
func New(t testing.TB) (*Fake, *httptest.Server) {
	f := &Fake{states: map[string]map[string]any{
		"light.living_room": {"friendly_name": "Living room", "is_hue_group": true, "hue_type": "room",
			"lights": []any{"Lamp 1", "Lamp 2", "Lamp 3"}, "brightness": 178.0, "color_mode": "color_temp", "color_temp_kelvin": 2700.0},
		"light.lamp_1":     {"friendly_name": "Lamp 1"},
		"light.lamp_2":     {"friendly_name": "Lamp 2"},
		"light.lamp_3":     {"friendly_name": "Lamp 3"},
		"light.kitchen":    {"friendly_name": "Kitchen", "entity_id": []any{"light.k1"}, "rgb_color": []any{255.0, 0.0, 0.0}, "color_mode": "xy", "brightness": 255.0},
		"script.adapt":      {"friendly_name": "Restore lights"},
		"switch.garage":    {"friendly_name": "Garage door"},
		"light.lonely_one": {"friendly_name": "Lonely"},
	}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(401)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		state := func(id string) map[string]any {
			on := "on"
			if id == "light.kitchen" {
				on = "off"
			}
			return map[string]any{"entity_id": id, "state": on, "attributes": f.states[id]}
		}
		switch {
		case r.URL.Path == "/api/":
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "API running."})
		case r.URL.Path == "/api/states":
			var all []any
			for id := range f.states {
				all = append(all, state(id))
			}
			_ = json.NewEncoder(w).Encode(all)
		case strings.HasPrefix(r.URL.Path, "/api/states/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/states/")
			if f.states[id] == nil {
				w.WriteHeader(404)
				return
			}
			_ = json.NewEncoder(w).Encode(state(id))
		case strings.HasPrefix(r.URL.Path, "/api/services/light/"), r.URL.Path == "/api/services/script/turn_on":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			out, _ := json.Marshal(b)
			f.calls = append(f.calls, strings.TrimPrefix(r.URL.Path, "/api/services/light/")+" "+string(out))
			_, _ = w.Write([]byte("[]"))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(ts.Close)
	return f, ts
}

// Took returns the light service calls since the last time, one a line.
func (f *Fake) Took() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := strings.Join(f.calls, "\n")
	f.calls = nil
	return s
}
