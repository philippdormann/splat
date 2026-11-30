// Package crons implements Sentry-compatible monitor check-ins: it records
// check-ins, watches schedules, and opens/resolves ordinary Splat issues for
// missed, failed and overlong jobs so existing alert rules keep working.
package crons

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a monitor's recurrence in its own timezone.
type Schedule struct {
	Kind     string // "crontab" or "interval"
	Value    string
	Location *time.Location
}

// maxScheduleLookahead bounds the crontab search so a typo can never spin
// forever. Five years covers every valid calendar expression, including Feb 29.
const maxScheduleLookahead = 5 * 365 * 24 * 60

// ParseSchedule validates a schedule and resolves its timezone.
func ParseSchedule(kind, value, tz string) (Schedule, error) {
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return Schedule{}, fmt.Errorf("invalid timezone %q: %w", tz, err)
	}
	s := Schedule{Kind: strings.ToLower(strings.TrimSpace(kind)), Value: strings.TrimSpace(value), Location: loc}
	switch s.Kind {
	case "crontab":
		if _, err := parseCrontab(s.Value); err != nil {
			return Schedule{}, err
		}
	case "interval":
		if _, _, err := parseInterval(s.Value); err != nil {
			return Schedule{}, err
		}
	default:
		return Schedule{}, fmt.Errorf("unsupported schedule type %q", kind)
	}
	return s, nil
}

// Next returns the first scheduled instant strictly after "after", in UTC.
// Crontab fields are matched against wall-clock time in the monitor's zone,
// which keeps "0 2 * * *" at 02:00 local across DST transitions.
func (s Schedule) Next(after time.Time) time.Time {
	if s.Kind == "interval" {
		n, unit, err := parseInterval(s.Value)
		if err != nil {
			return after.Add(time.Hour)
		}
		switch unit {
		case "d", "w":
			days := n
			if unit == "w" {
				days *= 7
			}
			// Calendar days keep the local hour stable across DST.
			return after.In(s.Location).AddDate(0, 0, days).UTC()
		default:
			return after.Add(time.Duration(n) * time.Minute)
		}
	}

	fields, err := parseCrontab(s.Value)
	if err != nil {
		return after.Add(time.Hour)
	}
	local := after.In(s.Location)
	y, m, d := local.Date()
	h, min, _ := local.Clock()
	candidate := time.Date(y, m, d, h, min+1, 0, 0, s.Location)
	for i := 0; i < maxScheduleLookahead; i++ {
		if fields.match(candidate) {
			return candidate.UTC()
		}
		candidate = time.Date(candidate.Year(), candidate.Month(), candidate.Day(), candidate.Hour(), candidate.Minute()+1, 0, 0, s.Location)
	}
	return after.AddDate(5, 0, 0)
}

// crontab holds the allowed values of minute, hour, day-of-month, month and
// day-of-week. DOW uses 0=Sunday and also accepts 7 as Sunday.
type crontab struct {
	minute [60]bool
	hour   [24]bool
	dom    [32]bool
	month  [13]bool
	dow    [7]bool
	domAny bool
	dowAny bool
}

func (c crontab) match(t time.Time) bool {
	wd := int(t.Weekday())
	if !c.minute[t.Minute()] || !c.hour[t.Hour()] || !c.month[int(t.Month())] || !c.dom[t.Day()] {
		return false
	}
	// POSIX crontab: when both day fields are restricted, either one matches.
	if c.domAny {
		return c.dow[wd]
	}
	if c.dowAny {
		return c.dom[t.Day()]
	}
	return c.dow[wd] || c.dom[t.Day()]
}

func parseCrontab(value string) (crontab, error) {
	var c crontab
	fields := strings.Fields(value)
	if len(fields) != 5 {
		return c, fmt.Errorf("invalid crontab %q: want 5 fields", value)
	}
	bounds := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for i, field := range fields {
		values, err := parseCronField(field, bounds[i][0], bounds[i][1])
		if err != nil {
			return c, fmt.Errorf("invalid crontab %q: %w", value, err)
		}
		for _, v := range values {
			if i == 4 && v == 7 {
				v = 0 // both 0 and 7 mean Sunday
			}
			switch i {
			case 0:
				c.minute[v] = true
			case 1:
				c.hour[v] = true
			case 2:
				c.dom[v] = true
			case 3:
				c.month[v] = true
			case 4:
				c.dow[v] = true
			}
		}
	}
	c.domAny = strings.Trim(fields[2], " ") == "*" || strings.HasPrefix(fields[2], "*/")
	c.dowAny = strings.Trim(fields[4], " ") == "*" || strings.HasPrefix(fields[4], "*/")
	return c, nil
}

// parseCronField expands one crontab field (lists, ranges and steps) into the
// concrete values it selects.
func parseCronField(field string, lo, hi int) ([]int, error) {
	var out []int
	for _, part := range strings.Split(field, ",") {
		base, stepText, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepText)
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("bad step %q", part)
			}
			step = n
		}
		first, last := lo, hi
		if base != "*" {
			if from, to, ok := strings.Cut(base, "-"); ok {
				var err error
				first, err = strconv.Atoi(from)
				if err != nil {
					return nil, fmt.Errorf("bad range %q", part)
				}
				last, err = strconv.Atoi(to)
				if err != nil {
					return nil, fmt.Errorf("bad range %q", part)
				}
			} else {
				n, err := strconv.Atoi(base)
				if err != nil {
					return nil, fmt.Errorf("bad value %q", part)
				}
				first, last = n, n
			}
		}
		if first < lo || last > hi || first > last {
			return nil, fmt.Errorf("value out of range %q", part)
		}
		for v := first; v <= last; v += step {
			out = append(out, v)
		}
	}
	return out, nil
}

func parseInterval(value string) (int, string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) < 2 {
		return 0, "", fmt.Errorf("invalid interval %q", value)
	}
	unit := value[len(value)-1]
	switch unit {
	case 'm', 'h', 'd', 'w':
		n, err := strconv.Atoi(value[:len(value)-1])
		if err != nil || n <= 0 {
			return 0, "", fmt.Errorf("invalid interval %q", value)
		}
		return n, string(unit), nil
	default:
		return 0, "", fmt.Errorf("invalid interval %q", value)
	}
}
