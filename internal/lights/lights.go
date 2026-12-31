// Package lights lets a phone control the Hue lights of one room through
// Home Assistant. The Home Assistant token
// stays here; a phone can reach only the room set for it.
package lights

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"presto-controls-server/internal/store"
)

const (
	keyHA     = "lights.ha"
	keyDevice = "lights.device." // + device ID
)

// ErrNotSet means Home Assistant or the phone's room isn't set up yet.
var ErrNotSet = errors.New("lights are not set up for this phone")

// Service is the lights part of the server.
type Service struct {
	Store *store.Store
	HTTP  *http.Client
	// AllowHTTP permits a plain http:// Home Assistant (tests only).
	AllowHTTP bool
	live      atomic.Bool
}

// NewHTTPClient returns a client for Home Assistant. If dns is set
// ("host:port"), names are looked up there instead of the system's
// resolver, which may not know a name that only the LAN's DNS rewrites.
func NewHTTPClient(dns string) *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second}
	if dns != "" {
		d.Resolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, dns)
		}}
	}
	return &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 5 * time.Second,
			ForceAttemptHTTP2: true, MaxIdleConns: 4, IdleConnTimeout: time.Minute},
		// The token goes only to the address that was set.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// ---------------------------------------------------------------- settings

type connection struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

func (s *Service) connection(ctx context.Context) (connection, error) {
	var c connection
	v, err := s.Store.GetKV(ctx, keyHA)
	if err != nil || v == "" {
		return c, err
	}
	return c, json.Unmarshal([]byte(v), &c)
}

// Address returns Home Assistant's address, "" if not set. Never the token.
func (s *Service) Address(ctx context.Context) (string, error) {
	c, err := s.connection(ctx)
	return c.URL, err
}

// SetConnection checks and stores Home Assistant's address and token. An
// empty token keeps the stored one.
func (s *Service) SetConnection(ctx context.Context, who, address, token string) error {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(s.AllowHTTP && u.Scheme == "http")) || u.User != nil {
		return errors.New("the Home Assistant address must look like https://ha.example.com")
	}
	c := connection{URL: strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/"), Token: strings.TrimSpace(token)}
	if c.Token == "" {
		old, err := s.connection(ctx)
		if err != nil {
			return err
		}
		if old.Token == "" {
			return errors.New("enter the Home Assistant token")
		}
		c.Token = old.Token
	}
	var ok struct{ Message string }
	if err := s.ha(ctx, c, "GET", "/api/", nil, &ok); err != nil {
		return err
	}
	b, _ := json.Marshal(c)
	if err := s.Store.SetKV(ctx, keyHA, string(b)); err != nil {
		return err
	}
	return s.Store.Audit(ctx, who, "Home Assistant connection", "", c.URL) // never the token
}

// Device is what a phone's lights are set to.
type Device struct {
	Script  string   `json:"script,omitempty"` // chosen by an admin, never by a phone
	Room    string   `json:"room"`             // Home Assistant entity, e.g. light.living_room
	Presets []Preset `json:"presets,omitempty"`
}

// DeviceSettings returns a phone's lights settings, with the default presets
// if none are set.
func (s *Service) DeviceSettings(ctx context.Context, id string) (Device, error) {
	var d Device
	v, err := s.Store.GetKV(ctx, keyDevice+id)
	if err != nil {
		return d, err
	}
	if v != "" {
		if err := json.Unmarshal([]byte(v), &d); err != nil {
			return d, err
		}
	}
	// The previous admin form saved a copy even when the defaults were untouched.
	if len(d.Presets) == 0 || FormatPresets(d.Presets) == "Bright = white 4000 100%\nWarm = white 2700 70%\nCozy = white 2200 30%\nParty = purple blue pink 60%\nChristmas = red green 50%\n" {
		d.Presets = DefaultPresets
	}
	return d, nil
}

// SetDevice stores a phone's room and presets (form text, see ParsePresets).
// The room must be one Home Assistant offers.
func (s *Service) SetDevice(ctx context.Context, who, id, room, presetText, script string) error {
	ps, err := ParsePresets(presetText)
	if err != nil {
		return err
	}
	if room != "" {
		rooms, scripts, err := s.Choices(ctx)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(rooms, func(r Room) bool { return r.ID == room }) {
			return fmt.Errorf("Home Assistant has no room %q", room)
		}
		if script != "" && !slices.ContainsFunc(scripts, func(r Room) bool { return r.ID == script }) {
			return errors.New("choose an existing Home Assistant script for Adaptive")
		}
	} else {
		script = ""
	}
	b, _ := json.Marshal(Device{Room: room, Presets: ps, Script: script})
	if err := s.Store.SetKV(ctx, keyDevice+id, string(b)); err != nil {
		return err
	}
	return s.Store.Audit(ctx, who, "lights", id, string(b))
}

// ---------------------------------------------------------------- Home Assistant

