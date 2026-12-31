package web

import (
	"encoding/json"
	"fmt"
	"strings"

	"presto-controls-server/internal/store"
)

// event is one line of "Recent events": words where we have them, the raw
// detail otherwise, so nothing is hidden.
type event struct {
	store.Event
	Text, Raw string
}

func describe(e store.Event) event {
	var d map[string]any
	_ = json.Unmarshal([]byte(e.DetailJSON), &d)
	str := func(k string) string {
		if v, ok := d[k]; ok && v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	out := event{Event: e}
	switch e.Kind {
	case "connected":
		out.Text = "Connected"
	case "disconnected":
		out.Text = "Disconnected"
	case "enroll_requested":
		out.Text = "Asked to join"
	case "enroll_approved":
		out.Text = "Approved"
	case "revoked":
		out.Text = "Removed"
	case "low_battery_shutdown":
		out.Text = "Shut down: battery at " + str("battery_pct") + "%"
	case "app_crash":
		out.Text = fmt.Sprintf("Part of the app ended (%s): %s", str("part"), str("what"))
		if str("trace") != "" {
			out.Raw = e.DetailJSON
		}
	case "crash_loop":
		out.Text = "The phone restarted itself: " + str("crashes") + " crashes in 10 minutes"
		if str("trace") != "" {
			out.Raw = e.DetailJSON
		}
	case "server_storage":
		out.Text = "Server storage " + str("used_pct") + "% full"
	case "update_installed":
		out.Text = "Installed system " + str("version")
	case "update_failed":
		out.Text = "Update " + str("version") + " failed: " + str("error")
	default:
		out.Text, out.Raw = strings.ReplaceAll(e.Kind, "_", " "), e.DetailJSON
	}
	return out
}
