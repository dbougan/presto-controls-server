package web

import (
	"cmp"
	"fmt"
	"hash/fnv"
	"html/template"
	"math"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"presto-controls-server/internal/favorites"
	"presto-controls-server/internal/lights"
	"presto-controls-server/internal/store"
	"presto-shared/wire"
)

// What the templates use to draw things: icons, rooms, covers, times, sizes.

// funcs are the templates' functions.
func funcs() template.FuncMap {
	icons := map[string]template.HTML{}
	list, _ := files.ReadDir("icons")
	for _, f := range list {
		if name, ok := strings.CutSuffix(f.Name(), ".svg"); ok {
			b, _ := files.ReadFile(path.Join("icons", f.Name()))
			icons[name] = template.HTML(strings.TrimSpace(string(b))) //nolint:gosec // our own files
		}
	}
	return template.FuncMap{
		"icon": func(name string) (template.HTML, error) {
			svg, ok := icons[name]
			if !ok {
				return "", fmt.Errorf("no icon %q", name)
			}
			return svg, nil
		},
		"art":      art,
		"cover":    cover,
		"gb":       gb,
		"gbOf":     gbOf,
		"when":     func(t time.Time) string { return t.Local().Format("Mon 2 Jan 2006, 15:04:05") },
		"clock":    func(t time.Time) string { return clock(t, time.Now()) },
		"date":     func(t time.Time) string { return t.Local().Format("Jan 2, 2006") },
		"ago":      func(t *time.Time) string { return ago(t, time.Now(), true) },
		"short":    func(t *time.Time) string { return ago(t, time.Now(), false) },
		"id":       wire.FormatID,
		"add":      func(a, b int) int { return a + b },
		"heat":     heat,
		"upper":    upperFirst,
		"initials": initials,
		"plural": func(n int, one, many string) string {
			if n == 1 {
				return "1 " + one
			}
			return fmt.Sprintf("%d %s", n, many)
		},
		"presetIcons": func() []string { return []string{"palette", "moon-star", "sunset", "sun"} },
		"playlistID":  func(p favorites.Playlist) string { return strings.TrimPrefix(p.URI, "spotify:playlist:") },
		"presetIcon":  presetIcon,
		"presetText":  presetText,
		"colorWords":  colorWords,
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[kv[i].(string)] = kv[i+1]
			}
			return m
		},
	}
}

// ---------------------------------------------------------------- rooms

// scenes are the layers of each room's picture, from back to front; style.css
// draws them.
var scenes = map[string][]string{
	"living":  {"frame", "lamp", "sofa", "seat", "cushion", "cushion two"},
	"bed":     {"frame", "lamp", "headboard", "pillow", "duvet"},
	"bath":    {"mirror", "tap", "tub", "towel"},
	"kitchen": {"shelf", "pendant", "cupboards", "bowl", "pot"},
	"plain":   {"frame", "lamp", "console", "pot"},
}

var sceneWords = map[string]string{
	"living": "living", "livingroom": "living", "lounge": "living", "family": "living", "sofa": "living", "den": "living", "tv": "living",
	"kitchen": "kitchen", "dining": "kitchen", "pantry": "kitchen", "kitchenette": "kitchen",
	"bed": "bed", "bedroom": "bed", "nursery": "bed",
	"bath": "bath", "bathroom": "bath", "shower": "bath", "toilet": "bath", "washroom": "bath", "powder": "bath",
}

// sceneOf picks a picture from the first label that names one kind of room;
// "plain" if none does, or if a label names several.
func sceneOf(labels ...string) string {
	for _, l := range labels {
		found := ""
		for _, w := range strings.FieldsFunc(strings.ToLower(l), func(r rune) bool { return !unicode.IsLetter(r) }) {
			s := sceneWords[w]
			if s != "" && found != "" && s != found {
				return "plain"
			}
			found = cmp.Or(found, s)
		}
		if found != "" {
			return found
		}
	}
	return "plain"
}

