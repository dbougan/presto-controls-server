// Package alerts raises and clears alerts and sends them to the configured
// channels. Texts stay minimal: device name, what happened, numbers.
package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"presto-controls-server/internal/api"
	"presto-controls-server/internal/store"
	"presto-shared/wire"
)

// Severity order.
var rank = map[string]int{wire.SeverityInfo: 0, wire.SeverityWarning: 1, wire.SeverityCritical: 2}

// AtLeast reports whether sev is at least min.
func AtLeast(sev, min string) bool { return rank[sev] >= rank[min] }

// Alert is what channels send.
type Alert struct {
	DeviceName string
	Kind       string
	Severity   string
	Text       string // complete one-line text
	Resolved   bool
	Time       time.Time
}

// Channel delivers alerts somewhere. Implementations: email,
// webhook. The dashboard is the alerts table itself.
type Channel interface {
	Name() string
	MinSeverity() string
	Send(ctx context.Context, a Alert) error
}

// Thresholds are the alert settings (settings.md).
type Thresholds struct {
	OfflineAfter  time.Duration
	CrashesPerDay int
}

// DefaultThresholds are the proposed values from settings.md.
func DefaultThresholds() Thresholds {
	return Thresholds{OfflineAfter: 2 * time.Minute, CrashesPerDay: 3}
}

// Online reports whether a device has an open channel.
type Online func(id string) bool

