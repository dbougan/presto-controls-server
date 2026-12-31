package alerts

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"presto-controls-server/internal/api"
	"presto-controls-server/internal/store"
	"presto-shared/wire"
)

type memChannel struct {
	mu   sync.Mutex
	sent []Alert
}

func (m *memChannel) Name() string        { return "mem" }
func (m *memChannel) MinSeverity() string { return wire.SeverityInfo }
func (m *memChannel) Send(_ context.Context, a Alert) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, a)
	return nil
}

func (m *memChannel) take() []Alert {
	time.Sleep(50 * time.Millisecond) // sends are async
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.sent
	m.sent = nil
	return out
}

func lines(as []Alert) []string {
	var out []string
	for _, a := range as {
		out = append(out, Line(a))
	}
	return out
}

func TestEngine(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dev := "0123456789abcdef0123456789abcdef"
	if err := st.PutIdentity(ctx, store.Identity{ID: dev, Kind: wire.KindDevice, Name: "Stage left",
		CertPEM: "x", NotAfter: time.Now().Add(1000 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	online := true
	ch := &memChannel{}
	e := &Engine{Store: st, Online: func(string) bool { return online }, Channels: []Channel{ch},
		Thresholds: DefaultThresholds(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return now }}

	// Nothing wrong yet.
	_ = st.Touch(ctx, dev)
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := ch.take(); len(got) != 0 {
		t.Fatalf("unexpected: %v", lines(got))
	}

	// On battery → one alert, once.
	var s api.Status
	s.Power.OnBattery, s.Power.BatteryPct = true, 76
	b, _ := json.Marshal(s)
	_ = st.SaveStatus(ctx, dev, string(b))
	_ = e.Tick(ctx)
	got := lines(ch.take())
	if len(got) != 1 {
		t.Fatalf("want 1 alert, got %v", got)
	}
	_ = e.Tick(ctx)
	if got := ch.take(); len(got) != 0 {
		t.Fatalf("repeated: %v", lines(got))
	}

	// Power back → resolved.
	s.Power.OnBattery = false
	b, _ = json.Marshal(s)
	_ = st.SaveStatus(ctx, dev, string(b))
	_ = e.Tick(ctx)
	got = lines(ch.take())
	if len(got) != 1 || got[0] != "OK: Stage left: power is back" {
		t.Fatalf("resolve: %v", got)
	}

	// Hot phone (raw thermal status) → critical, then resolved when cool.
	s.Thermal.Status, s.Thermal.Headroom = 5, 1.22
	b, _ = json.Marshal(s)
	_ = st.SaveStatus(ctx, dev, string(b))
	_ = e.Tick(ctx)
	got = lines(ch.take())
	if len(got) != 1 || got[0] != "CRITICAL: Stage left: phone is hot: thermal status emergency (headroom 1.22)" {
		t.Fatalf("hot: %v", got)
	}
	s.Thermal.Status, s.Thermal.Headroom = 1, 0.8
	b, _ = json.Marshal(s)
	_ = st.SaveStatus(ctx, dev, string(b))
	_ = e.Tick(ctx)
	got = lines(ch.take())
	if len(got) != 1 || got[0] != "OK: Stage left: temperature back to normal" {
		t.Fatalf("cooled: %v", got)
	}

	// Offline for 3 min.
	online = false
	now = now.Add(3 * time.Minute)
	_ = e.Tick(ctx)
	got = lines(ch.take())
	if len(got) != 1 || got[0] != "CRITICAL: Stage left: offline for 3 min" {
		t.Fatalf("offline: %v", got)
	}

	online = true
	_ = st.Touch(ctx, dev)
	now = time.Now()
	_ = e.Tick(ctx)
	if got = lines(ch.take()); len(got) != 1 || got[0] != "OK: Stage left: back online" {
		t.Fatalf("back: %v", got)
	}

	// Events at warning+ are forwarded; quiet ones are not.
	_ = st.AddEvent(ctx, dev, "connected", wire.SeverityInfo, "")
	_ = st.AddEvent(ctx, "server", "server_storage", wire.SeverityCritical, `{"used_pct":91.2,"threshold":90}`)
	_ = e.Tick(ctx)
	got = lines(ch.take())
	if len(got) != 1 || got[0] != "CRITICAL: Server: server storage filling up (91% used)" {
		t.Fatalf("events: %v", got)
	}
}

func TestCertExpiry(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now()
	if err := st.PutIdentity(ctx, store.Identity{ID: "0123456789abcdef0123456789abcdef", Kind: wire.KindDevice,
		Name: "Stage left", CertPEM: "x", NotAfter: now.Add(100 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	ch := &memChannel{}
	e := &Engine{Store: st, Online: func(string) bool { return true }, Channels: []Channel{ch},
		Thresholds: DefaultThresholds(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return now }, ServerCertExpiry: now.Add(110 * 24 * time.Hour)}
	for _, step := range []struct{ days, want int }{{0, 0}, {41, 1}, {1, 0}, {10, 1}} { // none, device, no repeat, server
		now = now.Add(time.Duration(step.days) * 24 * time.Hour)
		if err := e.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if got := ch.take(); len(got) != step.want {
			t.Fatalf("after %d more days: %v", step.days, lines(got))
		}
	}
}