func art(scene string) template.HTML {
	if scenes[scene] == nil {
		scene = "plain"
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<span class="art %s" aria-hidden="true">`, scene)
	for _, l := range slices.Concat([]string{"floor", "rug"}, scenes[scene], []string{"sunbeam"}) {
		fmt.Fprintf(&b, `<span class="%s"></span>`, l)
	}
	b.WriteString(`</span>`)
	return template.HTML(b.String()) //nolint:gosec // only the names above
}

// ---------------------------------------------------------------- playlists and presets

// cover is a playlist's picture, made here: it depends on the playlist alone,
// so it stays the same when the list is sorted.
func cover(uri string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(uri))
	n := h.Sum32()
	c := fmt.Sprintf("cover%d", n%4)
	if t := n / 4 % 3; t > 0 {
		c += fmt.Sprintf(" tint%d", t)
	}
	return c
}

func presetIcon(p lights.Preset) string {
	switch {
	case p.Kelvin == 0:
		return "palette"
	case p.Brightness < 12:
		return "moon-star"
	case p.Brightness < 60:
		return "sunset"
	}
	return "sun"
}

// colorWords is a preset's colors as the form's text writes them.
func colorWords(p lights.Preset) string {
	out := make([]string, len(p.Colors))
	for i, c := range p.Colors {
		out[i] = c
		for _, s := range lights.Swatches {
			if s.Hex == c {
				out[i] = s.Name
			}
		}
	}
	return strings.Join(out, " ")
}

func presetText(p lights.Preset) string {
	if p.Kelvin != 0 {
		return fmt.Sprintf("%d%% · %d K", p.Brightness, p.Kelvin)
	}
	return fmt.Sprintf("%d%% · %s", p.Brightness, colorWords(p))
}

// preview is the picture of the phone's home page beside the forms. It shows
// what is set; what plays or shines now is made up, and the page says so.
type preview struct {
	Title     string
	Room      bool
	Presets   []lights.Preset // at most three
	SignedIn  bool
	Playlists []favorites.Playlist // at most three
}

// Chosen is the preset the picture shows as on.
func (p preview) Chosen() int { return min(1, len(p.Presets)-1) }

// Brightness is that preset's.
func (p preview) Brightness() int {
	if len(p.Presets) == 0 {
		return 40
	}
	return p.Presets[p.Chosen()].Brightness
}

func first[T any](l []T, n int) []T { return l[:min(n, len(l))] }

// ---------------------------------------------------------------- phones

// Charging is true if the phone is on its charger, as far as it last said.
func (d device) Charging() bool { return d.Status != nil && !d.Status.Power.OnBattery }

// Power is the battery in words.
func (d device) Power() string {
	p := d.Status.Power
	t := fmt.Sprintf("%d%% · ", p.BatteryPct)
	switch {
	case p.OnBattery:
		return t + "On battery"
	case p.ChargeLimitPct > 0 && p.BatteryPct >= p.ChargeLimitPct:
		return t + "Plugged in"
	}
	return t + "Charging"
}

// ---------------------------------------------------------------- notes

// note is a strip above the page that says what needs attention.
type note struct {
	Icon, Name, Text string
	Severity         string     // "" if no alert was raised (yet)
	Since            *time.Time // when it was
	To, Action       string
}

func (n note) Critical() bool { return n.Severity == wire.SeverityCritical }

// notes puts the active alerts and the phones that are offline into words, the
// most severe first. names has the alerts' devices, also removed ones.
func notes(devices []device, alerts []store.Alert, names map[string]string) []note {
	var out []note
	offline := map[string]store.Alert{}
	for _, a := range alerts {
		if a.Kind == "offline" {
			offline[a.DeviceID] = a
		}
	}
	shown := map[string]bool{}
	for _, d := range devices {
		if d.UnlockBlocked() {
			out = append(out, note{Icon: "triangle-alert", Name: d.Name, Severity: wire.SeverityCritical,
				Text: "Its bootloader can't be unlocked: never lock this phone.", To: "/device/" + d.ID, Action: "View phone"})
		}
		if d.Online || d.LastSeen == nil {
			continue
		}
		n := note{Icon: "wifi-off", Name: d.Name + " is offline", Text: "Last seen " + ago(d.LastSeen, time.Now(), true) + ".",
			To: "/device/" + d.ID + "/offline", Action: "Troubleshoot"}
		if a, ok := offline[d.ID]; ok {
			n.Severity, n.Since = a.Severity, &a.RaisedAt
			shown[d.ID] = true
		}
		out = append(out, n)
	}
	for _, a := range alerts {
		if shown[a.DeviceID] && a.Kind == "offline" {
			continue
		}
		n := note{Icon: "triangle-alert", Name: names[a.DeviceID], Text: upperFirst(a.Text) + ".", Severity: a.Severity,
			Since: &a.RaisedAt, To: "/device/" + a.DeviceID, Action: "View phone"}
		if a.DeviceID == "server" {
			n.To, n.Action = "/server", "View server"
		}
		out = append(out, n)
	}
	rank := map[string]int{wire.SeverityCritical: 0, wire.SeverityWarning: 1}
	at := func(n note) int {
		if r, ok := rank[n.Severity]; ok {
			return r
		}
		return 2
	}
	slices.SortStableFunc(out, func(a, b note) int { return at(a) - at(b) })
	return out
}

// ---------------------------------------------------------------- words and numbers

func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// sentence is an error for people to read.
func sentence(err error) string { return strings.TrimSuffix(upperFirst(err.Error()), ".") + "." }

// initials of a login such as "ann.lee" are AL.
func initials(name string) string {
	var out []rune
	for _, w := range strings.FieldsFunc(name, func(r rune) bool { return strings.ContainsRune("._-", r) }) {
		out = append(out, unicode.ToUpper([]rune(w)[0]))
	}
	return string(first(out, 2))
}

func heat(n int) string {
	return []string{"normal", "light", "moderate", "severe", "critical", "emergency", "shutdown"}[min(max(n, 0), 6)]
}

func size(b int64) string {
	if g := float64(b) / 1e9; g < 10 {
		return strings.TrimSuffix(fmt.Sprintf("%.1f", g), ".0")
	}
	return fmt.Sprintf("%.0f", math.Round(float64(b)/1e9))
}

func gb(b int64) string { return size(b) + " GB" }

func gbOf(free, total int64) string { return size(free) + " of " + gb(total) }

// clock is a moment in few words; the pages carry the exact time beside it.
func clock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	day := func(t time.Time) string { return t.Format(time.DateOnly) }
	switch {
	case day(t) == day(now):
		return t.Format("3:04 pm")
	case day(t) == day(now.AddDate(0, 0, -1)):
		return "Yesterday"
	case t.Year() == now.Year() || now.Sub(t) < 300*24*time.Hour:
		return t.Format("Jan 2")
	}
	return t.Format("Jan 2, 2006")
}

// ago is "18 minutes ago", or "18 min".
func ago(t *time.Time, now time.Time, long bool) string {
	if t == nil {
		return "never"
	}
	d := now.Sub(*t)
	n, one, many, brief := 0, "", "", ""
	switch {
	case d < time.Minute:
		if long {
			return "just now"
		}
		return "now"
	case d < time.Hour:
		n, one, many, brief = int(d.Minutes()), "minute", "minutes", "min"
	case d < 48*time.Hour:
		n, one, many, brief = int(d.Hours()), "hour", "hours", "h"
	default:
		n, one, many, brief = int(d.Hours()/24), "day", "days", "days"
	}
	if !long {
		return fmt.Sprintf("%d %s", n, brief)
	}
	if n == 1 {
		return "1 " + one + " ago"
	}
	return fmt.Sprintf("%d %s ago", n, many)
}
