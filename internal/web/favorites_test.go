package web

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"presto-controls-server/internal/favorites"
	"presto-controls-server/internal/ops"
)

func TestFavoritesPage(t *testing.T) {
	ctx := context.Background()
	s := newSite(t)
	s.login()
	at := "/device/" + devID
	list := func() string {
		d, _ := s.st.GetDeviceState(ctx, devID)
		var b []string
		for _, p := range ops.Favorites(d.SettingsJSON) {
			b = append(b, p.Name)
		}
		return strings.Join(b, ",")
	}
	const one, two = "ExamplePlaylist0000001", "ExamplePlaylist0000002"
	if _, _, body := s.get(at + "/settings"); !strings.Contains(body, "None yet") {
		t.Error("an empty list isn't explained")
	}
	s.post(at+"/settings", "home_title", "Hall")
	if _, path, body := s.post(at+"/favorites", "do", "add", "name", " Rock <&> Pop ", "link", "https://open.spotify.com/playlist/"+one+"?si=x"); path != at+"/settings" ||
		!strings.Contains(body, `class="notice"`) || !strings.Contains(body, `value="Rock &lt;&amp;&gt; Pop"`) || !strings.Contains(body, `href="https://open.spotify.com/playlist/`+one+`"`) {
		t.Errorf("after adding, at %s:\n%s", path, body)
	}
	s.post(at+"/favorites", "do", "add", "name", "Kids", "link", "spotify:playlist:"+two)
	uri := "spotify:playlist:" + two
	for _, c := range []struct{ do, name, want string }{
		{"up", "", "Kids,Rock <&> Pop"}, {"up", "", "Kids,Rock <&> Pop"}, {"down", "", "Rock <&> Pop,Kids"},
		{"rename", "Children", "Rock <&> Pop,Children"}, {"remove", "", "Rock <&> Pop"},
	} {
		if s.post(at+"/favorites", "do", c.do, "uri", uri, "name", c.name); list() != c.want {
			t.Errorf("%s: %s", c.do, list())
		}
	}
	// Nothing typed is lost, nothing wrong is stored.
	if _, _, body := s.post(at+"/favorites", "do", "add", "name", "Song", "link", "https://open.spotify.com/track/"+two); !strings.Contains(body, `role="alert"`) ||
		!strings.Contains(body, `value="Song"`) || !strings.Contains(body, `value="https://open.spotify.com/track/`) || list() != "Rock <&> Pop" {
		t.Errorf("a song: %s", list())
	}
	for _, do := range []string{"", "clear", "rename"} {
		if _, _, body := s.post(at+"/favorites", "do", do, "uri", uri, "name", "x"); !strings.Contains(body, `role="alert"`) {
			t.Errorf("%q gave no error", do)
		}
	}
	if d, _ := s.st.GetDeviceState(ctx, devID); ops.HomeTitle(d.SettingsJSON) != "Hall" {
		t.Error("the title is gone")
	}
	for i := range favorites.Max - 1 {
		s.post(at+"/favorites", "do", "add", "name", "x", "link", fmt.Sprintf("spotify:playlist:AnotherPlaylist%07d", i))
	}
	if _, _, body := s.get(at + "/settings"); !strings.Contains(body, "The list is full") || strings.Contains(body, `value="add"`) {
		t.Error("a full list still offers to add one")
	}
	if code, path, _ := s.get(at + "/favorites"); code != 200 || path != at {
		t.Errorf("the button's address opened as a page: %d %s", code, path)
	}
}
