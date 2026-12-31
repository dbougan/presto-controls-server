package lights

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// Phones is the part of the existing control channel used by live lighting.
type Phones interface {
	ConnectedIDs() []string
	Notify(id, typ string, body any)
}

// Watch owns a single subscription for all rooms. REST stays usable if HA
// refuses subscriptions, the connection goes away, or the phone is older.
func (s *Service) Watch(ctx context.Context, phones Phones, log *slog.Logger) {
	delay := time.Second
	for ctx.Err() == nil {
		c, err := s.connection(ctx)
		if err == nil && c.URL != "" {
			start := time.Now()
			err = s.subscribe(ctx, c, phones)
			if time.Since(start) > time.Minute {
				delay = time.Second
			}
			if err != nil && ctx.Err() == nil {
				log.Warn("Live lights disconnected, using polling", "retry", delay, "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
			delay = min(30*time.Second, delay*2)
		}
	}
}

type haMessage struct {
	Type    string `json:"type"`
	ID      int    `json:"id"`
	Success bool   `json:"success"`
	Event   struct {
		Data struct {
			ID  string `json:"entity_id"`
			New entity `json:"new_state"`
		} `json:"data"`
	} `json:"event"`
}

func (s *Service) subscribe(parent context.Context, c connection, phones Phones) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	setup, done := context.WithTimeout(ctx, 12*time.Second)
	defer done()
	url := "ws" + strings.TrimPrefix(c.URL, "http") + "/api/websocket"
	ws, _, err := websocket.Dial(setup, url, &websocket.DialOptions{HTTPClient: s.HTTP})
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(8 << 20)
	steps := []struct {
		want string
		send map[string]any
	}{
		{"auth_required", map[string]any{"type": "auth", "access_token": c.Token}},
		{"auth_ok", map[string]any{"type": "subscribe_events", "event_type": "state_changed", "id": 1}},
		{"result", nil},
	}
	for _, step := range steps {
		var m haMessage
		if err := wsjson.Read(setup, ws, &m); err != nil {
			return err
		}
		if m.Type != step.want || m.Type == "result" && (!m.Success || m.ID != 1) {
			return errors.New("Home Assistant subscription refused")
		}
		if step.send != nil {
			if err := wsjson.Write(setup, ws, step.send); err != nil {
				return err
			}
		}
	}
	s.live.Store(true)
	defer s.live.Store(false)
	// Ping alongside the reader so a silent network failure cannot stall it.
	go func() {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				next, err := s.connection(ctx)
				if err != nil || next != c {
					return
				}
				timeout, stop := context.WithTimeout(ctx, 5*time.Second)
				err = ws.Ping(timeout)
				stop()
				if err != nil {
					return
				}
			}
		}
	}()
	for {
		var m haMessage
		if err := wsjson.Read(ctx, ws, &m); err != nil {
			return err
		}
		data := m.Event.Data
		if m.Type == "event" && m.ID == 1 && strings.HasPrefix(data.ID, "light.") && data.New.ID == data.ID {
			s.publish(ctx, c, phones, data.New)
		}
	}
}

// The raw HA event may contain private attributes. Only send the same fields
// as a GET, and only to devices currently assigned to this exact room.
func (s *Service) publish(ctx context.Context, c connection, phones Phones, e entity) {
	for _, id := range phones.ConnectedIDs() {
		st, room, current, err := s.setup(ctx, id)
		if err != nil || current != c || room != e.ID {
			continue
		}
		st, _ = roomState(st, e)
		phones.Notify(id, "lights.state", st)
	}
}
