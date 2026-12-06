package scheduler

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// schedule returns the first run time strictly after the given time, or the zero time if there is none.
type schedule interface {
	next(after time.Time) time.Time
}

type every time.Duration

func (e every) next(after time.Time) time.Time {
	return after.Truncate(time.Duration(e)).Add(time.Duration(e))
}

// cron is a parsed five-field expression; each field is a bit set of allowed values.
type cron struct {
	minute, hour, dom, month, dow uint64
	// Like Vixie cron, a day matches either field when both are restricted, and both when either starts with *.
	domStar, dowStar bool
}

func parseCron(expr string) (*cron, error) {
	f := strings.Fields(expr)
	if len(f) != 5 {
		return nil, fmt.Errorf("cron %q: want 5 fields (minute hour day month weekday), got %d", expr, len(f))
	}
	var c cron
	var err error
	fields := []struct {
		bits   *uint64
		lo, hi int
	}{{&c.minute, 0, 59}, {&c.hour, 0, 23}, {&c.dom, 1, 31}, {&c.month, 1, 12}, {&c.dow, 0, 7}}
	for i, fd := range fields {
		if *fd.bits, err = parseField(f[i], fd.lo, fd.hi); err != nil {
			return nil, fmt.Errorf("cron %q: field %d: %w", expr, i+1, err)
		}
	}
	// Both 0 and 7 mean Sunday.
	if c.dow&(1<<7) != 0 {
		c.dow = c.dow&^(1<<7) | 1
	}
	c.domStar, c.dowStar = strings.HasPrefix(f[2], "*"), strings.HasPrefix(f[4], "*")
	return &c, nil
}

// parseField parses lists of *, n, a-b, */s, a-b/s and a/s, where a/s runs from a to the maximum.
// A step may not exceed the maximum, which also keeps the loop below from overflowing.
func parseField(field string, lo, hi int) (uint64, error) {
	var bits uint64
	for part := range strings.SplitSeq(field, ",") {
		rng, stepText, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			var err error
			if step, err = number(stepText); err != nil || step < 1 || step > hi {
				return 0, fmt.Errorf("invalid step %q", part)
			}
		}
		start, end := lo, hi
		if rng != "*" {
			a, b, isRange := strings.Cut(rng, "-")
			var err error
			if start, err = number(a); err != nil {
				return 0, fmt.Errorf("invalid value %q", part)
			}
			end = start
			if isRange {
				if end, err = number(b); err != nil {
					return 0, fmt.Errorf("invalid value %q", part)
				}
			} else if hasStep {
				end = hi
			}
		}
		if start < lo || end > hi || start > end {
			return 0, fmt.Errorf("%q is outside %d-%d", part, lo, hi)
		}
		for v := start; v <= end; v += step {
			bits |= 1 << v
		}
	}
	return bits, nil
}

// number accepts only plain digits, unlike strconv.Atoi, which also takes a sign.
func number(s string) (int, error) {
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return 0, fmt.Errorf("not a number: %q", s)
	}
	return strconv.Atoi(s)
}

func has(bits uint64, v int) bool { return bits&(1<<v) != 0 }

func (c *cron) dayMatches(t time.Time) bool {
	dom, dow := has(c.dom, t.Day()), has(c.dow, int(t.Weekday()))
	if c.domStar || c.dowStar {
		return dom && dow
	}
	return dom || dow
}

// searchYears bounds the search, so an impossible date such as February 30 ends instead of looping forever.
const searchYears = 5

// next skips whole months, days and hours that cannot match, using local wall-clock time.
// On daylight saving changes it follows the wall clock: a time skipped when clocks spring forward does not run that day, and a time repeated when clocks fall back runs twice.
// ponytail: plain wall-clock rule; port Vixie cron's handling of fixed-time jobs if DST zones need run-exactly-once days.
func (c *cron) next(after time.Time) time.Time {
	loc := after.Location()
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(searchYears, 0, 0)
	for t.Before(limit) {
		switch {
		case !has(c.month, int(t.Month())):
			t = forward(t, time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc))
		case !c.dayMatches(t):
			t = forward(t, time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc))
		case !has(c.hour, t.Hour()):
			t = forward(t, time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc))
		case !has(c.minute, t.Minute()):
			t = t.Add(time.Minute)
		default:
			return t
		}
	}
	return time.Time{}
}

// forward returns to, or the end of the daylight saving gap when to does not exist on the wall clock.
// For such a time, time.Date returns an instant before the gap, which would otherwise send next back to where it started.
func forward(t, to time.Time) time.Time {
	if to.After(t) {
		return to
	}
	_, end := to.ZoneBounds()
	return end
}

// parseDaily turns "HH:MM" into the cron schedule "MM HH * * *".
func parseDaily(at string) (*cron, error) {
	h, m, ok := strings.Cut(at, ":")
	if !ok || len(h) != 2 || len(m) != 2 {
		return nil, fmt.Errorf("daily time %q must look like 03:30", at)
	}
	c, err := parseCron(m + " " + h + " * * *")
	if err != nil {
		return nil, fmt.Errorf("daily time %q: %w", at, err)
	}
	return c, nil
}
