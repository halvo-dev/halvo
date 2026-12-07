package cron

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// This oracle expands each bounded field by testing every scalar value. It
// neither reads Expr's masks nor calls its calendar, name or fold helpers.
type oracleExpr struct {
	allow             [5][60]bool
	wildDay, wildWeek bool
}

func oracleParse(text string) (oracleExpr, bool) {
	var out oracleExpr
	switch text {
	case "@hourly":
		text = "0 * * * *"
	case "@daily":
		text = "0 0 * * *"
	case "@weekly":
		text = "0 0 * * 0"
	case "@monthly":
		text = "0 0 1 * *"
	case "@yearly":
		text = "0 0 1 1 *"
	}
	fields := strings.Fields(strings.ToLower(text))
	if len(fields) != 5 {
		return out, false
	}
	bounds := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for index, field := range fields {
		for _, item := range strings.Split(field, ",") {
			pieces := strings.Split(item, "/")
			if len(pieces) > 2 {
				return out, false
			}
			stride := 1
			if len(pieces) == 2 {
				var err error
				stride, err = strconv.Atoi(pieces[1])
				if err != nil || stride <= 0 {
					return out, false
				}
			}
			low, high := bounds[index][0], bounds[index][1]
			if pieces[0] != "*" {
				ends := strings.Split(pieces[0], "-")
				if len(ends) > 2 {
					return out, false
				}
				var ok bool
				low, ok = oracleNumber(ends[0], index)
				if !ok {
					return out, false
				}
				high = low
				if len(ends) == 2 {
					high, ok = oracleNumber(ends[1], index)
					if !ok {
						return out, false
					}
				}
			}
			if low < bounds[index][0] || high > bounds[index][1] || low > high {
				return out, false
			}
			for value := bounds[index][0]; value <= bounds[index][1]; value++ {
				if value >= low && value <= high && (value-low)%stride == 0 {
					normalized := value
					if index == 4 {
						normalized %= 7
					}
					out.allow[index][normalized] = true
				}
			}
		}
	}
	out.wildDay = fields[2][0] == '*'
	out.wildWeek = fields[4][0] == '*'
	return out, true
}
func oracleNumber(text string, index int) (int, bool) {
	names := map[string]int{}
	if index == 3 {
		names = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
	}
	if index == 4 {
		names = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
	}
	if value, ok := names[text]; ok {
		return value, true
	}
	value, err := strconv.Atoi(text)
	return value, err == nil
}

type oracleMinute struct {
	minute, hour, day, month, weekday uint8
	first                             bool
	gap                               *oracleGap
}

type oracleGap struct{ start, end time.Time }

func (o oracleExpr) matches(v oracleMinute) bool {
	if v.gap != nil {
		for wall := v.gap.start; wall.Before(v.gap.end); wall = wall.Add(time.Minute) {
			if o.matches(oracleParts(wall)) {
				return true
			}
		}
	}
	if !v.first || !o.allow[0][v.minute] || !o.allow[1][v.hour] || !o.allow[3][v.month] {
		return false
	}
	dom, dow := o.allow[2][v.day], o.allow[4][v.weekday]
	if o.wildDay || o.wildWeek {
		return dom && dow
	}
	return dom || dow
}
func oracleByte(value int) uint8 {
	if value < 0 || value > 59 {
		panic("oracle calendar field outside bounds")
	}
	return uint8(value)
}
func oracleParts(t time.Time) oracleMinute {
	return oracleMinute{minute: oracleByte(t.Minute()), hour: oracleByte(t.Hour()), day: oracleByte(t.Day()), month: oracleByte(int(t.Month())), weekday: oracleByte(int(t.Weekday())), first: true}
}

// Iterate actual UTC minutes independently of the production resolver. At a
// forward jump, attach the missing wall minutes to the first existing minute.
// The per-local-date seen set accepts only the first occurrence in a fold.
func oracleTimeline(start, end time.Time, loc *time.Location) []oracleMinute {
	out := make([]oracleMinute, int(end.Sub(start)/time.Minute))
	dayKey := 0
	var seen [1440]bool
	var previousWall time.Time
	for i := range out {
		local := start.Add(time.Duration(i) * time.Minute).In(loc)
		year, month, day := local.Date()
		key := year*10000 + int(month)*100 + day
		if key != dayKey {
			seen = [1440]bool{}
			dayKey = key
		}
		value := oracleParts(local)
		wallDate := time.Date(year, month, day, local.Hour(), local.Minute(), 0, 0, time.UTC)
		if !previousWall.IsZero() && wallDate.Sub(previousWall) > time.Minute {
			value.gap = &oracleGap{start: previousWall.Add(time.Minute), end: wallDate}
		}
		previousWall = wallDate
		wall := int(value.hour)*60 + int(value.minute)
		value.first = !seen[wall]
		seen[wall] = true
		out[i] = value
	}
	return out
}
func oracleNext(timeline []oracleMinute, o oracleExpr, from, to int) int {
	for i := from; i < len(timeline) && i <= to; i++ {
		if o.matches(timeline[i]) {
			return i
		}
	}
	return -1
}

