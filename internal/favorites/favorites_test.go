package favorites

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func uri(n int) string { return fmt.Sprintf("spotify:playlist:ExamplePlaylist%07d", n) }
func at(n int) *int    { return &n }

func names(l []Playlist) string {
	var b []string
	for _, p := range l {
		b = append(b, p.Name)
	}
	return strings.Join(b, " ")
}

func TestApply(t *testing.T) {
	list := []Playlist{{"A", uri(1)}, {"B", uri(2)}, {"C", uri(3)}}
	for _, c := range []struct {
		cmd  Command
		want string
		did  string // how it starts
	}{
		{Command{Do: "add", URI: uri(4), Name: "D"}, "A B C D", "added D = https://open.spotify.com/playlist/ExamplePlaylist0000004, place 4 of 4"},
		{Command{Do: "add", URI: uri(4), Name: "D", Place: at(1)}, "A D B C", "added D"},
		{Command{Do: "add", URI: uri(4), Name: "D", Place: at(99)}, "A B C D", "added D"},
		{Command{Do: "add", URI: uri(4), Name: "D", Place: at(-5)}, "D A B C", "added D"},
		{Command{Do: "add", URI: uri(2), Name: "Other name"}, "A B C", ""}, // asked twice: keeps its name
		{Command{Do: "remove", URI: uri(2)}, "A C", "removed B = https://open.spotify.com/playlist/ExamplePlaylist0000002, place 2 of 3"},
		{Command{Do: "remove", URI: uri(9)}, "A B C", ""},
		{Command{Do: "move", URI: uri(1), Place: at(2)}, "B C A", "moved A"},
		{Command{Do: "move", URI: uri(3), Place: at(0)}, "C A B", "moved C"},
		{Command{Do: "move", URI: uri(1), Place: at(99)}, "B C A", "moved A"},
		{Command{Do: "move", URI: uri(2), By: -1}, "B A C", "moved B"},
		{Command{Do: "move", URI: uri(2), By: 1}, "A C B", "moved B"},
		{Command{Do: "move", URI: uri(1), By: -1}, "A B C", ""},
		{Command{Do: "rename", URI: uri(3), Name: "Christmas"}, "A B Christmas", "renamed Christmas"},
		{Command{Do: "rename", URI: uri(3), Name: "C"}, "A B C", ""},
	} {
		got, did, err := Apply(list, c.cmd)
		if err != nil || names(got) != c.want || !strings.HasPrefix(did, c.did) || (did == "") != (c.did == "") {
			t.Errorf("%+v: %q %q %v", c.cmd, names(got), did, err)
		}
		if names(list) != "A B C" {
			t.Fatalf("%+v changed the old list: %s", c.cmd, names(list))
		}
	}
	for _, c := range []Command{
		{}, {Do: "clear"}, {Do: "add", URI: uri(4)}, {Do: "add", URI: "spotify:track:ExampleSong00000001", Name: "x"},
		{Do: "add", URI: "javascript:1", Name: "x"}, {Do: "add", URI: uri(4), Name: strings.Repeat("é", MaxName+1)},
		{Do: "add", URI: uri(4), Name: "two\nlines"}, {Do: "rename", URI: uri(1)}, {Do: "rename", URI: uri(9), Name: "x"},
		{Do: "move", URI: uri(9), Place: at(0)}, {Do: "add", URI: "https://open.spotify.com/playlist/ExamplePlaylist0000004", Name: "x"},
	} {
		if _, _, err := Apply(list, c); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestFull(t *testing.T) {
	var l []Playlist
	var err error
	for i := range Max {
		if l, _, err = Apply(l, Command{Do: "add", URI: uri(i), Name: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err = Apply(l, Command{Do: "add", URI: uri(Max), Name: "x"}); !errors.Is(err, ErrFull) {
		t.Errorf("one too many: %v", err)
	}
	if _, did, err := Apply(l, Command{Do: "add", URI: uri(0), Name: "x"}); err != nil || did != "" {
		t.Errorf("one that is there already: %q %v", did, err)
	}
}

func TestNamesAndLinks(t *testing.T) {
	for in, want := range map[string]string{
		"  Rock\n Classics ": "Rock Classics", "": "Playlist", " \t": "Playlist", "🎄 Christmas": "🎄 Christmas",
		strings.Repeat("é", MaxName): strings.Repeat("é", MaxName), strings.Repeat("é", MaxName+1): strings.Repeat("é", MaxName-1) + "…",
	} {
		if got := ShortName(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	for _, in := range []string{uri(1), " https://open.spotify.com/playlist/ExamplePlaylist0000001?si=abc\r", "https://open.spotify.com/intl-de/playlist/ExamplePlaylist0000001"} {
		if got, err := ParseLink(in); err != nil || got != uri(1) {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "https://evil.example/playlist/ExamplePlaylist0000001", "https://open.spotify.com/track/ExamplePlaylist0000001"} {
		if _, err := ParseLink(in); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
	if Check([]Playlist{{"A", uri(1)}, {"B", uri(1)}}) == nil {
		t.Error("the same playlist twice")
	}
}
