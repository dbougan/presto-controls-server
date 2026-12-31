// Package hub manages the devices' control channels: one
// WebSocket per device, hello/welcome, status and events, server→device
// requests with acks, keepalive and offline detection.
package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"presto-controls-server/internal/store"
	"presto-shared/wire"
)

// Timing.
const (
	PingInterval = 20 * time.Second
	PingTimeout  = 10 * time.Second
	WriteTimeout = 10 * time.Second
	AckTimeout   = 30 * time.Second
)

// ErrOffline means the device has no open channel.
var ErrOffline = errors.New("device offline")

// Hub tracks connected devices.
type Hub struct {
	store *store.Store
	log   *slog.Logger

	mu    sync.Mutex
	conns map[string]*conn
}

type conn struct {
	id     string
	ws     *websocket.Conn
	out    chan wire.Envelope
	ctx    context.Context
	cancel context.CancelFunc

	mu   sync.Mutex
	acks map[string]chan wire.Ack
}

type hello struct {
	AppVersion      string `json:"app_version"`
	OSBuild         string `json:"os_build"`
	SettingsVersion int64  `json:"settings_version"`
}

type welcome struct {
	ServerTime time.Time       `json:"server_time"`
	Settings   json.RawMessage `json:"settings,omitempty"` // a wire.SettingsSet
}

// New creates a hub.
func New(st *store.Store, log *slog.Logger) *Hub {
	return &Hub{store: st, log: log, conns: map[string]*conn{}}
}

// Online reports whether a device has an open channel.
func (h *Hub) Online(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.conns[id]
	return ok
}

// Kick closes a device's channel (e.g. after revocation).
func (h *Hub) Kick(id string) {
	h.mu.Lock()
	c := h.conns[id]
	h.mu.Unlock()
	if c != nil {
		c.ws.Close(websocket.StatusPolicyViolation, "revoked")
		c.cancel()
	}
}

// Serve runs a device's channel until it closes. A newer connection from the
// same device replaces an older one.
func (h *Hub) Serve(ctx context.Context, id string, ws *websocket.Conn) {
	ws.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(ctx)
	c := &conn{id: id, ws: ws, out: make(chan wire.Envelope, 32), ctx: ctx, cancel: cancel,
		acks: map[string]chan wire.Ack{}}

	h.mu.Lock()
	if old := h.conns[id]; old != nil {
		old.ws.Close(websocket.StatusGoingAway, "replaced by a newer connection")
		old.cancel()
	}
	h.conns[id] = c
	h.mu.Unlock()
	h.log.Info("device connected", "device", id)
	_ = h.store.Touch(ctx, id)
	_ = h.store.AddEvent(context.Background(), id, "connected", wire.SeverityInfo, "")

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); h.writeLoop(c) }()
	go func() { defer wg.Done(); h.pingLoop(c) }()
	err := h.readLoop(c)
	cancel()
	wg.Wait()

	h.mu.Lock()
	if h.conns[id] == c {
		delete(h.conns, id)
	}
	h.mu.Unlock()
	ws.CloseNow()
	h.log.Info("device disconnected", "device", id, "err", err)
	_ = h.store.AddEvent(context.Background(), id, "disconnected", wire.SeverityInfo, "")
}

func (h *Hub) writeLoop(c *conn) {
	for {
		select {
		case <-c.ctx.Done():
			return
		case env := <-c.out:
			wctx, cancel := context.WithTimeout(c.ctx, WriteTimeout)
			err := wsjson.Write(wctx, c.ws, env)
			cancel()
			if err != nil {
				h.log.Warn("write failed", "device", c.id, "err", err)
				c.cancel()
				return
			}
		}
	}
}

func (h *Hub) pingLoop(c *conn) {
	t := time.NewTicker(PingInterval)
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(c.ctx, PingTimeout)
			err := c.ws.Ping(pctx)
			cancel()
			if err != nil {
				h.log.Warn("ping failed", "device", c.id, "err", err)
				c.cancel()
				return
			}
		}
	}
}

func (h *Hub) readLoop(c *conn) error {
	for {
		var env wire.Envelope
		if err := wsjson.Read(c.ctx, c.ws, &env); err != nil {
			return err
		}
		_ = h.store.Touch(c.ctx, c.id)
		if err := h.handle(c, env); err != nil {
			h.log.Warn("message failed", "device", c.id, "type", env.Type, "err", err)
		}
	}
}

