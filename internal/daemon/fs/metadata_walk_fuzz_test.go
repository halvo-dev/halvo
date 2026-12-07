//go:build linux || darwin

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

func createMetadataFixtureName(t testing.TB, dir, name string) bool {
	t.Helper()
	err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0600)
	// APFS can refuse invalid bytes and valid unassigned code points.
	// Linux/root CI exercises names that this development filesystem refuses.
	if runtime.GOOS == "darwin" && (errors.Is(err, unix.EILSEQ) || errors.Is(err, unix.EINVAL)) {
		return false
	}
	must(t, err)
	return true
}

// Task: TASK-0453 AC-03
func TestAttackMetadataWalkHostileNamesContinue(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
	names := []string{"a\\b", "line\nbreak", strings.Repeat("x", 255), "\ufffd", "z-tail"}
	for _, name := range names {
		createMetadataFixtureName(t, dir, name)
	}
	createMetadataFixtureName(t, dir, string([]byte{0xff}))
	must(t, os.Mkdir(filepath.Join(dir, ".halvo-tmp"), 0700))
	must(t, os.WriteFile(filepath.Join(dir, ".halvo-tmp", "file"), nil, 0600))
	must(t, os.Mkdir(filepath.Join(dir, "bad\ufffd"), 0700))
	must(t, os.WriteFile(filepath.Join(dir, "bad\ufffd", "not-emitted"), nil, 0600))
	var got []string
	err := r.WalkMetadata(t.Context(), 100, func(e MetadataEntry) error { got = append(got, e.Name); return nil })
	if !errors.Is(err, ErrMetadataSkipped) {
		t.Fatal(err)
	}
	for _, name := range []string{"a\\b", "line\nbreak", strings.Repeat("x", 255), "z-tail", ".halvo-tmp/file"} {
		if !slices.Contains(got, name) {
			t.Fatalf("lost %q: %q", name, got)
		}
	}
	for _, name := range got {
		if !utf8.ValidString(name) || strings.ContainsRune(name, utf8.RuneError) {
			t.Fatalf("unrepresentable name emitted: %q", name)
		}
	}
}

// Task: TASK-0453 AC-03
func FuzzWalkMetadataNames(f *testing.F) {
	for _, seed := range [][]byte{[]byte("a\\b\n.-"), {0xff, 0xfe, 0}, []byte(".halvo-tmp"), {255, 255, 255}, []byte("⶛")} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		data = data[:min(len(data), 24)]
		r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
		for i := 0; i < len(data); i += 3 {
			name := string(data[i:min(i+3, len(data))])
			if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
				continue
			}
			createMetadataFixtureName(t, dir, name)
		}
		must(t, os.WriteFile(filepath.Join(dir, "always-tail"), nil, 0600))
		var got []string
		err := r.WalkMetadata(t.Context(), 100, func(e MetadataEntry) error {
			if !utf8.ValidString(e.Name) || strings.ContainsRune(e.Name, utf8.RuneError) || len(e.Name) > 4096 {
				t.Fatalf("bad emitted name: %q", e.Name)
			}
			got = append(got, e.Name)
			return nil
		})
		if err != nil && !errors.Is(err, ErrMetadataSkipped) {
			t.Fatal(err)
		}
		if !slices.IsSorted(got) || len(got) > 100 || !slices.Contains(got, "always-tail") {
			t.Fatalf("order/cap/continuation: %q", got)
		}
	})
}