type entity struct {
	ID    string         `json:"entity_id"`
	State string         `json:"state"`
	Attr  map[string]any `json:"attributes"`
}

func (e entity) name() string {
	if n, ok := e.Attr["friendly_name"].(string); ok && n != "" {
		return n
	}
	return e.ID
}

func (e entity) strings(key string) []string {
	list, _ := e.Attr[key].([]any)
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// isRoom: a Hue room or zone, or a Home Assistant light group.
func (e entity) isRoom() bool {
	hue, _ := e.Attr["is_hue_group"].(bool)
	return strings.HasPrefix(e.ID, "light.") && (hue || len(e.strings("entity_id")) > 0)
}

// ha makes one call. Errors are short enough for the admin page.
func (s *Service) ha(ctx context.Context, c connection, method, path string, body, out any) error {
	if c.URL == "" {
		return ErrNotSet
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := s.HTTP.Do(req)
	if err != nil {
		var dns *net.DNSError
		if errors.As(err, &dns) {
			return fmt.Errorf("Home Assistant's name %q can't be looked up", dns.Name)
		}
		return fmt.Errorf("Home Assistant can't be reached: %w", errors.Unwrap(err))
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		return errors.New("Home Assistant refused the token")
	case res.StatusCode == http.StatusNotFound:
		return fmt.Errorf("Home Assistant doesn't know %s", path)
	case res.StatusCode >= 300:
		return fmt.Errorf("Home Assistant answered %s", res.Status)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(out)
}

func (s *Service) states(ctx context.Context, c connection) ([]entity, error) {
	var es []entity
	return es, s.ha(ctx, c, "GET", "/api/states", nil, &es)
}

// Room is a group of lights a phone can be given.
type Room struct{ ID, Name string }

// Choices lists the administrator's options in one request.
func (s *Service) Choices(ctx context.Context) (rooms, scripts []Room, err error) {
	c, err := s.connection(ctx)
	if err != nil {
		return nil, nil, err
	}
	es, err := s.states(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range es {
		if e.isRoom() {
			rooms = append(rooms, Room{e.ID, e.name()})
		} else if strings.HasPrefix(e.ID, "script.") {
			scripts = append(scripts, Room{e.ID, e.name()})
		}
	}
	byName := func(a, b Room) int { return strings.Compare(a.Name, b.Name) }
	slices.SortFunc(rooms, byName)
	slices.SortFunc(scripts, byName)
	return rooms, scripts, nil
}

// members returns the room's own lights, for presets with several colors.
// Hue rooms list their lights by name, Home Assistant groups by entity.
func members(room entity, all []entity) []string {
	if ids := room.strings("entity_id"); len(ids) > 0 {
		return ids
	}
	names := room.strings("lights")
	var out []string
	for _, e := range all {
		if strings.HasPrefix(e.ID, "light.") && !e.isRoom() && slices.Contains(names, e.name()) {
			out = append(out, e.ID)
		}
	}
	slices.Sort(out)
	return out
}

// ---------------------------------------------------------------- the phone's side

// State is what the phone's Lights screen shows (GET /v1/device/lights).
type State struct {
	Problem    string   `json:"problem,omitempty"`
	Live       bool     `json:"live,omitempty"`
	Adaptive   bool     `json:"adaptive,omitempty"`
	RoomID     string   `json:"room_id,omitempty"`
	script     string
	Available  bool     `json:"available"` // false: "Lights unavailable"
	Room       string   `json:"room,omitempty"`
	On         bool     `json:"on"`
	Brightness int      `json:"brightness_pct"`
	Kelvin     int      `json:"kelvin,omitempty"` // white light
	Color      string   `json:"color,omitempty"`  // "#rrggbb" in color mode
	Presets    []Preset `json:"presets"`
}

// Command is what the phone asks for (POST /v1/device/lights).
type Command struct {
	Action     string `json:"action"` // on, off, preset, set, adaptive
	Preset     string `json:"preset,omitempty"`
	Brightness int    `json:"brightness_pct,omitempty"`
	Kelvin     int    `json:"kelvin,omitempty"`
	Color      string `json:"color,omitempty"`
}

// State reads the phone's room. Problems come back as Available: false and
// the error, for the log.
func (s *Service) State(ctx context.Context, device string) (State, error) {
	st, room, c, err := s.setup(ctx, device)
	if err != nil {
		return st, err
	}
	var e entity
	if err := s.ha(ctx, c, "GET", "/api/states/"+url.PathEscape(room), nil, &e); err != nil {
		return st, err
	}
	return roomState(st, e)
}

func roomState(st State, e entity) (State, error) {
	if e.State != "on" && e.State != "off" {
		st.Problem = "Room lights unavailable"
		return st, fmt.Errorf("Home Assistant says %s is %s", e.ID, e.State)
	}
	st.Available, st.Room, st.On = true, e.name(), e.State == "on"
	if b, ok := e.Attr["brightness"].(float64); ok && st.On {
		st.Brightness = max(1, int(math.Round(b/255*100)))
	}
	if mode, _ := e.Attr["color_mode"].(string); mode == "color_temp" {
		if k, ok := e.Attr["color_temp_kelvin"].(float64); ok {
			st.Kelvin = int(k)
		}
	} else if rgb, ok := e.Attr["rgb_color"].([]any); ok && len(rgb) == 3 {
		var c [3]float64
		for i := range c {
			c[i], _ = rgb[i].(float64)
		}
		st.Color = fmt.Sprintf("#%02x%02x%02x", int(c[0]), int(c[1]), int(c[2]))
	}
	return st, nil
}

func (s *Service) setup(ctx context.Context, device string) (State, string, connection, error) {
	var st State
	d, err := s.DeviceSettings(ctx, device)
	if err != nil {
		return st, "", connection{}, err
	}
	st.Live = s.live.Load()
	st.Presets = d.Presets
	st.RoomID, st.Adaptive, st.script = d.Room, d.Script != "", d.Script
	c, err := s.connection(ctx)
	if err != nil {
		return st, "", c, err
	}
	if c.URL == "" || d.Room == "" {
		return st, "", c, ErrNotSet
	}
	return st, d.Room, c, nil
}

// Do carries out a phone's command on its room and returns the new state.
func (s *Service) Do(ctx context.Context, device string, cmd Command) (State, error) {
	st, room, c, err := s.setup(ctx, device)
	if err != nil {
		return st, err
	}
	turnOn := func(id string, data map[string]any) error {
		data["entity_id"] = id
		return s.ha(ctx, c, "POST", "/api/services/light/turn_on", data, nil)
	}
	switch cmd.Action {
	case "adaptive":
		if !st.Adaptive {
			return st, errors.New("no Adaptive script for this room")
		}
		err = s.ha(ctx, c, "POST", "/api/services/script/turn_on", map[string]any{"entity_id": st.script}, nil)
	case "on":
		err = turnOn(room, map[string]any{})
	case "off":
		err = s.ha(ctx, c, "POST", "/api/services/light/turn_off", map[string]any{"entity_id": room}, nil)
	case "set":
		data, problem := cmd.data()
		if problem != nil {
			return st, problem
		}
		err = turnOn(room, data)
	case "preset":
		i := slices.IndexFunc(st.Presets, func(p Preset) bool { return p.Name == cmd.Preset })
		if i < 0 {
			return st, fmt.Errorf("no preset %q", cmd.Preset)
		}
		err = s.apply(ctx, c, room, st.Presets[i], turnOn)
	default:
		return st, fmt.Errorf("unknown action %q", cmd.Action)
	}
	if err != nil {
		return st, err
	}
	return s.State(ctx, device)
}

func (cmd Command) data() (map[string]any, error) {
	data := map[string]any{}
	if cmd.Brightness != 0 {
		if cmd.Brightness < 1 || cmd.Brightness > 100 {
			return nil, errors.New("brightness must be 1 to 100")
		}
		data["brightness_pct"] = cmd.Brightness
	}
	switch {
	case cmd.Kelvin != 0 && cmd.Color != "":
		return nil, errors.New("white or a color, not both")
	case cmd.Kelvin != 0:
		if cmd.Kelvin < minKelvin || cmd.Kelvin > maxKelvin {
			return nil, fmt.Errorf("white must be %d to %d K", minKelvin, maxKelvin)
		}
		data["color_temp_kelvin"] = cmd.Kelvin
	case cmd.Color != "":
		rgb, ok := parseHex(cmd.Color)
		if !ok {
			return nil, fmt.Errorf("bad color %q", cmd.Color)
		}
		data["rgb_color"] = rgb
	}
	if len(data) == 0 {
		return nil, errors.New("nothing to set")
	}
	return data, nil
}

// apply sets a preset. Several colors go to the room's lights in turn.
func (s *Service) apply(ctx context.Context, c connection, room string, p Preset, turnOn func(string, map[string]any) error) error {
	base := func() map[string]any { return map[string]any{"brightness_pct": p.Brightness} }
	if p.Kelvin != 0 || len(p.Colors) == 0 {
		d := base()
		d["color_temp_kelvin"] = max(p.Kelvin, minKelvin)
		return turnOn(room, d)
	}
	var lights []string
	if len(p.Colors) > 1 {
		all, err := s.states(ctx, c)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(all, func(e entity) bool { return e.ID == room })
		if i >= 0 {
			lights = members(all[i], all)
		}
	}
	if len(lights) < 2 { // one light, or its lights unknown: the first color for all
		d := base()
		d["rgb_color"], _ = parseHex(p.Colors[0])
		return turnOn(room, d)
	}
	for i, id := range lights {
		d := base()
		d["rgb_color"], _ = parseHex(p.Colors[i%len(p.Colors)])
		if err := turnOn(id, d); err != nil {
			return err
		}
	}
	return nil
}
