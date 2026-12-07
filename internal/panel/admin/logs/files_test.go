package logs_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/admin/logs"
	"github.com/halvo/halvo/internal/panel/platform/clock"
)

var day0 = time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)

func open(t *testing.T) (*logs.Files, *clock.Manual) {
	t.Helper()
	clk := clock.NewManual(day0)
	f, err := logs.Open(filepath.Join(t.TempDir(), "logs"), clk)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f, clk
}

func record(level, msg string) []byte {
	b, _ := json.Marshal(map[string]string{"level": level, "msg": msg})
	return append(b, '\n')
}

func write(t *testing.T, f *logs.Files, lines ...[]byte) {
	t.Helper()
	for _, l := range lines {
		if _, err := f.Write(l); err != nil {
			t.Fatal(err)
		}
	}
}

func date(t *testing.T, s string) logs.Date {
	t.Helper()
	d, err := logs.ParseDate(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// SPEC-0010 D34: directory 0700, files 0600, panel-YYYY-MM-DD.jsonl by the
// UTC date of the write (midnight starts a new file), rotation into the
// next new part .1 … .9 at the part size, then records are dropped.
func TestFileModesRotationAndMidnight(t *testing.T) {
	f, clk := open(t)
	st, err := os.Stat(f.Dir())
	if err != nil || st.Mode().Perm() != logs.DirMode {
		t.Fatalf("directory mode %v %v", st.Mode().Perm(), err)
	}
	line := record("INFO", strings.Repeat("x", 80)) // ~100 bytes
	f.SetPartBytes(int64(len(line)) * 3)
	for range 3 * 11 {
		write(t, f, line)
	}
	day, err := f.Day(date(t, "2026-11-26"))
	if err != nil {
		t.Fatal(err)
	}
	if len(day.Parts) != 10 {
		t.Fatalf("parts %+v", day.Parts)
	}
	for i, p := range day.Parts {
		if p.Number != i || p.Size > int64(len(line))*3 { // write order 0 … 9
			t.Errorf("part %d: %+v", i, p)
		}
	}
	if f.Dropped() != 3 {
		t.Errorf("dropped %d, want 3 (the day's ten parts are full)", f.Dropped())
	}
	entries, _ := os.ReadDir(f.Dir())
	for _, e := range entries {
		info, _ := e.Info()
		if info.Mode().Perm() != logs.FileMode {
			t.Errorf("%s mode %v", e.Name(), info.Mode().Perm())
		}
	}
	clk.Advance(14 * time.Hour) // past midnight UTC
	write(t, f, record("INFO", "next day"))
	if _, err := os.Stat(filepath.Join(f.Dir(), "panel-2026-11-27.jsonl")); err != nil {
		t.Fatalf("midnight: %v", err)
	}
	if f.Today().String() != "2026-11-27" {
		t.Fatal(f.Today())
	}
}

// S-12: file names only from a validated calendar date.
func TestDateValidation(t *testing.T) {
	for _, s := range []string{"", "2026-02-30", "2026-13-01", "2026-1-01", "../../etc", "2026-11-26/../x", "2026-11-26\x00", " 2026-11-26", "20261126"} {
		if _, err := logs.ParseDate(s); !errors.Is(err, logs.ErrInvalidDate) {
			t.Errorf("%q: %v", s, err)
		}
	}
	if d, err := logs.ParseDate("2028-02-29"); err != nil || d.String() != "2028-02-29" {
		t.Fatal(d, err)
	}
}

// D34: a record over 64 KiB is replaced by a valid JSON record with its
// time, level, a cut message and "truncated": true.
func TestTruncatedRecord(t *testing.T) {
	var buf bytes.Buffer
	h := logs.NewFileHandler(&buf, slog.LevelDebug, nil)
	slog.New(h).Warn(strings.Repeat("m", 10<<10), "blob", strings.Repeat("y", 100<<10))
	slog.New(h).Info("short")
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d lines", len(lines))
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if len(lines[0]) > logs.MaxLineBytes || rec["truncated"] != true || rec["level"] != "WARN" || len(rec["msg"].(string)) != 4<<10 || rec["time"] == nil || rec["blob"] != nil {
		t.Fatalf("truncated record: %.200s", lines[0])
	}
}

func pageAll(t *testing.T, f *logs.Files, req logs.PageRequest) ([]string, int) {
	t.Helper()
	var all []string
	pages := 0
	for {
		p, err := f.Page(req)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		all = append(all, p.Lines...)
		if p.Next == nil {
			return all, pages
		}
		req.Cursor = p.Next.String()
		if pages > 10000 {
			t.Fatal("no end")
		}
	}
}

// D12, D34: pages across parts in age order, the level filter, the line
// limit and a cursor that continues exactly where the page ended.
func TestPagesAcrossParts(t *testing.T) {
	f, clk := open(t)
	f.SetPartBytes(400)
	levels := []string{"DEBUG", "INFO", "WARN", "ERROR"}
	var want []string
	for i := range 40 {
		l := record(levels[i%4], fmt.Sprintf("line %02d", i))
		want = append(want, string(bytes.TrimSuffix(l, []byte("\n"))))
		write(t, f, l)
	}
	clk.Advance(24 * time.Hour) // the day is past (no growing file)
	d := date(t, "2026-11-26")
	got, pages := pageAll(t, f, logs.PageRequest{Date: d, Limit: 7})
	if strings.Join(got, "\n") != strings.Join(want, "\n") || pages != 6 {
		t.Fatalf("%d pages, lines %v", pages, got)
	}
	warn, _ := pageAll(t, f, logs.PageRequest{Date: d, Level: logs.LevelWarn, Limit: 1000})
	if len(warn) != 20 {
		t.Fatalf("warn and above: %d", len(warn))
	}
	for _, l := range warn {
		if !strings.Contains(l, "WARN") && !strings.Contains(l, "ERROR") {
			t.Fatal(l)
		}
	}
}

// D34, S-12: the cursor is validated against the day's parts before any
// file is opened; an offset inside a line is re-aligned to the next line.
func TestCursorValidationAndAlignment(t *testing.T) {
	f, clk := open(t)
	write(t, f, record("INFO", "first"), record("INFO", "second"), record("INFO", "third"))
	clk.Advance(24 * time.Hour)
	d := date(t, "2026-11-26")
	day, _ := f.Day(d)
	size := day.Parts[0].Size
	for _, c := range []string{"x", "0", "0_", "_5", "10_0", "1_0", "0_-1", "0_" + fmt.Sprint(size+1), "0_99999999999999999999", "a_1", "0_1e3"} {
		if _, err := f.Page(logs.PageRequest{Date: d, Cursor: c}); !errors.Is(err, logs.ErrInvalidCursor) {
			t.Errorf("cursor %q: %v", c, err)
		}
	}
	p, err := f.Page(logs.PageRequest{Date: d, Cursor: "0_3"}) // inside "first"
	if err != nil || len(p.Lines) != 2 || !strings.Contains(p.Lines[0], "second") || p.Next != nil {
		t.Fatalf("%+v %v", p, err)
	}
	if p, err := f.Page(logs.PageRequest{Date: d, Cursor: fmt.Sprintf("0_%d", size)}); err != nil || len(p.Lines) != 0 || p.Next != nil {
		t.Fatalf("end cursor: %+v %v", p, err)
	}
	if _, err := f.Page(logs.PageRequest{Date: date(t, "2026-11-01")}); !errors.Is(err, logs.ErrNotFound) {
		t.Fatal(err)
	}
}

// D24, D34: a page holds at most 1 MiB of lines and a request scans at
// most 16 MiB; the cursor continues after the bound.
func TestPageAndScanBounds(t *testing.T) {
	f, clk := open(t)
	big := record("INFO", strings.Repeat("b", 60<<10))
	for range 40 { // ~2.4 MiB of INFO lines
		write(t, f, big)
	}
	p, err := f.Page(logs.PageRequest{Date: date(t, "2026-11-26"), Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, l := range p.Lines {
		total += len(l)
	}
	if total > logs.MaxPageBytes || len(p.Lines) != 17 || p.Next == nil {
		t.Fatalf("page of %d lines, %d bytes, next %v", len(p.Lines), total, p.Next)
	}
	// 300 × 60 KiB DEBUG lines (~18 MiB) hidden by the level filter, then
	// an ERROR: the first request stops at the scan bound with a cursor.
	for range 300 {
		write(t, f, record("DEBUG", strings.Repeat("d", 60<<10)))
	}
	write(t, f, record("ERROR", "needle"))
	clk.Advance(24 * time.Hour)
	req := logs.PageRequest{Date: date(t, "2026-11-26"), Level: logs.LevelError, Limit: 1000}
	p, err = f.Page(req)
	if err != nil || len(p.Lines) != 0 || p.Next == nil {
		t.Fatalf("scan bound: %d lines, next %v, %v", len(p.Lines), p.Next, err)
	}
	got, pages := pageAll(t, f, req)
	if len(got) != 1 || !strings.Contains(got[0], "needle") || pages < 2 {
		t.Fatalf("%d pages: %v", pages, got)
	}
}

// A line still being written today is left for the next page.
func TestPartialLineToday(t *testing.T) {
	f, _ := open(t)
	write(t, f, record("INFO", "done"), []byte(`{"level":"INFO","msg":"half`))
	p, err := f.Page(logs.PageRequest{Date: f.Today()})
	if err != nil || len(p.Lines) != 1 || p.Next == nil {
		t.Fatalf("%+v %v", p, err)
	}
	write(t, f, []byte("\"}\n"))
	p, err = f.Page(logs.PageRequest{Date: f.Today(), Cursor: p.Next.String()})
	if err != nil || len(p.Lines) != 1 || !strings.Contains(p.Lines[0], "half") {
		t.Fatalf("%+v %v", p, err)
	}
}

// D12: retention_days keeps today and the days before it; Prune deletes
// older days, never today; Delete removes every part; Download streams the
// parts oldest first.
func TestRetentionDeleteDownload(t *testing.T) {
	f, clk := open(t)
	f.SetPartBytes(150)
	for i := range 20 {
		write(t, f, record("INFO", fmt.Sprintf("old %02d", i)))
		if i%5 == 4 {
			clk.Advance(24 * time.Hour)
		}
	}
	days, err := f.Days(90)
	if err != nil || len(days) != 4 || days[0].Date.String() != "2026-11-29" {
		t.Fatalf("%+v %v", days, err)
	}
	var buf bytes.Buffer
	if err := f.Download(date(t, "2026-11-26"), &buf); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 5 || !strings.Contains(lines[0], "old 00") || !strings.Contains(lines[4], "old 04") {
		t.Fatalf("download order: %v", lines)
	}
	if days, _ := f.Days(1); len(days) != 1 {
		t.Fatalf("retention 1: %+v", days)
	}
	n, err := f.Prune(1)
	if err != nil || n != 3 {
		t.Fatalf("pruned %d %v", n, err)
	}
	if days, _ := f.Days(90); len(days) != 1 || days[0].Date.String() != "2026-11-29" {
		t.Fatalf("after prune: %+v", days)
	}
	if err := f.Delete(date(t, "2026-11-26")); !errors.Is(err, logs.ErrNotFound) {
		t.Fatal(err)
	}
	// Unrelated files in the directory are never listed or deleted.
	if err := os.WriteFile(filepath.Join(f.Dir(), "panel-2026-11-28.jsonl.10"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(f.Dir(), "panel-2026-11-27.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if days, _ := f.Days(90); len(days) != 1 {
		t.Fatalf("foreign entries listed: %+v", days)
	}
	if _, err := os.Stat(filepath.Join(f.Dir(), "panel-2026-11-28.jsonl.10")); errors.Is(err, fs.ErrNotExist) {
		t.Fatal("foreign file deleted")
	}
}

// rv0093 F2: parts are never renamed, so a cursor taken before a rotation
// continues with the next record after it (no line skipped or repeated).
func TestCursorAcrossRotation(t *testing.T) {
	f, _ := open(t)
	line := func(i int) []byte { return record("INFO", fmt.Sprintf("line %03d", i)) }
	f.SetPartBytes(int64(len(line(0))) * 8)
	for i := range 6 {
		write(t, f, line(i))
	}
	req := logs.PageRequest{Date: f.Today(), Limit: 5}
	p, err := f.Page(req)
	if err != nil || len(p.Lines) != 5 || p.Next == nil {
		t.Fatalf("first page: %+v %v", p, err)
	}
	got := append([]string{}, p.Lines...)
	for i := 6; i < 30; i++ { // three more rotations
		write(t, f, line(i))
	}
	day, _ := f.Day(f.Today())
	if len(day.Parts) != 4 {
		t.Fatalf("parts %+v", day.Parts)
	}
	for req.Cursor = p.Next.String(); ; req.Cursor = p.Next.String() {
		if p, err = f.Page(req); err != nil {
			t.Fatal(err)
		}
		got = append(got, p.Lines...)
		if p.Next == nil || len(p.Lines) == 0 {
			break
		}
	}
	if len(got) != 30 {
		t.Fatalf("%d lines: %v", len(got), got)
	}
	for i, l := range got {
		if !strings.Contains(l, fmt.Sprintf("line %03d", i)) {
			t.Fatalf("line %d is %s", i, l)
		}
	}
}

// rv0093 F3: an existing directory is never chmod-ed; a group/other
// accessible one is reported by Unsafe. Parts left with a wider mode are
// tightened to 0600 when they are opened.
func TestExistingDirectoryIsNotChanged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(dir, wideMode(0o755)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, wideMode(0o755)); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "panel-2026-11-26.jsonl")
	if err := os.WriteFile(old, nil, wideMode(0o644)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(old, wideMode(0o644)); err != nil {
		t.Fatal(err)
	}
	f, err := logs.Open(dir, clock.NewManual(day0))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o755 {
		t.Fatalf("existing directory changed to %v", st.Mode().Perm())
	}
	if f.Unsafe() == nil {
		t.Fatal("a 0755 directory is not reported")
	}
	write(t, f, record("INFO", "x"))
	if st, _ := os.Stat(old); st.Mode().Perm() != logs.FileMode {
		t.Fatalf("old part mode %v", st.Mode().Perm())
	}
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	g, err := logs.Open(private, nil)
	if err != nil || g.Unsafe() != nil {
		t.Fatalf("a private existing directory: %v %v", err, g.Unsafe())
	}
}

// wideMode is a deliberately wide mode of a fixture: the directory or file
// another tool left behind (the code under test must not widen or reuse it).
func wideMode(m uint32) fs.FileMode { return fs.FileMode(m) }
