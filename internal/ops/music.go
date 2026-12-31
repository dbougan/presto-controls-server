package ops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"presto-controls-server/internal/hub"
)

// TypeMusicSignIn is the message that carries one, TypeMusicSignOut the one
// that makes the phone forget it.
const (
	TypeMusicSignIn  = "music.signin"
	TypeMusicSignOut = "music.signout"
)

// SignIn is a Spotify sign-in, good for 180 days.
type SignIn struct {
	ClientID     string    `json:"client_id"`
	RefreshToken string    `json:"refresh_token"`
	SignedInAt   time.Time `json:"signed_in_at"`
}

// MusicSignIn hands a Spotify sign-in to the phone. It isn't stored here, so
// the phone has to be online; the change log never holds the token.
func (o Ops) MusicSignIn(ctx context.Context, who, id string, b SignIn) (string, error) {
	ack, err := o.Srv.Hub.Request(ctx, id, TypeMusicSignIn, b)
	switch {
	case errors.Is(err, hub.ErrOffline):
		return "", errors.New("The phone is offline, so it did not get the sign-in. Try again when it's online.")
	case err != nil:
		return "", fmt.Errorf("The phone did not confirm the sign-in: %w", err)
	case !ack.OK:
		return "", errors.New("The phone refused the sign-in. Its system may be too old for music.")
	}
	if err := o.Srv.Store.Audit(ctx, who, "Spotify sign-in", id, ""); err != nil {
		return "", err
	}
	return "Done. The phone is signed in to Spotify until " + b.SignedInAt.AddDate(0, 0, 180).Local().Format("2 January 2006") + ".", nil
}

// MusicSignOut makes the phone stop the music and forget its Spotify sign-in,
// the only copy there is. The phone has to be online: nothing is kept for later.
func (o Ops) MusicSignOut(ctx context.Context, who, id string) (string, error) {
	ack, err := o.Srv.Hub.Request(ctx, id, TypeMusicSignOut, struct{}{})
	switch {
	case errors.Is(err, hub.ErrOffline):
		return "", errors.New("The phone is offline, so it is still signed in to Spotify. Try again when it's online.")
	case err != nil:
		return "", fmt.Errorf("The phone did not confirm the sign-out: %w", err)
	case !ack.OK:
		return "", errors.New("The phone did not sign out of Spotify. Its system may be too old for this.")
	}
	if err := o.Srv.Store.Audit(ctx, who, "Spotify sign-out", id, ""); err != nil {
		return "", err
	}
	return "Done. The phone is signed out of Spotify.", nil
}
