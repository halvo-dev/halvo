package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

func collect(r *Redactor, chunks ...string) []string {
	var out []string
	l := r.NewLines(func(s string) error { out = append(out, s); return nil })
	for _, c := range chunks {
		_, _ = l.Write([]byte(c))
	}
	_ = l.Close()
	return out
}

// AC-29: every non-empty hidden value, longest first, one-byte values,
// overlapping values; replaced spans are never matched again.
// AC: SPEC-0002 AC-29
func TestRedact(t *testing.T) {
	r := NewRedactor([]string{"", "s3cret", "1", "s3cret-long", "cret-"})
	for in, want := range map[string]string{
		"token=s3cret-long!": "token=[redacted]!",
		"a s3cret b":         "a [redacted] b",
		"x1y11":              "x[redacted]y[redacted][redacted]",
		"[redacted]":         "[redacted]",
		"no secrets":         "no secrets",
		"cret-s3cret":        "[redacted][redacted]", // s3cret (6) before cret- (5)
		"s3cret-lon":         "[redacted]-lon",       // cret- would overlap the replaced span
	} {
		if got := r.Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
	if NewRedactor(nil).Redact("x") != "x" {
		t.Fatal("empty redactor changed text")
	}
}

// AC-29: values split at a 4 KiB segment boundary and across writes are
// still found.
// AC: SPEC-0002 AC-29
func TestRedactAcrossSegments(t *testing.T) {
	secret := "TOPSECRETVALUE"
	r := NewRedactor([]string{secret})
	for offset := SegmentBytes - len(secret); offset <= SegmentBytes+1; offset++ {
		stream := strings.Repeat("a", offset) + secret + strings.Repeat("b", 100) + "\n"
		for _, chunk := range []int{1, 7, 4096, len(stream)} {
			var chunks []string
			for i := 0; i < len(stream); i += chunk {
				chunks = append(chunks, stream[i:min(i+chunk, len(stream))])
			}
			lines := collect(r, chunks...)
			joined := strings.Join(lines, "")
			if strings.Contains(joined, "TOPSECRET") || strings.Contains(joined, "VALUE") || !strings.Contains(joined, Redacted) {
				t.Fatalf("offset %d chunk %d: leaked %q", offset, chunk, lines)
			}
			for _, l := range lines {
				if len(l) > SegmentBytes+len(Redacted) {
					t.Fatalf("segment of %d bytes", len(l))
				}
			}
		}
	}
	// One-byte values at a boundary.
	one := NewRedactor([]string{"7"})
	lines := collect(one, strings.Repeat("a", SegmentBytes-1)+"77"+"\n")
	if strings.Contains(strings.Join(lines, ""), "7") {
		t.Fatalf("one-byte value leaked: %q", lines)
	}
}

func header(t *testing.T) Header {
	return Header{ServerID: ids.New(ids.Server), CommandID: ids.New(ids.Command), Image: "halvo/test-installer:m2", Variables: []string{"A", "TOKEN"}, Hidden: []string{"TOKEN"}}
}

// AC-29: the log is 0600 outside the volume, its header names variables but
// no values, it is redacted, capped at 8 MiB with one marker line, and the
// tail is ≤ 200 lines and ≤ 8 KiB.
// AC: SPEC-0002 AC-29
func TestInstallLog(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "install-logs")
	h := header(t)
	r := NewRedactor([]string{"hunter2"})
	l, err := OpenLog(dir, h, r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.Write([]byte("downloading with hunter2\npartial")); err != nil {
		t.Fatal(err)
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	path, _ := LogPath(dir, h.ServerID, h.CommandID)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("%v %v", info, err)
	}
	if d, _ := os.Stat(dir); d.Mode().Perm() != 0700 {
		t.Fatalf("dir mode %o", d.Mode().Perm())
	}
	b, _ := os.ReadFile(path) //nolint:gosec // test file
	text := string(b)
	if strings.Contains(text, "hunter2") || !strings.Contains(text, "variables: A, TOKEN") || !strings.Contains(text, "downloading with [redacted]") || !strings.HasSuffix(text, "partial\n") {
		t.Fatalf("log:\n%s", text)
	}
	// Resume appends without a second header and records a gap.
	l, err = OpenLog(dir, h, r)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.Gap(); err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	b, _ = os.ReadFile(path) //nolint:gosec // test file
	if strings.Count(string(b), "[halvo] install attempt") != 1 || !strings.HasSuffix(string(b), GapMarker+"\n") {
		t.Fatalf("resume:\n%s", b)
	}
	// Cap and tail.
	h2 := header(t)
	l, err = OpenLog(dir, h2, r)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("x", 1000) + "\n"
	for i := 0; i < 9000; i++ {
		_, _ = l.Write([]byte(line))
	}
	_ = l.Close()
	path2, _ := LogPath(dir, h2.ServerID, h2.CommandID)
	info, _ = os.Stat(path2)
	b, _ = os.ReadFile(path2) //nolint:gosec // test file
	if info.Size() > MaxLogBytes || strings.Count(string(b), TruncatedMarker) != 1 || !strings.HasSuffix(string(b), TruncatedMarker+"\n") {
		t.Fatalf("size %d, markers %d", info.Size(), strings.Count(string(b), TruncatedMarker))
	}
	tail, truncated, err := Tail(path2)
	total := 0
	for _, l := range tail {
		total += len(l)
	}
	if err != nil || !truncated || len(tail) > MaxTailLines || total > MaxTailBytes || tail[len(tail)-1] != TruncatedMarker {
		t.Fatalf("tail %d lines %d bytes truncated %v %v", len(tail), total, truncated, err)
	}
	short, truncated, _ := Tail(path)
	if truncated || len(short) != 7 {
		t.Fatalf("short tail %q %v", short, truncated)
	}
	many := filepath.Join(t.TempDir(), "many.log")
	_ = os.WriteFile(many, []byte(strings.Repeat("l\n", 300)), 0600)
	tail, truncated, _ = Tail(many)
	if len(tail) != MaxTailLines || !truncated {
		t.Fatalf("%d %v", len(tail), truncated)
	}
}
