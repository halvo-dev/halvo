package binaries

import (
	"os"
	"syscall"
	"testing"
	"time"
)

func TestBinaryOwnerAndModePolicy(t *testing.T) {
	root, e := os.OpenRoot(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = root.Close() }()
	if e = root.WriteFile("binary", []byte("fixture"), 0o600); e != nil {
		t.Fatal(e)
	}
	for _, mode := range []os.FileMode{0o500, 0o700, 0o755, 0o702, 0o720, 0o777} {
		if e = root.Chmod("binary", mode); e != nil {
			t.Fatal(e)
		}
		info, e := root.Stat("binary")
		if e != nil {
			t.Fatal(e)
		}
		if got := trustedOwnerMode(info); got != (mode&0o022 == 0) {
			t.Fatal(mode, got)
		}
	}
	if e = root.Chmod(".", 0o770); e != nil {
		t.Fatal(e)
	}
	info, e := root.Stat(".")
	if e != nil {
		t.Fatal(e)
	}
	if trustedOwnerMode(info) {
		t.Fatal("writable parent accepted")
	}
	if e = root.Chmod(".", 0o700); e != nil {
		t.Fatal(e)
	}
	info, e = root.Stat(".")
	if e != nil {
		t.Fatal(e)
	}
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Uid = ^uint32(0)
	if trustedOwnerMode(foreignOwner{info, &stat}) {
		t.Fatal("foreign owner accepted")
	}
}

type foreignOwner struct {
	os.FileInfo
	stat *syscall.Stat_t
}

func (f foreignOwner) Sys() interface{} { return f.stat }

func TestRuntimePinsDoNotDependOnHostClock(t *testing.T) {
	pins, e := Pins()
	if e != nil {
		t.Fatal(e)
	}
	for name, p := range pins {
		if e = validatePin(name, p, nil); e != nil {
			t.Fatal(name, e)
		}
		if ValidatePin(name, p, time.Unix(0, 0)) == nil {
			t.Fatal("fetch cooldown ignored")
		}
	}
}
