// Package favorites is a phone's list of Spotify playlists: the tiles on its
// Music screen. The phone and the admin page change it one step at a time, so
// neither overwrites what the other did meanwhile.
package favorites

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Max is how many a phone can have, MaxName how many letters a name can.
const (
	Max     = 30
	MaxName = 30
)

// Playlist is one favorite.
type Playlist struct {
	Name string `json:"name"`
	URI  string `json:"uri"`
}

// Link is the playlist's address for a browser.
func (p Playlist) Link() string {
	return "https://open.spotify.com/playlist/" + strings.TrimPrefix(p.URI, prefix)
}

// Command is one change. What is already as asked is no error: a phone that
// missed the answer asks again.
type Command struct {
	Do    string `json:"do"` // add, remove, move, rename
	URI   string `json:"uri"`
	Name  string `json:"name,omitempty"`  // for add and rename
	Place *int   `json:"place,omitempty"` // for add (without it: the end) and move, from 0
	By    int    `json:"-"`               // for move without a place: so many places down
}

// ErrFull and ErrInvalid tell what was wrong with a command.
var (
	ErrFull    = fmt.Errorf("the list is full: at most %d favorites", Max)
	ErrInvalid = errors.New("not possible")
)

const prefix = "spotify:playlist:"

// Spotify's "copy link", with or without what follows the ID, or a URI.
var link = regexp.MustCompile(`^(?:https://open\.spotify\.com/(?:intl-[a-z]+/)?playlist/|spotify:playlist:)([A-Za-z0-9]{10,40})(?:\?.*)?$`)

// ParseLink turns a playlist's link into its URI.
func ParseLink(s string) (string, error) {
	m := link.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", fmt.Errorf("%w: the link must look like https://open.spotify.com/playlist/…", ErrInvalid)
	}
	return prefix + m[1], nil
}

// ShortName makes a name fit that nobody has checked, such as Spotify's own.
func ShortName(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if utf8.RuneCountInString(s) > MaxName {
		s = strings.TrimSpace(string([]rune(s)[:MaxName-1])) + "…"
	}
	if s == "" {
		return "Playlist"
	}
	return s
}

// Check is for a whole list.
func Check(l []Playlist) error {
	if len(l) > Max {
		return ErrFull
	}
	seen := map[string]bool{}
	for _, p := range l {
		if n := utf8.RuneCountInString(p.Name); n < 1 || n > MaxName || strings.ContainsFunc(p.Name, unicode.IsControl) {
			return fmt.Errorf("%w: a favorite needs a name of 1 to %d letters", ErrInvalid, MaxName)
		}
		if uri, err := ParseLink(p.URI); err != nil || uri != p.URI {
			return fmt.Errorf("%w: bad link %q", ErrInvalid, p.URI)
		}
		if seen[p.URI] {
			return fmt.Errorf("%w: %q is in the list twice", ErrInvalid, p.Name)
		}
		seen[p.URI] = true
	}
	return nil
}

// Apply returns the list after a command and what happened, "" for nothing.
// The list it was given stays as it is.
func Apply(old []Playlist, c Command) ([]Playlist, string, error) {
	l := slices.Clone(old)
	at := slices.IndexFunc(l, func(p Playlist) bool { return p.URI == c.URI })
	var did string
	switch c.Do {
	case "add":
		if at >= 0 {
			return l, "", nil
		}
		place := len(l)
		if c.Place != nil {
			place = min(max(*c.Place, 0), len(l))
		}
		l = slices.Insert(l, place, Playlist{c.Name, c.URI})
		did = "added " + describe(l, place)
	case "remove":
		if at < 0 {
			return l, "", nil
		}
		did = "removed " + describe(l, at)
		l = slices.Delete(l, at, at+1)
	case "move":
		if at < 0 {
			return nil, "", fmt.Errorf("%w: it is no longer in the list", ErrInvalid)
		}
		to := at + c.By
		if c.Place != nil {
			to = *c.Place
		}
		if to = min(max(to, 0), len(l)-1); to == at {
			return l, "", nil
		}
		p := l[at]
		l = slices.Insert(slices.Delete(l, at, at+1), to, p)
		did = fmt.Sprintf("moved %s, before: %d", describe(l, to), at+1)
	case "rename":
		if at < 0 {
			return nil, "", fmt.Errorf("%w: it is no longer in the list", ErrInvalid)
		}
		if l[at].Name == c.Name {
			return l, "", nil
		}
		l[at].Name = c.Name
		did = fmt.Sprintf("renamed %s, before: %s", describe(l, at), old[at].Name)
	default:
		return nil, "", fmt.Errorf("%w: unknown change %q", ErrInvalid, c.Do)
	}
	if err := Check(l); err != nil {
		return nil, "", err
	}
	return l, did, nil
}

// describe has all it takes to put a removed one back.
func describe(l []Playlist, i int) string {
	return fmt.Sprintf("%s = %s, place %d of %d", l[i].Name, l[i].Link(), i+1, len(l))
}
