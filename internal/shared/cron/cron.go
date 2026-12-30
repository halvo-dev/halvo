// Package cron implements the bounded five-field grammar of SPEC-0007.
package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // Panel schedules must not depend on host zoneinfo files.
)

// ParseError identifies the zero-based field which failed validation.
type ParseError struct{ Field int }

func (e *ParseError) Error() string { return fmt.Sprintf("cron: invalid field %d", e.Field) }

// Expr is an immutable parsed expression. Its zero value matches nothing.
type Expr struct {
	fields            [5]uint64
	wildDay, wildWeek bool
}

var macros = map[string]string{"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *"}

// Fields returns the fields of an expression, those of a macro for its name:
// minute, hour, day of the month, month and day of the week. An expression that
// Parse accepts has five.
func Fields(s string) []string {
	if macro, ok := macros[s]; ok {
		s = macro
	}
	return strings.Fields(s)
}

// Parse validates an expression without third-party cron extensions.
func Parse(s string) (Expr, error) {
	var e Expr
	if len(s) > 640 {
		return e, &ParseError{0}
	}
	f := Fields(s)
	if len(f) != 5 {
		return e, &ParseError{0}
	}
	lo, hi := [5]int{0, 0, 1, 1, 0}, [5]int{59, 23, 31, 12, 7}
	for i, field := range f {
		if len(field) > 128 || len(strings.Split(field, ",")) > 32 {
			return Expr{}, &ParseError{i}
		}
		for _, item := range strings.Split(strings.ToLower(field), ",") {
			base, stepText, stepped := strings.Cut(item, "/")
			step := 1
			if stepped {
				var err error
				step, err = strconv.Atoi(stepText)
				if err != nil || step < 1 || strings.Trim(stepText, "0123456789") != "" {
					return Expr{}, &ParseError{i}
				}
			}
			a, b := lo[i], hi[i]
			if base != "*" {
				left, right, ranged := strings.Cut(base, "-")
				var ok bool
				a, ok = number(left, i)
				if !ok {
					return Expr{}, &ParseError{i}
				}
				b = a
				if ranged {
					b, ok = number(right, i)
					if !ok {
						return Expr{}, &ParseError{i}
					}
				} else if stepped {
					return Expr{}, &ParseError{i}
				}
			}
			if a < lo[i] || b > hi[i] || b < a {
				return Expr{}, &ParseError{i}
			}
			for n := a; n <= b; {
				v := n
				if i == 4 && v == 7 {
					v = 0
				}
				e.fields[i] |= uint64(1) << v
				if step > b-n {
					break
				}
				n += step
			}
		}
	}
	e.wildDay, e.wildWeek = strings.HasPrefix(f[2], "*"), strings.HasPrefix(f[4], "*")
	return e, nil
}

