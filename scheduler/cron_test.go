package scheduler

import (
	"testing"
	"time"
)

func TestCronNext(t *testing.T) {
	// Friday 2026-12-04 10:07:30 UTC.
	after := time.Date(2026, 12, 4, 10, 7, 30, 0, time.UTC)
	at := func(month time.Month, day, hour, minute int) time.Time {
		return time.Date(2026, month, day, hour, minute, 0, 0, time.UTC)
	}
	tests := []struct {
		expr string
		want time.Time
	}{
		{"* * * * *", at(12, 4, 10, 8)},
		{"*/15 * * * *", at(12, 4, 10, 15)},
		{"5-20/5 * * * *", at(12, 4, 10, 10)},
		{"10/20 * * * *", at(12, 4, 10, 10)},
		{"7 10 * * *", at(12, 5, 10, 7)},
		{"0 3 * * *", at(12, 5, 3, 0)},
		{"0 9 * * 1-5", at(12, 7, 9, 0)},
		{"0 0 * * 7", at(12, 6, 0, 0)},
		{"0 0 * * 0", at(12, 6, 0, 0)},
		{"0 0 1,15 * *", at(12, 15, 0, 0)},
		{"0 0 13 * *", at(12, 13, 0, 0)},
		{"0 0 13 * 5", at(12, 11, 0, 0)}, // day 13 or any Friday
		{"0 0 1 1 *", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"30 2 29 2 *", time.Date(2028, 2, 29, 2, 30, 0, 0, time.UTC)},
		{"0 0 30 2 *", time.Time{}},
	}
	for _, tt := range tests {
		c, err := parseCron(tt.expr)
		if err != nil {
			t.Errorf("parseCron(%q): %v", tt.expr, err)
			continue
		}
		if got := c.next(after); !got.Equal(tt.want) {
			t.Errorf("%q: next = %s, want %s", tt.expr, got, tt.want)
		}
	}
}

func TestCronRejectsInvalid(t *testing.T) {
	for _, expr := range []string{
		"* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8",
		"*/0 * * * *", "*/60 * * * *", "1/9223372036854775807 * * * *", "a * * * *", "5-1 * * * *", "1,,2 * * * *", "-1 * * * *", "+5 * * * *", "1-2-3 * * * *", "*/ * * * *",
	} {
		if _, err := parseCron(expr); err == nil {
			t.Errorf("parseCron(%q) should fail", expr)
		}
	}
}

func TestDaily(t *testing.T) {
	c, err := parseDaily("03:30")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, 12, 4, 3, 30, 0, 0, time.UTC)
	if got, want := c.next(after), after.AddDate(0, 0, 1); !got.Equal(want) {
		t.Fatalf("next = %s, want %s", got, want)
	}
	for _, at := range []string{"3:30", "25:00", "03:60", "0330", "03:3a"} {
		if _, err := parseDaily(at); err == nil {
			t.Errorf("parseDaily(%q) should fail", at)
		}
	}
}

// TestCronDaylightSaving checks that cron follows the wall clock across daylight saving changes without looping.
func TestCronDaylightSaving(t *testing.T) {
	zone := func(name string) *time.Location {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Skip("time zone database not available:", err)
		}
		return loc
	}
	ny, santiago := zone("America/New_York"), zone("America/Santiago")
	tests := []struct {
		name  string
		expr  string
		after time.Time
		want  time.Time
	}{
		// New York jumps from 02:00 to 03:00 on 2026-03-08, so 02:30 is skipped that day.
		{"spring forward", "30 2 * * *", time.Date(2026, 3, 7, 12, 0, 0, 0, ny), time.Date(2026, 3, 9, 2, 30, 0, 0, ny)},
		{"spring forward hourly", "0 * * * *", time.Date(2026, 3, 8, 1, 30, 0, 0, ny), time.Date(2026, 3, 8, 3, 0, 0, 0, ny)},
		// Santiago jumps from 00:00 to 01:00 on 2026-09-06, so that midnight does not exist.
		{"midnight gap", "0 0 * * *", time.Date(2026, 9, 5, 12, 0, 0, 0, santiago), time.Date(2026, 9, 7, 0, 0, 0, 0, santiago)},
		{"midnight gap other day", "0 12 * * *", time.Date(2026, 9, 5, 12, 0, 0, 0, santiago), time.Date(2026, 9, 6, 12, 0, 0, 0, santiago)},
		// New York falls back from 02:00 to 01:00 on 2026-11-01; 01:30 comes twice and both match.
		{"fall back", "30 1 * * *", time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC).In(ny), time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC).In(ny)},
	}
	for _, tt := range tests {
		c, err := parseCron(tt.expr)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.next(tt.after); !got.Equal(tt.want) {
			t.Errorf("%s: next = %s, want %s", tt.name, got, tt.want)
		}
	}
}

func FuzzCron(f *testing.F) {
	for _, s := range []string{"* * * * *", "*/15 9-17 * * 1-5", "0 0 30 2 *", "5,10 1/2 1-31/7 */3 0,7", "1/60 * * * *", "1/9223372036854775807 * * * *"} {
		f.Add(s)
	}
	after := time.Date(2026, 12, 4, 10, 7, 30, 0, time.UTC)
	f.Fuzz(func(t *testing.T, expr string) {
		c, err := parseCron(expr)
		if err != nil {
			return
		}
		next := c.next(after)
		if next.IsZero() {
			return
		}
		if !next.After(after) || next.Second() != 0 || !has(c.month, int(next.Month())) || !c.dayMatches(next) || !has(c.hour, next.Hour()) || !has(c.minute, next.Minute()) {
			t.Fatalf("%q: next = %v does not match", expr, next)
		}
	})
}
