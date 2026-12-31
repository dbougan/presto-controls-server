// Package ops holds what an admin can do. The web page and the command line
// share it, so both check and log the same way.
package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"presto-controls-server/internal/api"
	"presto-controls-server/internal/hub"
	"presto-shared/wire"
)

// Ops runs admin actions.
type Ops struct{ Srv *api.Server }

// push sends a request to the device and puts the outcome into words.
func (o Ops) push(ctx context.Context, id, typ string, body any, done string) (string, error) {
	ack, err := o.Srv.Hub.Request(ctx, id, typ, body)
	switch {
	case errors.Is(err, hub.ErrOffline):
		return "Saved. The device is offline and gets it when it connects.", nil
	case err != nil:
		return "", fmt.Errorf("saved, but the device did not confirm: %w", err)
	case !ack.OK:
		return "", fmt.Errorf("the device refused: %+v", ack.Error)
	}
	return done, nil
}

// SetSettings checks, stores and pushes a settings document.
func (o Ops) SetSettings(ctx context.Context, who, id, doc string) (string, error) {
	if err := Validate(doc); err != nil {
		return "", err
	}
	old, err := o.Srv.Store.GetDeviceState(ctx, id)
	if err != nil {
		return "", err
	}
	v, err := o.Srv.Store.SetSettings(ctx, id, doc)
	if err != nil {
		return "", err
	}
	if err := o.Srv.Store.Audit(ctx, who, "settings", id, old.SettingsJSON+" → "+doc); err != nil {
		return "", err
	}
	return o.push(ctx, id, wire.TypeSettingsSet,
		wire.SettingsSet{Version: v, Settings: json.RawMessage(doc)}, fmt.Sprintf("Settings saved (version %d).", v))
}

// Rename changes a phone's name.
func (o Ops) Rename(ctx context.Context, who, id, name string) error {
	if err := o.Srv.Store.SetName(ctx, id, name); err != nil {
		return err
	}
	return o.Srv.Store.Audit(ctx, who, "rename", id, name)
}

// Revoke locks an identity out for good.
func (o Ops) Revoke(ctx context.Context, who, id string) error {
	if err := o.Srv.Store.Revoke(ctx, id); err != nil {
		return err
	}
	o.Srv.Hub.Kick(id)
	_ = o.Srv.Store.AddEvent(ctx, id, "revoked", wire.SeverityWarning, "")
	return o.Srv.Store.Audit(ctx, who, "revoke", id, "")
}

// Approve accepts an enrollment request.
func (o Ops) Approve(ctx context.Context, who, requestID, name string) error {
	ident, err := o.Srv.Approve(ctx, requestID, name)
	if err != nil {
		return err
	}
	return o.Srv.Store.Audit(ctx, who, "approve "+ident.Kind, ident.ID, name)
}

// Reject refuses one.
func (o Ops) Reject(ctx context.Context, who, requestID string) error {
	if err := o.Srv.Reject(ctx, requestID); err != nil {
		return err
	}
	return o.Srv.Store.Audit(ctx, who, "reject enrollment", "", requestID)
}