func number(s string, field int) (int, bool) {
	names := ""
	if field == 3 {
		names = "jan feb mar apr may jun jul aug sep oct nov dec"
	}
	if field == 4 {
		names = "sun mon tue wed thu fri sat"
	}
	for i, n := range strings.Fields(names) {
		if s == n {
			if field == 3 {
				return i + 1, true
			}
			return i, true
		}
	}
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

func (e Expr) has(field, n int) bool { return e.fields[field]&(uint64(1)<<n) != 0 }
func (e Expr) day(t time.Time) bool {
	d, w := e.has(2, t.Day()), e.has(4, int(t.Weekday()))
	if !e.wildDay && !e.wildWeek {
		return d || w
	}
	return d && w
}

// Next returns the first matching instant strictly after after. Gap slots
// run at the first valid instant after the gap; folded wall minutes run once,
// at their first UTC occurrence. Slots resolving to the same instant coalesce.
func (e Expr) Next(after time.Time, loc *time.Location) (time.Time, bool) {
	return e.search(after, loc, 1)
}

// Prev returns the latest matching instant at or before before.
func (e Expr) Prev(before time.Time, loc *time.Location) (time.Time, bool) {
	return e.search(before, loc, -1)
}

// resolveBudget caps the wall minutes one search may resolve against the
// zone (D45). The date loop is already bounded by the horizon; a resolution
// fails to return only on the first day, in a fold's first occurrence or in
// a gap, so a real zone needs at most a few thousand. The cap is counted
// work, not wall time: scheduler, GC or race-detector delay must never turn
// an existing slot into a miss.
const resolveBudget = 1 << 16

func (e Expr) search(ref time.Time, loc *time.Location, dir int) (time.Time, bool) {
	if loc == nil {
		return time.Time{}, false
	}
	budget := resolveBudget
	r := ref.In(loc)
	date := time.Date(r.Year(), r.Month(), r.Day(), 0, 0, 0, 0, time.UTC)
	bound := date.AddDate(8*dir, 0, dir)
	// Prev in a second fold occurrence can see first-occurrence slots later
	// in wall time. Extend only that first-day ceiling by the offset loss.
	ceiling := r.Hour()*60 + r.Minute()
	if dir < 0 {
		_, current := r.Zone()
		_, earlier := ref.Add(-26 * time.Hour).In(loc).Zone()
		if earlier > current {
			ceiling = min(1439, ceiling+(earlier-current)/60)
		}
	}
	firstDay := true
	for dir > 0 && !date.After(bound) || dir < 0 && !date.Before(bound) {
		if !e.has(3, int(date.Month())) {
			firstDay = false
			if dir > 0 {
				date = time.Date(date.Year(), date.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			} else {
				date = time.Date(date.Year(), date.Month(), 0, 0, 0, 0, 0, time.UTC)
			}
			if dir > 0 && date.After(bound) || dir < 0 && date.Before(bound) {
				break
			}
			continue
		}
		if e.day(date) {
			// Traverse allowed fields, never every elapsed UTC minute. On a
			// fold Prev may need a first occurrence later in wall time than ref.
			for j := 0; j < 24; j++ {
				h := j
				if dir < 0 {
					h = 23 - j
				}
				if !e.has(1, h) {
					continue
				}
				if firstDay && (dir > 0 && h < r.Hour() || dir < 0 && h > ceiling/60) {
					continue
				}
				for k := 0; k < 60; k++ {
					m := k
					if dir < 0 {
						m = 59 - k
					}
					if !e.has(0, m) {
						continue
					}
					if firstDay && (dir > 0 && h == r.Hour() && m < r.Minute() || dir < 0 && h*60+m > ceiling) {
						continue
					}
					if budget--; budget < 0 {
						return time.Time{}, false
					}
					t, ok := first(date, h, m, loc)
					if !ok {
						continue
					}
					if dir > 0 && t.After(ref) || dir < 0 && !t.After(ref) {
						return t.UTC(), true
					}
				}
			}
		}
		date = date.AddDate(0, 0, dir)
		firstDay = false
		if dir > 0 && date.After(bound) || dir < 0 && date.Before(bound) {
			break
		}
	}
	return time.Time{}, false
}

// Resolve a wall minute against both offsets around the day's transitions.
// time.Date alone may pick either side of a fold, and normalizes gaps.
// Missing minutes resolve to the first valid instant after the gap (D80).
func first(day time.Time, h, m int, loc *time.Location) (time.Time, bool) {
	wall := day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
	guess := time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, loc)
	probes := [...]time.Time{guess.Add(-26 * time.Hour), guess, guess.Add(26 * time.Hour)}
	var best time.Time
	for _, probe := range probes {
		_, off := probe.Zone()
		candidate := wall.Add(-time.Duration(off) * time.Second)
		v := candidate.In(loc)
		if v.Year() == day.Year() && v.Month() == day.Month() && v.Day() == day.Day() && v.Hour() == h && v.Minute() == m && (best.IsZero() || candidate.Before(best)) {
			best = candidate
		}
	}
	if !best.IsZero() {
		return best, true
	}
	// A nonexistent wall minute belongs to a forward transition's missing
	// interval. Resolve it to the transition itself, not a normalized minute
	// later in the day. Zone bounds also handle non-hour and midnight gaps.
	for _, probe := range probes {
		_, end := probe.ZoneBounds()
		if end.IsZero() {
			continue
		}
		_, before := probe.Zone()
		_, after := end.Zone()
		startWall := end.UTC().Add(time.Duration(before) * time.Second)
		endWall := end.UTC().Add(time.Duration(after) * time.Second)
		if after > before && !wall.Before(startWall) && wall.Before(endWall) {
			return end, true
		}
	}
	return time.Time{}, false
}
