package legacyvolume

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type recordRunner struct{ calls [][]string }

func (r *recordRunner) Run(_ context.Context, argv []string) ([]byte, error) {
	r.calls = append(r.calls, argv)
	return []byte("/dev/loop8\n"), nil
}

func ext4Image(t *testing.T) string {
	t.Helper()
	img := filepath.Join(t.TempDir(), "srv.img")
	b := make([]byte, 4096)
	binary.LittleEndian.PutUint16(b[1024+0x38:], 0xEF53)
	if err := os.WriteFile(img, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return img
}

// Review minor 5: an image still attached read-write is never mounted
// through that device; a new --read-only attachment is made. A read-only
// attachment is reused (resume).
func TestMountReadOnlyNeverReusesARWDevice(t *testing.T) {
	for ro, wantDevice := range map[string]string{"0": "/dev/loop8", "1": "/dev/loop7"} {
		img := ext4Image(t)
		sys := t.TempDir()
		dev := filepath.Join(sys, "block", "loop7")
		if err := os.MkdirAll(filepath.Join(dev, "loop"), 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dev, "loop", "backing_file"), []byte(img+"\n"), 0o600)
		_ = os.WriteFile(filepath.Join(dev, "ro"), []byte(ro+"\n"), 0o600)
		runner := &recordRunner{}
		var mounted string
		h := Host{Runner: runner, SysfsRoot: sys,
			Mountinfo: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil },
			Mount:     func(source, _, _ string, _ uintptr) error { mounted = source; return nil },
			Unmount:   func(string) error { return nil }}
		m, err := MountReadOnly(context.Background(), h, img, filepath.Join(t.TempDir(), "src"))
		if err != nil || m.Device != wantDevice || mounted != wantDevice {
			t.Fatalf("ro=%s: device %q mounted %q %v", ro, m.Device, mounted, err)
		}
		if ro == "0" && (len(runner.calls) != 1 || !slices.Contains(runner.calls[0], "--read-only")) {
			t.Fatalf("no new read-only attach: %v", runner.calls)
		}
		if ro == "1" && len(runner.calls) != 0 {
			t.Fatalf("read-only device not reused: %v", runner.calls)
		}
	}
}
