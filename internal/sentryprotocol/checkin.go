package sentryprotocol

import (
	"encoding/json"
	"errors"
)

// CheckInSchedule is the schedule an SDK advertises with its first check-in.
// type is either "crontab" (value "0 2 * * *") or "interval" (value "1h").
type CheckInSchedule struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// CheckInConfig is the optional monitor_config attached to a check-in. It is
// only applied when a monitor is auto-created: operator edits stay authoritative.
type CheckInConfig struct {
	Schedule      CheckInSchedule `json:"schedule"`
	CheckinMargin *int            `json:"checkin_margin"`
	MaxRuntime    *int            `json:"max_runtime"`
	Timezone      string          `json:"timezone"`
}

// CheckIn is a monitor check-in envelope item (type "check_in"). duration is
// in seconds, as sent by the SDKs.
type CheckIn struct {
	MonitorSlug   string         `json:"monitor_slug"`
	Status        string         `json:"status"`
	CheckInID     string         `json:"check_in_id"`
	Duration      float64        `json:"duration"`
	Environment   string         `json:"environment"`
	Release       string         `json:"release"`
	MonitorConfig *CheckInConfig `json:"monitor_config"`
}

// ParseCheckIn decodes one check_in item payload.
func ParseCheckIn(payload []byte) (*CheckIn, error) {
	var in CheckIn
	if err := json.Unmarshal(payload, &in); err != nil {
		return nil, err
	}
	if in.MonitorSlug == "" {
		return nil, errors.New("check-in missing monitor_slug")
	}
	return &in, nil
}
