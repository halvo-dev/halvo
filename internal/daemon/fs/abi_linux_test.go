//go:build linux

package fs

import (
	"reflect"
	"runtime"
	"testing"
)

func TestLinuxProjectABILayout(t *testing.T) {
	for _, tt := range []struct {
		typ     reflect.Type
		size    uintptr
		offsets []uintptr
	}{
		{reflect.TypeFor[projectAttr](), 28, []uintptr{0, 4, 8, 12, 16, 20}},
		{reflect.TypeFor[projectDqblk](), 72, []uintptr{0, 8, 16, 24, 32, 40, 48, 56, 64, 68}},
	} {
		if tt.typ.Size() != tt.size {
			t.Fatal(tt.typ, tt.typ.Size())
		}
		for i, offset := range tt.offsets {
			if field := tt.typ.Field(i); field.Offset != offset {
				t.Fatal(tt.typ, field.Name, field.Offset, offset)
			}
		}
	}
}

// The fsxattr ioctl numbers follow the architecture's _IOR/_IOW encoding;
// these are the <linux/fs.h> values on the asm-generic architectures.
func TestFSXattrIoctlNumbers(t *testing.T) {
	want := map[string][2]uintptr{"amd64": {0x801c581f, 0x401c5820}, "arm64": {0x801c581f, 0x401c5820}, "riscv64": {0x801c581f, 0x401c5820}, "ppc64le": {0x401c581f, 0x801c5820}, "ppc64": {0x401c581f, 0x801c5820}}
	w, ok := want[runtime.GOARCH]
	if !ok {
		t.Skip("no reference values for", runtime.GOARCH)
	}
	if fsIocGetXattr != w[0] || fsIocSetXattr != w[1] {
		t.Fatalf("got %#x/%#x, want %#x/%#x", fsIocGetXattr, fsIocSetXattr, w[0], w[1])
	}
}