func (h *Hub) handle(c *conn, env wire.Envelope) error {
	ctx := c.ctx
	switch env.Type {
	case wire.TypeHello:
		var hi hello
		if err := json.Unmarshal(env.Body, &hi); err != nil {
			return err
		}
		h.log.Info("hello", "device", c.id, "app", hi.AppVersion, "os", hi.OSBuild,
			"settings_version", hi.SettingsVersion)
		ds, err := h.store.GetDeviceState(ctx, c.id)
		if err != nil {
			return err
		}
		w := welcome{ServerTime: time.Now().UTC()}
		// The phone only takes newer settings. If it's ahead, it comes from
		// another server or this one was restored from a backup.
		if hi.SettingsVersion > ds.SettingsVersion {
			if ds.SettingsVersion, err = h.store.SettingsAbove(ctx, c.id, hi.SettingsVersion); err != nil {
				return err
			}
		}
		if ds.SettingsVersion > hi.SettingsVersion {
			body, err := json.Marshal(wire.SettingsSet{Version: ds.SettingsVersion,
				Settings: json.RawMessage(ds.SettingsJSON)})
			if err != nil {
				return err
			}
			w.Settings = body
		}
		return h.enqueue(c, wire.TypeWelcome, w)

	case wire.TypeStatus:
		if !json.Valid(env.Body) {
			return errors.New("invalid status JSON")
		}
		return h.store.SaveStatus(ctx, c.id, string(env.Body))

	case wire.TypeEvent:
		var ev wire.Event
		if err := json.Unmarshal(env.Body, &ev); err != nil {
			return err
		}
		h.log.Info("event", "device", c.id, "kind", ev.Kind, "severity", ev.Severity)
		return h.store.AddEvent(ctx, c.id, ev.Kind, ev.Severity, string(ev.Detail))

	case wire.TypeAck:
		var ack wire.Ack
		if err := json.Unmarshal(env.Body, &ack); err != nil {
			return err
		}
		c.mu.Lock()
		ch := c.acks[ack.Ref]
		delete(c.acks, ack.Ref)
		c.mu.Unlock()
		if ch != nil {
			ch <- ack
		}
		return nil

	default:
		return fmt.Errorf("unknown message type %q", env.Type)
	}
}

func (h *Hub) enqueue(c *conn, typ string, body any) error {
	env, err := wire.NewEnvelope(typ, body)
	if err != nil {
		return err
	}
	select {
	case c.out <- env:
		return nil
	case <-c.ctx.Done():
		return ErrOffline
	}
}

// Request sends a message to a device and waits for its ack.
func (h *Hub) Request(ctx context.Context, id, typ string, body any) (wire.Ack, error) {
	h.mu.Lock()
	c := h.conns[id]
	h.mu.Unlock()
	if c == nil {
		return wire.Ack{}, ErrOffline
	}
	env, err := wire.NewEnvelope(typ, body)
	if err != nil {
		return wire.Ack{}, err
	}
	ch := make(chan wire.Ack, 1)
	c.mu.Lock()
	c.acks[env.ID] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.acks, env.ID)
		c.mu.Unlock()
	}()
	select {
	case c.out <- env:
	case <-c.ctx.Done():
		return wire.Ack{}, ErrOffline
	case <-ctx.Done():
		return wire.Ack{}, ctx.Err()
	}
	timeout := time.NewTimer(AckTimeout)
	defer timeout.Stop()
	select {
	case ack := <-ch:
		return ack, nil
	case <-c.ctx.Done():
		return wire.Ack{}, ErrOffline
	case <-ctx.Done():
		return wire.Ack{}, ctx.Err()
	case <-timeout.C:
		return wire.Ack{}, errors.New("no ack from device")
	}
}

// ConnectedIDs takes a snapshot without holding the lock during room lookups.
func (h *Hub) ConnectedIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := make([]string, 0, len(h.conns))
	for id := range h.conns {
		ids = append(ids, id)
	}
	return ids
}

// Notify is for replaceable snapshots. Never block other rooms or wait for an ack.
// A full queue is repaired by the phone's periodic read.
func (h *Hub) Notify(id, typ string, body any) {
	env, err := wire.NewEnvelope(typ, body)
	if err != nil {
		return
	}
	env.ID = ""
	h.mu.Lock()
	defer h.mu.Unlock()
	if c := h.conns[id]; c != nil {
		select {
		case c.out <- env:
		default:
		}
	}
}
