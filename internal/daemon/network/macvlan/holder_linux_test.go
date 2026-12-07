//go:build linux

package macvlan

import (
	"archive/tar"
	"bytes"
	"debug/elf"
	"errors"
	"io"
	"os"
	"testing"
)

// D4: the holder root filesystem holds the daemon binary at /halvod and,
// for a dynamically linked binary, its ELF interpreter.
func TestHolderRootfs(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rootfs, digest, err := HolderRootfs(exe)
	if err != nil {
		t.Fatal(err)
	}
	if len(digest) != 64 {
		t.Fatalf("digest %q", digest)
	}
	names := map[string]bool{}
	tr := tar.NewReader(bytes.NewReader(rootfs))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names["/"+h.Name] = true
	}
	if !names["/halvod"] {
		t.Fatalf("no /halvod in %v", names)
	}
	f, err := elf.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			b, _ := io.ReadAll(p.Open())
			if interp := string(bytes.TrimRight(b, "\x00")); !names[interp] {
				t.Fatalf("interpreter %s missing in %v", interp, names)
			}
		}
	}
	again, digest2, err := HolderRootfs(exe)
	if err != nil || digest2 != digest || !bytes.Equal(again, rootfs) {
		t.Fatal("holder rootfs is not deterministic")
	}
}
