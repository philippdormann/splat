package crons

import (
	"testing"
	"time"
)

func TestParseScheduleValidation(t *testing.T) {
	for _, tc := range []struct{ kind, value, tz string }{
		{"crontab", "*/5 * * * *", "UTC"},
		{"interval", "30m", "Europe/Berlin"},
		{"interval", "1d", "UTC"},
	} {
		if _, err := ParseSchedule(tc.kind, tc.value, tc.tz); err != nil {
			t.Errorf("ParseSchedule(%q, %q, %q) = %v", tc.kind, tc.value, tc.tz, err)
		}
	}
	for _, tc := range []struct{ kind, value, tz string }{
		{"crontab", "* * * *", "UTC"},
		{"crontab", "60 * * * *", "UTC"},
		{"crontab", "0 2 * * MON", "UTC"},
		{"interval", "90", "UTC"},
		{"interval", "0h", "UTC"},
		{"interval", "1h", "Mars/Olympus"},
		{"calendar", "1h", "UTC"},
	} {
		if _, err := ParseSchedule(tc.kind, tc.value, tc.tz); err == nil {
			t.Errorf("ParseSchedule(%q, %q, %q) unexpectedly succeeded", tc.kind, tc.value, tc.tz)
		}
	}
}

func TestCrontabNext(t *testing.T) {
	s, err := ParseSchedule("crontab", "*/15 * * * *", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, 5, 4, 9, 7, 0, 0, time.UTC)
	want := time.Date(2026, 5, 4, 9, 15, 0, 0, time.UTC)
	if got := s.Next(after); !got.Equal(want) {
		t.Fatalf("Next = %v, want %v", got, want)
	}

	// Day-of-week uses 0=Sunday and accepts 7 as Sunday too.
	sun, _ := ParseSchedule("crontab", "0 0 * * 0", "UTC")
	sun7, _ := ParseSchedule("crontab", "0 0 * * 7", "UTC")
	from := time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC) // Wednesday
	wantSun := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	if got := sun.Next(from); !got.Equal(wantSun) {
		t.Fatalf("Sunday Next = %v, want %v", got, wantSun)
	}
	if got := sun7.Next(from); !got.Equal(wantSun) {
		t.Fatalf("7=Sunday Next = %v, want %v", got, wantSun)
	}
}

func TestCrontabNextAcrossDST(t *testing.T) {
	s, err := ParseSchedule("crontab", "0 2 * * *", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	loc, _ := time.LoadLocation("America/New_York")

	// Before the spring-forward transition: 02:00 EST (-05:00).
	before := time.Date(2026, 3, 5, 12, 0, 0, 0, time.UTC)
	got := s.Next(before)
	local := got.In(loc)
	if local.Hour() != 2 || local.Minute() != 0 || local.Day() != 6 {
		t.Fatalf("before DST Next = %v (local %v)", got, local)
	}
	if _, offset := local.Zone(); offset != -5*3600 {
		t.Fatalf("before DST offset = %d, want -18000", offset)
	}

	// 2026-03-08 02:00 does not exist (clocks jump to 03:00), so the
	// schedule resumes at 02:00 on the 9th, now EDT (-04:00).
	after := time.Date(2026, 3, 9, 12, 0, 0, 0, time.UTC)
	got = s.Next(after)
	local = got.In(loc)
	if local.Hour() != 2 || local.Day() != 10 {
		t.Fatalf("after DST Next = %v (local %v)", got, local)
	}
	if _, offset := local.Zone(); offset != -4*3600 {
		t.Fatalf("after DST offset = %d, want -14400", offset)
	}
}

func TestIntervalNext(t *testing.T) {
	s, err := ParseSchedule("interval", "30m", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, 5, 4, 10, 7, 0, 0, time.UTC)
	if got, want := s.Next(after), time.Date(2026, 5, 4, 10, 37, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("30m Next = %v, want %v", got, want)
	}

	// Calendar intervals keep the wall-clock hour across DST.
	day, _ := ParseSchedule("interval", "1d", "America/New_York")
	from := time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC) // 07:00 EST
	want := time.Date(2026, 3, 8, 11, 0, 0, 0, time.UTC) // 07:00 EDT
	if got := day.Next(from); !got.Equal(want) {
		t.Fatalf("1d across DST Next = %v, want %v", got, want)
	}
}
