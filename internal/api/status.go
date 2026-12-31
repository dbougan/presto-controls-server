package api

import (
	"encoding/json"

	"presto-shared/wire"
)

// Status is what a phone reports every 30 s. Other parts of the phone's
// software may add fields of their own; those are kept but not shown.
type Status struct {
	Storage struct {
		FreeBytes  int64 `json:"free_bytes"`
		TotalBytes int64 `json:"total_bytes"`
	} `json:"storage"`
	Power struct {
		BatteryPct     int     `json:"battery_pct"`
		OnBattery      bool    `json:"on_battery"`
		ChargeLimitPct int     `json:"charge_limit_pct"`
		TempC          float64 `json:"temp_c"`
	} `json:"power"`
	Thermal struct {
		Status   int     `json:"status"` // Android's: 2 = moderate, 3 = severe
		Headroom float64 `json:"headroom"`
	} `json:"thermal"`
	Versions struct {
		App string `json:"app"`
		OS  string `json:"os"`
	} `json:"versions"`
	Security struct {
		OEMUnlockAllowed *bool `json:"oem_unlock_allowed"`
	} `json:"security"`
	UptimeS    int64              `json:"uptime_s"`
	Crashes24h int                `json:"crashes_24h"`
	Music      json.RawMessage    `json:"music,omitempty"`
	Update     *wire.UpdateStatus `json:"update,omitempty"`
}
