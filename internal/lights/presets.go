package lights

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Preset is one tile on the phone's Lights screen: white light of some
// warmth, or one or more colors, at a brightness.
type Preset struct {
	Name       string   `json:"name"`
	Brightness int      `json:"brightness_pct"`
	Kelvin     int      `json:"kelvin,omitempty"`
	Colors     []string `json:"colors,omitempty"` // "#rrggbb"
}

const (
	minKelvin, maxKelvin = 2000, 6500
	maxPresets           = 8
	maxColors            = 6
)

// Swatches are the colors the phone's Custom screen offers, and the color
// words presets can use.
var Swatches = []struct{ Name, Hex string }{
	{"red", "#ff0000"}, {"orange", "#ff6a00"}, {"amber", "#ffa200"}, {"yellow", "#ffe100"},
	{"green", "#00ff2a"}, {"teal", "#00ffbf"}, {"blue", "#0033ff"}, {"purple", "#7a00ff"},
	{"pink", "#ff3399"}, {"magenta", "#ff00e1"},
}

// DefaultPresets are used until presets are set for the phone.
var DefaultPresets = mustParse(`Bright = white 4000 100%
Warm = white 2700 70%
Cozy = white 2200 30%
Party = purple blue pink 60%
Christmas = red green 50%`)

func mustParse(s string) []Preset {
	ps, err := ParsePresets(s)
	if err != nil {
		panic(err)
	}
	return ps
}

// ParsePresets reads the admin page's text: one preset a line,
//
//	Name = white 2700 70%
//	Name = red green 50%      (color words, or #rrggbb)
//
// Empty text means the defaults (nil).
func ParsePresets(text string) ([]Preset, error) {
	var out []Preset
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		p, err := parsePreset(line)
		if err != nil {
			return nil, fmt.Errorf("presets: %q: %w", line, err)
		}
		for _, q := range out {
			if strings.EqualFold(q.Name, p.Name) {
				return nil, fmt.Errorf("presets: %q appears twice", p.Name)
			}
		}
		out = append(out, p)
	}
	if len(out) > maxPresets {
		return nil, fmt.Errorf("presets: at most %d", maxPresets)
	}
	return out, nil
}

func parsePreset(line string) (Preset, error) {
	name, rest, ok := strings.Cut(line, "=")
	p := Preset{Name: strings.TrimSpace(name)}
	if !ok {
		return p, errors.New("must look like: Name = white 2700 70%, or Name = red green 50%")
	}
	if n := len([]rune(p.Name)); n < 1 || n > 20 {
		return p, errors.New("the name must be 1 to 20 letters")
	}
	words := strings.Fields(strings.ToLower(rest))
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case strings.HasSuffix(w, "%"):
			n, err := strconv.Atoi(strings.TrimSuffix(w, "%"))
			if err != nil || n < 1 || n > 100 {
				return p, errors.New("brightness must be 1% to 100%")
			}
			p.Brightness = n
		case w == "white":
			if i+1 >= len(words) {
				return p, errors.New("white needs a warmth, like white 2700")
			}
			i++
			k, err := strconv.Atoi(strings.TrimSuffix(words[i], "k"))
			if err != nil || k < minKelvin || k > maxKelvin {
				return p, fmt.Errorf("white must be %d to %d", minKelvin, maxKelvin)
			}
			p.Kelvin = k
		default:
			hex := colorWord(w)
			if hex == "" {
				return p, fmt.Errorf("unknown word %q; colors are %s, or #rrggbb", w, colorWords())
			}
			p.Colors = append(p.Colors, hex)
		}
	}
	switch {
	case p.Brightness == 0:
		return p, errors.New("needs a brightness, like 70%")
	case p.Kelvin != 0 && len(p.Colors) > 0:
		return p, errors.New("white or colors, not both")
	case p.Kelvin == 0 && len(p.Colors) == 0:
		return p, errors.New("needs white and a warmth, or colors")
	case len(p.Colors) > maxColors:
		return p, fmt.Errorf("at most %d colors", maxColors)
	}
	return p, nil
}

func colorWord(w string) string {
	if _, ok := parseHex(w); ok {
		return w
	}
	for _, s := range Swatches {
		if s.Name == w {
			return s.Hex
		}
	}
	return ""
}

func colorWords() string {
	var names []string
	for _, s := range Swatches {
		names = append(names, s.Name)
	}
	return strings.Join(names, ", ")
}

// FormatPresets turns presets back into the admin page's text.
func FormatPresets(ps []Preset) string {
	var b strings.Builder
	for _, p := range ps {
		fmt.Fprintf(&b, "%s =", p.Name)
		if p.Kelvin != 0 {
			fmt.Fprintf(&b, " white %d", p.Kelvin)
		}
		for _, c := range p.Colors {
			name := c
			for _, s := range Swatches {
				if s.Hex == c {
					name = s.Name
				}
			}
			fmt.Fprintf(&b, " %s", name)
		}
		fmt.Fprintf(&b, " %d%%\n", p.Brightness)
	}
	return b.String()
}

// parseHex reads "#rrggbb".
func parseHex(s string) ([3]int, bool) {
	var rgb [3]int
	if len(s) != 7 || s[0] != '#' {
		return rgb, false
	}
	for i := range rgb {
		n, err := strconv.ParseUint(s[1+2*i:3+2*i], 16, 8)
		if err != nil {
			return rgb, false
		}
		rgb[i] = int(n)
	}
	return rgb, true
}
