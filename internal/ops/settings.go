package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"presto-controls-server/internal/favorites"
	"presto-controls-server/internal/store"
	"presto-shared/wire"
)

type document struct {
	Home struct {
		Title string `json:"title,omitempty"`
	} `json:"home,omitzero"`
	Music struct {
		Playlists []favorites.Playlist `json:"playlists,omitempty"`
	} `json:"music,omitzero"`
}

func decode(doc string) (document, error) {
	dec := json.NewDecoder(strings.NewReader(doc))
	dec.DisallowUnknownFields()
	var top document
	if err := dec.Decode(&top); err != nil {
		return document{}, fmt.Errorf(`settings must look like {"home": {"title": "…"}, "music": {"playlists": […]}}: %w`, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return document{}, errors.New("extra text after the settings")
	}
	return top, nil
}

// MaxTitle is how many letters of a title the phone's home page can show.
const MaxTitle = 30

func checkTitle(t string) error {
	if utf8.RuneCountInString(t) > MaxTitle {
		return fmt.Errorf("home page title: at most %d letters", MaxTitle)
	}
	if strings.ContainsFunc(t, unicode.IsControl) {
		return errors.New("home page title: one line of plain text")
	}
	return nil
}

// HomeTitle returns the title on the phone's home page, "" for none.
func HomeTitle(doc string) string {
	top, _ := decode(doc)
	return top.Home.Title
}

// Favorites returns the playlists of a settings document.
func Favorites(doc string) []favorites.Playlist {
	top, _ := decode(doc)
	return top.Music.Playlists
}

// Validate checks a settings document.
func Validate(doc string) error {
	top, err := decode(doc)
	if err != nil {
		return err
	}
	if err := checkTitle(top.Home.Title); err != nil {
		return err
	}
	return favorites.Check(top.Music.Playlists)
}

// edit changes a part of a phone's settings and leaves the rest as it is now,
// also when the phone and an admin change something at the same moment. what is
// for the change log; "" if there was nothing to change.
func (o Ops) edit(ctx context.Context, who, action, id string, change func(*document) (what string, err error)) (wire.SettingsSet, error) {
	for range 10 {
		st, err := o.Srv.Store.GetDeviceState(ctx, id)
		if err != nil {
			return wire.SettingsSet{}, err
		}
		top, err := decode(st.SettingsJSON)
		if err != nil {
			return wire.SettingsSet{}, err
		}
		what, err := change(&top)
		if err != nil {
			return wire.SettingsSet{}, err
		}
		if what == "" {
			return wire.SettingsSet{Version: st.SettingsVersion, Settings: json.RawMessage(st.SettingsJSON)}, nil
		}
		if len(top.Music.Playlists) == 0 {
			top.Music.Playlists = nil // left out of the document
		}
		doc, err := json.Marshal(top)
		if err != nil {
			return wire.SettingsSet{}, err
		}
		v, err := o.Srv.Store.ReplaceSettings(ctx, id, st.SettingsVersion, string(doc))
		if errors.Is(err, store.ErrChanged) {
			continue
		}
		if err != nil {
			return wire.SettingsSet{}, err
		}
		return wire.SettingsSet{Version: v, Settings: doc}, o.Srv.Store.Audit(ctx, who, action, id, what)
	}
	return wire.SettingsSet{}, errors.New("the settings keep changing, try again")
}

// SetHomeTitle changes the title on the phone's home page, "" for none.
func (o Ops) SetHomeTitle(ctx context.Context, who, id, title string) (string, error) {
	title = strings.TrimSpace(title)
	if err := checkTitle(title); err != nil {
		return "", err
	}
	set, err := o.edit(ctx, who, "home page title", id, func(d *document) (string, error) {
		if d.Home.Title == title {
			return "", nil
		}
		what := fmt.Sprintf("%q → %q", d.Home.Title, title)
		d.Home.Title = title
		return what, nil
	})
	if err != nil {
		return "", err
	}
	return o.push(ctx, id, wire.TypeSettingsSet, set, "Saved.")
}

func (o Ops) favorite(ctx context.Context, who, id string, c favorites.Command) (wire.SettingsSet, error) {
	return o.edit(ctx, who, "favorites", id, func(d *document) (string, error) {
		l, did, err := favorites.Apply(d.Music.Playlists, c)
		d.Music.Playlists = l
		return did, err
	})
}

// Favorite is a change on the admin page.
func (o Ops) Favorite(ctx context.Context, who, id string, c favorites.Command) (string, error) {
	c.Name = strings.TrimSpace(c.Name)
	set, err := o.favorite(ctx, who, id, c)
	if err != nil {
		return "", err
	}
	return o.push(ctx, id, wire.TypeSettingsSet, set, "Saved.")
}

// PhoneFavorite is a change on the phone. It returns the settings as they are
// now, for the phone to use at once.
func (o Ops) PhoneFavorite(ctx context.Context, id string, c favorites.Command) (wire.SettingsSet, error) {
	switch c.Do {
	case "add":
		c.Name = favorites.ShortName(c.Name)
	case "rename":
		c.Name = strings.TrimSpace(c.Name)
	case "remove", "move":
	default:
		return wire.SettingsSet{}, fmt.Errorf("%w: unknown change %q", favorites.ErrInvalid, c.Do)
	}
	return o.favorite(ctx, "the phone", id, c)
}