func fullGrammarExpression(seed [32]byte, index int) string {
	presets := [5][]string{
		{"*", "*/2", "*/15", "5-25", "10-50/20", "0,17,59", "0-20/5,45,59", "59", "*/9223372036854775807"},
		{"*", "*/3", "1-4", "1-23/5", "0,12,23"},
		{"*", "*/2", "1-28/3", "1,15,29", "29", "31"},
		{"*", "*/3", "jan-dec/2", "FEB", "jan,mar,nov", "2-11/3"},
		{"*", "*/2", "1-5", "mon-fri/2", "sun,tue,sat", "7", "0,7", "sun-sat/2"},
	}
	fields := make([]string, 5)
	for i := range fields {
		fields[i] = presets[i][int(seed[i])%len(presets[i])]
	}
	if index%100 < 5 {
		return []string{"@hourly", "@daily", "@weekly", "@monthly", "@yearly"}[index%100]
	}
	return strings.Join(fields, " ")
}

func assertOracleSequence(t *testing.T, text string, loc *time.Location, start, ref, end time.Time, timeline []oracleMinute) {
	t.Helper()
	expected, ok := oracleParse(text)
	if !ok {
		t.Fatalf("invalid generated oracle %q", text)
	}
	e := must(t, text)
	after := ref
	var previous time.Time
	limit := int(end.Sub(start) / time.Minute)
	for range 5 {
		index := oracleNext(timeline, expected, int(after.Sub(start)/time.Minute)+1, limit)
		got, ok := e.Next(after, loc)
		if index < 0 {
			if ok && !got.After(end) {
				t.Fatalf("%s %s: unexpected slot %v", text, loc, got)
			}
			break
		}
		want := start.Add(time.Duration(index) * time.Minute)
		if !ok || !got.Equal(want) {
			t.Fatalf("%s %s after %v: Next %v/%v want %v", text, loc, after, got, ok, want)
		}
		at, ok := e.Prev(got, loc)
		if !ok || !at.Equal(got) {
			t.Fatalf("%s %s: Prev(slot) %v/%v want %v", text, loc, at, ok, got)
		}
		if !previous.IsZero() {
			between := previous.Add(got.Sub(previous) / 2)
			at, ok = e.Prev(between, loc)
			if !ok || !at.Equal(previous) {
				t.Fatalf("%s %s: Prev(between) %v/%v want %v", text, loc, at, ok, previous)
			}
			next, ok := e.Next(between, loc)
			if !ok || !next.Equal(got) {
				t.Fatalf("%s %s: Next(between) %v/%v want %v", text, loc, next, ok, got)
			}
		}
		previous, after = got, got
	}
}

func bruteShort(o oracleExpr, ref time.Time, loc *time.Location) time.Time {
	// Warm the independent seen set before the reference, including when it
	// lies inside a second fold occurrence in either of the tested DST zones.
	start := ref.Truncate(time.Minute).Add(-3 * time.Hour)
	end := ref.Add(3 * 24 * time.Hour)
	timeline := oracleTimeline(start, end.Add(time.Minute), loc)
	index := oracleNext(timeline, o, int(ref.Sub(start)/time.Minute)+1, len(timeline)-1)
	if index < 0 {
		return time.Time{}
	}
	return start.Add(time.Duration(index) * time.Minute)
}

func TestDOMDOWOracleSemantics(t *testing.T) {
	for _, tc := range []struct {
		text, date string
		want       bool
	}{
		{"0 0 1 * mon", "2026-11-23T00:00:00Z", true},
		{"0 0 1 * *", "2026-11-23T00:00:00Z", false},
		{"0 0 * * mon", "2026-11-23T00:00:00Z", true},
		{"0 0 */2 * mon", "2026-11-16T00:00:00Z", false},
		{"0 0 */2 * mon", "2026-11-23T00:00:00Z", true},
		{"0 0 * * 7", "2026-11-22T00:00:00Z", true},
	} {
		o, ok := oracleParse(tc.text)
		if !ok || o.matches(oracleParts(instant(tc.date))) != tc.want {
			t.Fatalf("bad independent oracle: %+v", tc)
		}
		e := must(t, tc.text)
		at := instant(tc.date)
		got, ok := e.Prev(at, time.UTC)
		if (ok && got.Equal(at)) != tc.want {
			t.Fatalf("DOM/DOW %s at %s", tc.text, tc.date)
		}
	}
}

func TestInverseSearchesRespectIndependentHorizons(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	e := must(t, "0 0 1 1 */7")
	ref := instant("2026-11-01T12:00:00Z")
	previous, ok := e.Prev(ref, loc)
	if !ok || !previous.Equal(instant("2022-12-31T23:00:00Z")) {
		t.Fatalf("previous Sunday Jan 1: %v/%v", previous, ok)
	}
	next, ok := e.Next(ref, loc)
	if !ok || !next.Equal(instant("2033-12-31T23:00:00Z")) {
		t.Fatalf("next Sunday Jan 1: %v/%v", next, ok)
	}
	if following, ok := e.Next(previous, loc); ok {
		t.Fatalf("eleven-year successor exceeded the eight-year horizon: %v", following)
	}
}