// Engine evaluates conditions and forwards events.
type Engine struct {
	Store      *store.Store
	Online     Online
	Channels   []Channel
	Thresholds Thresholds
	Log        *slog.Logger
	Now        func() time.Time // for tests

	// ServerCertExpiry is when the server's own certificate ends (zero = unknown).
	ServerCertExpiry time.Time
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Run evaluates every interval until ctx ends.
func (e *Engine) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := e.Tick(ctx); err != nil {
			e.Log.Error("alerts", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// certWarn is how long before expiry a certificate is reported.
const certWarn = 60 * 24 * time.Hour

// condition is a state that is either true (alert active) or not.
type condition struct {
	key, device, kind, severity, text string
}

// Tick runs one evaluation.
func (e *Engine) Tick(ctx context.Context) error {
	ids, err := e.Store.ListIdentities(ctx, wire.KindDevice)
	if err != nil {
		return err
	}
	names := map[string]string{"server": "Server"}
	var conds []condition
	for _, id := range ids {
		names[id.ID] = displayName(id)
		if id.Revoked {
			continue
		}
		c, err := e.deviceConditions(ctx, id)
		if err != nil {
			return err
		}
		conds = append(conds, c...)
	}
	if left := e.ServerCertExpiry.Sub(e.now()); !e.ServerCertExpiry.IsZero() && left < certWarn {
		conds = append(conds, condition{key: "cert_expiry:server", device: "server", kind: "cert_expiry",
			severity: wire.SeverityCritical,
			text:     "server certificate expires on " + e.ServerCertExpiry.Format(time.DateOnly) + "; phones can't connect then"})
	}
	if err := e.reconcile(ctx, conds, names); err != nil {
		return err
	}
	return e.forwardEvents(ctx, names)
}

func displayName(id store.Identity) string {
	if id.Name != "" {
		return id.Name
	}
	return "Device " + id.ID[:8]
}

func dur(d time.Duration) string {
	switch {
	case d >= time.Hour:
		return fmt.Sprintf("%.1f h", d.Hours())
	default:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
}

func (e *Engine) deviceConditions(ctx context.Context, id store.Identity) ([]condition, error) {
	now := e.now()
	var out []condition
	add := func(kind, sev, text string) {
		out = append(out, condition{key: kind + ":" + id.ID, device: id.ID, kind: kind, severity: sev, text: text})
	}

	// Offline. A device never seen is not "offline" yet.
	if !e.Online(id.ID) && id.LastSeen != nil && now.Sub(*id.LastSeen) >= e.Thresholds.OfflineAfter {
		add("offline", wire.SeverityCritical, "offline for "+dur(now.Sub(*id.LastSeen)))
	}

	// Certificates: without a valid one the device can't connect.
	if left := id.NotAfter.Sub(now); left < certWarn {
		sev := wire.SeverityWarning
		if left < certWarn/4 {
			sev = wire.SeverityCritical
		}
		add("cert_expiry", sev, "device certificate expires on "+id.NotAfter.Format(time.DateOnly))
	}

	ds, err := e.Store.GetDeviceState(ctx, id.ID)
	if err != nil {
		return nil, err
	}

	if ds.StatusJSON == "" {
		return out, nil
	}
	var st api.Status
	if err := json.Unmarshal([]byte(ds.StatusJSON), &st); err != nil {
		return out, nil
	}
	// Above its charge limit the phone cuts itself off from the charger and
	// reports "unplugged" until it has drained to the limit, so only a level
	// below the limit means the power is really gone.
	limit := st.Power.ChargeLimitPct
	if limit == 0 {
		limit = 80 // phones that do not report one
	}
	if st.Power.OnBattery && st.Power.BatteryPct < limit {
		add("on_battery", wire.SeverityCritical, fmt.Sprintf("on battery (%d%%), check the power", st.Power.BatteryPct))
	}
	// Android's own heat level: 2 = moderate, 3 = severe and above.
	if st.Thermal.Status >= 2 {
		sev := wire.SeverityWarning
		if st.Thermal.Status >= 3 {
			sev = wire.SeverityCritical
		}
		add("hot", sev, fmt.Sprintf("phone is hot: thermal status %s (headroom %.2f)",
			thermalName(st.Thermal.Status), st.Thermal.Headroom))
	}
	if st.Crashes24h >= e.Thresholds.CrashesPerDay {
		add("crashes", wire.SeverityWarning, fmt.Sprintf("%d app crashes in 24 h", st.Crashes24h))
	}
	return out, nil
}

// reconcile raises new conditions and clears ones that went away.
func (e *Engine) reconcile(ctx context.Context, conds []condition, names map[string]string) error {
	active, err := e.Store.ActiveAlertKeys(ctx)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, c := range conds {
		want[c.key] = true
		if _, ok := active[c.key]; ok {
			continue
		}
		if _, err := e.Store.AddAlert(ctx, store.Alert{Key: c.key, DeviceID: c.device, Kind: c.kind,
			Severity: c.severity, Text: c.text}, false); err != nil {
			return err
		}
		e.send(ctx, Alert{DeviceName: names[c.device], Kind: c.kind, Severity: c.severity, Text: c.text, Time: e.now()})
	}
	for key, id := range active {
		if want[key] {
			continue
		}
		if err := e.Store.ClearAlert(ctx, id); err != nil {
			return err
		}
		kind, dev, _ := strings.Cut(key, ":")
		dev, _, _ = strings.Cut(dev, ":")
		e.send(ctx, Alert{DeviceName: names[dev], Kind: kind, Severity: wire.SeverityInfo,
			Text: resolvedText(kind), Resolved: true, Time: e.now()})
	}
	return nil
}

func resolvedText(kind string) string {
	switch kind {
	case "offline":
		return "back online"
	case "on_battery":
		return "power is back"
	case "hot":
		return "temperature back to normal"
	case "cert_expiry":
		return "certificate renewed"
	default:
		return kind + " resolved"
	}
}

func (e *Engine) oneShot(ctx context.Context, c condition, name string) {
	if _, err := e.Store.AddAlert(ctx, store.Alert{Key: c.key, DeviceID: c.device, Kind: c.kind,
		Severity: c.severity, Text: c.text}, true); err != nil {
		e.Log.Error("store alert", "err", err)
	}
	e.send(ctx, Alert{DeviceName: name, Kind: c.kind, Severity: c.severity, Text: c.text, Time: e.now()})
}

// eventAlerts maps device/server events to alert texts. Events not listed
// with severity warning or higher are forwarded with their kind as text.
var eventText = map[string]string{
	"enroll_requested": "new enrollment request, waiting for approval",
	"server_storage":   "server storage filling up",
	"revoked":          "device revoked",
}

// quiet events are logged but never alerted.
var quiet = map[string]bool{"connected": true, "disconnected": true, "enroll_approved": true}

func (e *Engine) forwardEvents(ctx context.Context, names map[string]string) error {
	lastStr, err := e.Store.GetKV(ctx, "alerts.last_event")
	if err != nil {
		return err
	}
	var last int64
	if lastStr == "" {
		// First run: don't replay history.
		last, err = e.Store.LastEventID(ctx)
		if err != nil {
			return err
		}
	} else {
		fmt.Sscan(lastStr, &last)
	}
	evs, err := e.Store.EventsAfter(ctx, last, 500)
	if err != nil {
		return err
	}
	for _, ev := range evs {
		last = ev.ID
		if quiet[ev.Kind] || !AtLeast(ev.Severity, wire.SeverityWarning) {
			continue
		}
		text := eventText[ev.Kind]
		if text == "" {
			text = strings.ReplaceAll(ev.Kind, "_", " ")
		}
		text += detailSuffix(ev.Kind, ev.DetailJSON)
		name := names[ev.DeviceID]
		if name == "" {
			name = "Device " + ev.DeviceID[:min(8, len(ev.DeviceID))]
		}
		e.oneShot(ctx, condition{key: "event:" + fmt.Sprint(ev.ID), device: ev.DeviceID, kind: ev.Kind,
			severity: ev.Severity, text: text}, name)
	}
	return e.Store.SetKV(ctx, "alerts.last_event", fmt.Sprint(last))
}

// detailSuffix adds the numbers that matter, never contents.
func detailSuffix(kind, detail string) string {
	var d map[string]any
	if json.Unmarshal([]byte(detail), &d) != nil {
		return ""
	}
	switch kind {
	case "server_storage":
		return fmt.Sprintf(" (%.0f%% used)", d["used_pct"])
	}
	return ""
}

func (e *Engine) send(ctx context.Context, a Alert) {
	e.Log.Warn("alert", "device", a.DeviceName, "kind", a.Kind, "severity", a.Severity, "text", a.Text)
	for _, ch := range e.Channels {
		if !AtLeast(a.Severity, ch.MinSeverity()) && !a.Resolved {
			continue
		}
		if a.Resolved && ch.MinSeverity() == wire.SeverityCritical {
			continue
		}
		go func(ch Channel) {
			// Retry a few times (mail server or Discord briefly down).
			for i, wait := range []time.Duration{0, 10 * time.Second, time.Minute, 5 * time.Minute} {
				time.Sleep(wait)
				sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
				err := ch.Send(sctx, a)
				cancel()
				if err == nil {
					return
				}
				e.Log.Error("alert channel failed", "channel", ch.Name(), "attempt", i+1, "err", err)
			}
		}(ch)
	}
}

// Test sends a test alert to every channel and reports the results.
func (e *Engine) Test(ctx context.Context) map[string]error {
	out := map[string]error{}
	a := Alert{DeviceName: "Server", Kind: "test", Severity: wire.SeverityCritical,
		Text: "test alert from the Presto server", Time: e.now()}
	for _, ch := range e.Channels {
		out[ch.Name()] = ch.Send(ctx, a)
	}
	return out
}

// Line formats an alert as one line (email subject, webhook text).
func Line(a Alert) string {
	prefix := ""
	switch {
	case a.Resolved:
		prefix = "OK: "
	case a.Severity == wire.SeverityCritical:
		prefix = "CRITICAL: "
	}
	return fmt.Sprintf("%s%s: %s", prefix, a.DeviceName, a.Text)
}

// thermalName names Android's PowerManager thermal status values.
func thermalName(s int) string {
	names := []string{"none", "light", "moderate", "severe", "critical", "emergency", "shutdown"}
	if s >= 0 && s < len(names) {
		return names[s]
	}
	return fmt.Sprint(s)
}
