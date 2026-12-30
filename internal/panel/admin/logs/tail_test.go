package logs_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/admin/logs"
)

func tailOf(t *testing.T, f *logs.Files, day string, level logs.Level, limit int) []string {
	t.Helper()
	lines, err := f.Tail(date(t, day), level, limit)
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

// tailLine is a line length with its newline that divides 1 MiB.
const tailLine = 32 << 10

func text(line []byte) string { return strings.TrimSuffix(string(line), "\n") }

// The tail is the end of what the pages show: in write order, across the parts
// of the day, with the level filter and the limit.
//
// Task: TASK-0543 AC-02
func TestTailIsTheEndOfTheDay(t *testing.T) {
	f, _ := open(t)
	f.SetPartBytes(2000)
	levels := []string{"DEBUG", "INFO", "WARN", "ERROR"}
	var warn []string
	for i := range 200 {
		line := record(levels[i%4], fmt.Sprintf("%03d %s", i, strings.Repeat("x", i%90)))
		write(t, f, line)
		if i%4 >= 2 {
			warn = append(warn, text(line))
		}
	}
	day, err := f.Day(date(t, "2026-11-26"))
	if err != nil || len(day.Parts) < 5 {
		t.Fatalf("%d parts, %v; the test needs several", len(day.Parts), err)
	}
	kept, err := f.Page(logs.PageRequest{Date: day.Date, Limit: logs.MaxPageLines})
	if err != nil {
		t.Fatal(err)
	}
	all := kept.Lines // without what did not fit the parts any more
	warn = slices.DeleteFunc(warn, func(l string) bool { return !slices.Contains(all, l) })
	for _, limit := range []int{1, 7, len(all) - 1, len(all), logs.MaxPageLines, logs.MaxPageLines + 1} {
		if got, want := tailOf(t, f, "2026-11-26", logs.LevelDebug, limit), all[max(0, len(all)-limit):]; !slices.Equal(got, want) {
			t.Errorf("limit %d: %d lines, want the last %d", limit, len(got), len(want))
		}
	}
	if got := tailOf(t, f, "2026-11-26", logs.LevelWarn, 9); !slices.Equal(got, warn[len(warn)-9:]) {
		t.Errorf("level warn: %q, want %q", got, warn[len(warn)-9:])
	}
	if _, err := f.Tail(date(t, "2026-11-25"), logs.LevelDebug, 1); !errors.Is(err, logs.ErrNotFound) {
		t.Errorf("a day without files: %v, want ErrNotFound", err)
	}
}

// The tail never reads or returns more than its bounds: 1000 lines, 1 MiB with
// the newlines, 16 MiB of the files, whatever the day holds.
//
// Task: TASK-0543 AC-02
func TestTailBounds(t *testing.T) {
	path := func(f *logs.Files) string { return filepath.Join(f.Dir(), "panel-2026-11-26.jsonl") }
	put := func(t *testing.T, f *logs.Files, parts ...string) {
		t.Helper()
		if err := os.WriteFile(path(f), []byte(strings.Join(parts, "")), logs.FileMode); err != nil {
			t.Fatal(err)
		}
	}
	info, warn := string(record("INFO", strings.Repeat("i", 1000))), string(record("WARN", "found"))

	t.Run("lines", func(t *testing.T) {
		f, _ := open(t)
		put(t, f, strings.Repeat(warn, logs.MaxPageLines+5))
		if n := len(tailOf(t, f, "2026-11-26", logs.LevelDebug, logs.MaxPageLines+5)); n != logs.MaxPageLines {
			t.Errorf("%d lines, want %d", n, logs.MaxPageLines)
		}
	})
	t.Run("bytes", func(t *testing.T) {
		f, _ := open(t)
		long := string(record("INFO", strings.Repeat("l", 60<<10)))
		put(t, f, warn, strings.Repeat(long, 30))
		got := tailOf(t, f, "2026-11-26", logs.LevelDebug, logs.MaxPageLines)
		if want := logs.MaxPageBytes / len(long); len(got) != want || slices.Contains(got, text([]byte(warn))) {
			t.Errorf("%d lines, want the last %d that fit 1 MiB with their newlines", len(got), want)
		}
	})
	t.Run("newlines count", func(t *testing.T) {
		f, _ := open(t)
		full := strings.Repeat("f", tailLine-1) + "\n"
		put(t, f, "old\n", strings.Repeat(full, logs.MaxPageBytes/tailLine))
		if got := tailOf(t, f, "2026-11-26", logs.LevelDebug, logs.MaxPageLines); len(got) != logs.MaxPageBytes/tailLine {
			t.Errorf("%d lines, want the %d that fill 1 MiB with their newlines", len(got), logs.MaxPageBytes/tailLine)
		}
	})
	t.Run("few matches", func(t *testing.T) {
		f, _ := open(t)
		fill := strings.Repeat(info, logs.MaxScanBytes/len(info)+1)
		put(t, f, warn, fill, warn)
		if got := tailOf(t, f, "2026-11-26", logs.LevelWarn, 10); len(got) != 1 {
			t.Errorf("%d lines, want only the one within the scan bound", len(got))
		}
		put(t, f, warn, fill[:len(fill)/2/len(info)*len(info)], warn)
		if got := tailOf(t, f, "2026-11-26", logs.LevelWarn, 10); len(got) != 2 {
			t.Errorf("%d lines, want both within the scan bound", len(got))
		}
	})
	t.Run("the last read of the scan bound counts", func(t *testing.T) {
		f, _ := open(t)
		tail := strings.Repeat(info, logs.MaxScanBytes/len(info)-1)
		put(t, f, strings.Repeat("y", 1<<20), "\n", warn, tail)
		if got := tailOf(t, f, "2026-11-26", logs.LevelWarn, 10); len(got) != 1 {
			t.Errorf("%d lines, want the one just within the scan bound", len(got))
		}
	})
	t.Run("a very long line", func(t *testing.T) {
		f, _ := open(t)
		for name, size := range map[string]int{"skipped": 3 << 20, "past the scan bound": logs.MaxScanBytes + 1} {
			put(t, f, warn, strings.Repeat("y", size), "\n", info)
			want := []string{text([]byte(warn)), text([]byte(info))}
			if size > logs.MaxScanBytes {
				want = want[1:]
			}
			if got := tailOf(t, f, "2026-11-26", logs.LevelDebug, 10); !slices.Equal(got, want) {
				t.Errorf("%s: %d lines, want %d", name, len(got), len(want))
			}
		}
	})
	t.Run("line length", func(t *testing.T) {
		f, _ := open(t)
		for size, want := range map[int]int{logs.MaxLineBytes: 1, logs.MaxLineBytes + 1: 0} {
			put(t, f, strings.Repeat("z", size), "\n")
			if got := tailOf(t, f, "2026-11-26", logs.LevelDebug, 10); len(got) != want {
				t.Errorf("a line of %d bytes: %d lines, want %d as for a page", size, len(got), want)
			}
		}
	})
	t.Run("a line still being written", func(t *testing.T) {
		f, clk := open(t)
		put(t, f, warn, "\n", info, `{"level":"WARN","msg":"hal`)
		want := []string{text([]byte(warn)), text([]byte(info))}
		if got := tailOf(t, f, "2026-11-26", logs.LevelDebug, 10); !slices.Equal(got, want) {
			t.Errorf("%q, want the complete lines without the empty one", got)
		}
		clk.Advance(24 * time.Hour)
		if got := tailOf(t, f, "2026-11-26", logs.LevelDebug, 10); !slices.Equal(got, want) {
			t.Errorf("a past day: %q, want the complete lines", got)
		}
		put(t, f, `{"level":"WARN"`)
		if got := tailOf(t, f, "2026-11-26", logs.LevelDebug, 10); len(got) != 0 {
			t.Errorf("%q, want nothing without a newline", got)
		}
	})
}
