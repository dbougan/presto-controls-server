package ops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"presto-controls-server/internal/api"
	"presto-controls-server/internal/favorites"
	"presto-controls-server/internal/hub"
	"presto-controls-server/internal/store"
	"presto-shared/wire"
)

const phone = "0123456789abcdef0123456789abcdef"

func newOps(t *testing.T) (Ops, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.PutIdentity(context.Background(), store.Identity{ID: phone, Kind: wire.KindDevice, Name: "Hall",
		NotAfter: time.Now().Add(time.Hour), CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return Ops{&api.Server{Store: st, Hub: hub.New(st, log), Log: log}}, st
}

func uri(n int) string { return fmt.Sprintf("spotify:playlist:ExamplePlaylist%07d", n) }

func TestHomeTitle(t *testing.T) {
	ctx := context.Background()
	o, st := newOps(t)
	doc := func() string { d, _ := st.GetDeviceState(ctx, phone); return d.SettingsJSON }
	if _, err := o.SetHomeTitle(ctx, "tester", phone, "  Living Room Controls "); err != nil {
		t.Fatal(err)
	}
	if want := `{"home":{"title":"Living Room Controls"}}`; doc() != want || Validate(doc()) != nil || HomeTitle(doc()) != "Living Room Controls" {
		t.Fatalf("%s", doc())
	}
	for _, bad := range []string{strings.Repeat("é", MaxTitle+1), "two\nlines"} {
		if _, err := o.SetHomeTitle(ctx, "tester", phone, bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := o.SetHomeTitle(ctx, "tester", phone, " "); err != nil || doc() != `{}` {
		t.Fatalf("an empty title must be left out: %s %v", doc(), err)
	}
	for _, bad := range []string{``, `[]`, `x`, `{} {}`, `{"other":{}}`, `{"home":{"nope":1}}`, `{"music":{"nope":1}}`,
		`{"music":{"playlists":[{"name":"x","uri":"javascript:1"}]}}`} {
		if Validate(bad) == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// What was stored before there were favorites is the first list.
func TestFavorites(t *testing.T) {
	ctx := context.Background()
	o, st := newOps(t)
	old := `{"home":{"title":"Hall"},"music":{"playlists":[{"name":"Christmas","uri":"` + uri(1) + `"}]}}`
	if _, err := o.SetSettings(ctx, "tester", phone, old); err != nil {
		t.Fatal(err)
	}
	before, _ := st.GetDeviceState(ctx, phone)
	set, err := o.PhoneFavorite(ctx, phone, favorites.Command{Do: "add", URI: uri(2), Name: " Rock \n& Pop "})
	want := []favorites.Playlist{{Name: "Christmas", URI: uri(1)}, {Name: "Rock & Pop", URI: uri(2)}}
	if err != nil || set.Version != before.SettingsVersion+1 || fmt.Sprint(Favorites(string(set.Settings))) != fmt.Sprint(want) || HomeTitle(string(set.Settings)) != "Hall" {
		t.Fatalf("%d %s %v", set.Version, set.Settings, err)
	}
	if again, err := o.PhoneFavorite(ctx, phone, favorites.Command{Do: "add", URI: uri(2), Name: "x"}); err != nil || again.Version != set.Version {
		t.Errorf("asking twice: %+v %v", again, err)
	}
	for _, bad := range []favorites.Command{{Do: "rename", URI: uri(1), Name: "  "}, {Do: "rename", URI: uri(9), Name: "x"}, {Do: "clear"},
		{Do: "rename", URI: uri(1), Name: strings.Repeat("x", favorites.MaxName+1)}} {
		if _, err := o.PhoneFavorite(ctx, phone, bad); !errors.Is(err, favorites.ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if set, err := o.PhoneFavorite(ctx, phone, favorites.Command{Do: "rename", URI: uri(1), Name: " Winter "}); err != nil || Favorites(string(set.Settings))[0].Name != "Winter" {
		t.Errorf("renaming: %s %v", set.Settings, err)
	}
	if _, err := o.PhoneFavorite(ctx, phone, favorites.Command{Do: "rename", URI: uri(1), Name: "Christmas"}); err != nil {
		t.Fatal(err)
	}
	// A title saved from a page opened earlier leaves the favorites alone.
	if _, err := o.SetHomeTitle(ctx, "tester", phone, "Studio"); err != nil {
		t.Fatal(err)
	}
	if d, _ := st.GetDeviceState(ctx, phone); fmt.Sprint(Favorites(d.SettingsJSON)) != fmt.Sprint(want) {
		t.Errorf("%s", d.SettingsJSON)
	}
	for _, p := range want {
		if _, err := o.PhoneFavorite(ctx, phone, favorites.Command{Do: "remove", URI: p.URI}); err != nil {
			t.Fatal(err)
		}
	}
	if d, _ := st.GetDeviceState(ctx, phone); d.SettingsJSON != `{"home":{"title":"Studio"}}` {
		t.Errorf("all removed: %s", d.SettingsJSON)
	}
	log, _ := st.RecentAudit(ctx, 2)
	if len(log) != 2 || log[1].Who != "the phone" || !strings.Contains(log[1].Detail, "removed Christmas = https://open.spotify.com/playlist/ExamplePlaylist0000001, place 1 of 2") {
		t.Errorf("change log: %+v", log)
	}
}

// Changes at the same moment all count.
func TestFavoritesTogether(t *testing.T) {
	ctx := context.Background()
	o, st := newOps(t)
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			if _, err := o.PhoneFavorite(ctx, phone, favorites.Command{Do: "add", URI: uri(i), Name: "x"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if d, _ := st.GetDeviceState(ctx, phone); len(Favorites(d.SettingsJSON)) != 6 {
		t.Errorf("%s", d.SettingsJSON)
	}
}
