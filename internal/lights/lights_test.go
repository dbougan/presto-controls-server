package lights

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"presto-controls-server/internal/lights/lightstest"
	"presto-controls-server/internal/store"
)

func newService(t *testing.T) *Service {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &Service{Store: st, HTTP: NewHTTPClient(""), AllowHTTP: true}
}

func TestLights(t *testing.T) {
	ctx := context.Background()
	f, ts := lightstest.New(t)
	s := newService(t)
	const dev = "0123"

	if st, err := s.State(ctx, dev); err != ErrNotSet || st.Available || len(st.Presets) != 4 {
		t.Fatalf("before setup: %+v %v", st, err)
	}
	if err := s.SetConnection(ctx, "tester", ts.URL, "bad"); err == nil || !strings.Contains(err.Error(), "refused the token") {
		t.Errorf("bad token: %v", err)
	}
	if err := s.SetConnection(ctx, "tester", "ftp://x", "good"); err == nil {
		t.Error("ftp accepted")
	}
	if err := s.SetConnection(ctx, "tester", ts.URL+"/", "good"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetConnection(ctx, "tester", ts.URL, ""); err != nil { // keeps the token
		t.Fatal(err)
	}
	if a, _ := s.Address(ctx); a != ts.URL {
		t.Errorf("address %q", a)
	}

	rooms, _, err := s.Choices(ctx)
	if err != nil || len(rooms) != 2 || rooms[0].Name != "Kitchen" || rooms[1].ID != "light.living_room" {
		t.Fatalf("rooms: %+v %v", rooms, err)
	}
	if err := s.SetDevice(ctx, "tester", dev, "light.lonely_one", "", ""); err == nil {
		t.Error("a single light accepted as a room")
	}
	if err := s.SetDevice(ctx, "tester", dev, "light.living_room", "Dim = white 2200 10%\nDisco = red blue 80%\nOne = #00ff00 40%", ""); err != nil {
		t.Fatal(err)
	}

	st, err := s.State(ctx, dev)
	if err != nil || !st.Available || st.Room != "Living room" || !st.On || st.Brightness != 70 || st.Kelvin != 2700 || len(st.Presets) != 3 {
		t.Fatalf("state: %+v %v", st, err)
	}

	for _, c := range []struct {
		cmd  Command
		want string
	}{
		{Command{Action: "off"}, `turn_off {"entity_id":"light.living_room"}`},
		{Command{Action: "on"}, `turn_on {"entity_id":"light.living_room"}`},
		{Command{Action: "set", Brightness: 40}, `turn_on {"brightness_pct":40,"entity_id":"light.living_room"}`},
		{Command{Action: "set", Color: "#FF8000"}, `turn_on {"entity_id":"light.living_room","rgb_color":[255,128,0]}`},
		{Command{Action: "preset", Preset: "Dim"}, `turn_on {"brightness_pct":10,"color_temp_kelvin":2200,"entity_id":"light.living_room"}`},
		{Command{Action: "preset", Preset: "One"}, `turn_on {"brightness_pct":40,"entity_id":"light.living_room","rgb_color":[0,255,0]}`},
		{Command{Action: "preset", Preset: "Disco"}, `turn_on {"brightness_pct":80,"entity_id":"light.lamp_1","rgb_color":[255,0,0]}
turn_on {"brightness_pct":80,"entity_id":"light.lamp_2","rgb_color":[0,51,255]}
turn_on {"brightness_pct":80,"entity_id":"light.lamp_3","rgb_color":[255,0,0]}`},
	} {
		if _, err := s.Do(ctx, dev, c.cmd); err != nil {
			t.Errorf("%+v: %v", c.cmd, err)
		}
		if got := f.Took(); got != c.want {
			t.Errorf("%+v:\n got %s\nwant %s", c.cmd, got, c.want)
		}
	}
	for _, bad := range []Command{{Action: "set"}, {Action: "set", Brightness: 101}, {Action: "set", Kelvin: 2700, Color: "#ffffff"},
		{Action: "set", Kelvin: 9000}, {Action: "set", Color: "red"}, {Action: "preset", Preset: "Nope"}, {Action: "explode"}} {
		if _, err := s.Do(ctx, dev, bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	if got := f.Took(); got != "" {
		t.Errorf("bad commands reached Home Assistant: %s", got)
	}

	// Another phone has no room: it can't touch these lights.
	if _, err := s.Do(ctx, "other", Command{Action: "off"}); err != ErrNotSet {
		t.Errorf("other phone: %v", err)
	}
	if err := s.SetDevice(ctx, "tester", "other", "light.kitchen", "", ""); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.State(ctx, "other"); st.On || st.Color != "#ff0000" || st.Brightness != 0 || len(st.Presets) != 4 {
		t.Errorf("kitchen: %+v", st)
	}
}

func TestPresets(t *testing.T) {
	text := FormatPresets(DefaultPresets)
	if text != "Bright = white 4000 100%\nRelax = white 2700 40%\nNightlight = white 2000 5%\nParty = magenta orange teal purple 70%\n" {
		t.Errorf("defaults: %q", text)
	}
	if ps, err := ParsePresets(text); err != nil || len(ps) != 4 || ps[2].Brightness != 5 || len(ps[3].Colors) != 4 {
		t.Errorf("round trip: %+v %v", ps, err)
	}
	if ps, err := ParsePresets("Odd = #A0b0C0 5%"); err != nil || FormatPresets(ps) != "Odd = #a0b0c0 5%\n" {
		t.Errorf("hex: %+v %v", ps, err)
	}
	for _, bad := range []string{"x", "= white 2700 50%", "A = white 2700", "A = white 50%", "A = white 1000 50%",
		"A = red 0%", "A = beige 50%", "A = white 2700 red 50%", "A = 50%", "A = red 50%\na = blue 50%",
		"A = red orange amber yellow green teal blue 50%", strings.Repeat("A = red 50%\n", 1) + strings.Repeat("B", 21) + " = red 50%"} {
		if _, err := ParsePresets(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAdaptive(t *testing.T) {
	ctx := context.Background()
	f, ts := lightstest.New(t)
	s := newService(t)
	if err := s.SetConnection(ctx, "admin", ts.URL, "good"); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"script.missing", "switch.garage", "light.kitchen"} {
		if err := s.SetDevice(ctx, "admin", "a", "light.kitchen", "", invalid); err == nil {
			t.Fatal("accepted", invalid)
		}
	}
	if err := s.SetDevice(ctx, "admin", "a", "light.kitchen", "", "script.adapt"); err != nil {
		t.Fatal(err)
	}
	if st, err := s.Do(ctx, "a", Command{Action: "adaptive"}); err != nil || !st.Adaptive {
		t.Fatal(st, err)
	}
	if got := f.Took(); got != `/api/services/script/turn_on {"entity_id":"script.adapt"}` {
		t.Fatal(got)
	}
	if err := s.SetDevice(ctx, "admin", "a", "light.kitchen", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(ctx, "a", Command{Action: "adaptive"}); err == nil || f.Took() != "" {
		t.Fatal("an unconfigured script was allowed")
	}
}

func TestUnavailableRoom(t *testing.T) {
	st, err := roomState(State{}, entity{ID: "light.hall", State: "unavailable"})
	if err == nil || st.Available || st.Problem != "Room lights unavailable" || !strings.Contains(err.Error(), "light.hall") {
		t.Fatal(st, err)
	}
}

func TestOldDefaults(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	const old = "Bright = white 4000 100%\nWarm = white 2700 70%\nCozy = white 2200 30%\nParty = purple blue pink 60%\nChristmas = red green 50%\n"
	for input, want := range map[string]string{
		old:                             FormatPresets(DefaultPresets),
		old + "Desk = white 3300 80%\n": old + "Desk = white 3300 80%\n",
	} {
		if err := s.SetDevice(ctx, "admin", "a", "", input, ""); err != nil {
			t.Fatal(err)
		}
		if d, err := s.DeviceSettings(ctx, "a"); err != nil || FormatPresets(d.Presets) != want {
			t.Fatal(d, err)
		}
	}
}
