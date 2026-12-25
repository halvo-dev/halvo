package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

// One case per rule that refuses a tar, each a small change to one that is
// accepted.
func TestStrictTarRefuses(t *testing.T) {
	t.Parallel()
	file := tarBytes(t, []tarFile{{Name: "a", Mode: 0o644, Body: "a"}}) // header, content, two zero blocks
	dir := tarBytes(t, []tarFile{{Name: "d/", Type: tar.TypeDir, Mode: 0o755}})
	link := tarBytes(t, []tarFile{{Name: "l", Type: tar.TypeSymlink, Mode: 0o777, Link: "a"}})
	set := func(data []byte, at int, value string) []byte {
		return patchHeader(data, func(h []byte) { copy(h[at:], value) })
	}
	read := func(data []byte) error {
		s := &strictTar{r: bytes.NewReader(data)}
		for {
			if _, err := s.Next(); err != nil {
				return err
			}
		}
	}
	long := strings.Repeat("n", 101)
	for _, tc := range []struct {
		name string
		data []byte
		want string // "": accepted
	}{
		{"file", file, ""},
		{"directory", dir, ""},
		{"symlink", link, ""},
		{"old GNU magic", set(file, 257, "ustar  \x00"), ""},
		{"owner name root", set(set(file, 265, "root"), 297, "root"), ""},
		{"name of 100 bytes", set(file, 0, long[:100]), ""},
		{"empty archive", make([]byte, 1024), ""},

		{"V7 header", set(file, 257, strings.Repeat("\x00", 8)), "is not ustar"},
		{"other ustar version", set(file, 263, "01"), "is not ustar"},
		{"checksum", append([]byte("b"), file[1:]...), "wrong checksum"},
		{"checksum spelling", slices.Concat(file[:154], []byte("  "), file[156:]), "wrong checksum"},
		{"old file type", set(file, 156, "\x00"), "entry type"},
		{"hard link", set(link, 156, "1"), "entry type '1'"},
		{"character device", set(file, 156, "3"), "entry type '3'"},
		{"FIFO", set(file, 156, "6"), "entry type '6'"},
		{"contiguous file", set(file, 156, "7"), "entry type '7'"},
		{"PAX header", tarBytes(t, []tarFile{{Name: "a", PAX: map[string]string{"HALVO.x": "x"}}}), "entry type 'x'"},
		{"global PAX header", set(file, 156, "g"), "entry type 'g'"},
		{"GNU long name", set(file, 156, "L"), "entry type 'L'"},
		{"GNU long link", set(file, 156, "K"), "entry type 'K'"},
		{"name prefix", set(file, 345, "usr"), "fields beyond"},
		{"end of the header", set(file, 511, "x"), "fields beyond"},
		{"data after the name", set(file, 50, "x"), "data after the name"},
		{"data after the link target", set(link, 200, "x"), "data after the link target"},
		{"name that is not ASCII", set(file, 0, "\xc3\xa4"), "not printable ASCII"},
		{"control character in the link target", set(link, 157, "a\n"), "not printable ASCII"},
		{"mode with a sign", set(file, 100, "-000644\x00"), "mode"},
		{"mode beyond the permission bits", set(file, 100, "0100644\x00"), "mode 100644"},
		{"owner", set(file, 108, "      0\x00"), "owner"},
		{"owner name", set(file, 265, "halvo"), "owner name"},
		{"data after the group name", set(file, 297, "root\x00x"), "owner name"},
		{"group", set(file, 116, "0000008\x00"), "group"},
		{"base-256 size", set(file, 124, "\x80\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x01"), "size"},
		{"empty size", set(file, 124, strings.Repeat("\x00", 12)), "size"},
		{"time", set(file, 136, "00000000000x"), "time"},
		{"data after a number", set(file, 136, "0000000000\x00x"), "time"},
		{"device number", set(file, 329, "0000001\x00"), "device number"},
		{"malformed device number", set(file, 337, "x"), "device"},
		{"directory with content", set(dir, 124, "00000000001\x00"), "content in an entry"},
		{"symlink with content", set(link, 124, "00000000001\x00"), "content in an entry"},
		{"symlink without a target", set(link, 157, "\x00"), "link target"},
		{"file with a link target", set(file, 157, "a"), "link target"},
		{"directory without a slash", set(dir, 0, "d\x00"), "ends in a slash"},
		{"file with a slash", set(file, 0, "a/"), "ends in a slash"},
		{"padding", slices.Concat(file[:1000], []byte("x"), file[1001:]), "data in the padding"},
		{"no end marker", file[:1024], "no end marker"},
		{"half an end marker", file[:1536], "no end marker"},
		{"truncated header", file[:300], "no end marker"},
		{"truncated content", set(file, 124, "00000007777\x00")[:1024], io.ErrUnexpectedEOF.Error()},
		{"entry after one zero block", slices.Concat(make([]byte, 512), file), "data after the end"},
		{"data after the end", append(slices.Clone(file), 0, 0, 1), "data after the end"},
		{"second tar", slices.Concat(file, file), "data after the end"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := read(tc.data)
			if tc.want == "" {
				if !errors.Is(err, io.EOF) {
					t.Fatal(err)
				}
				return
			}
			mustContain(t, err, tc.want)
		})
	}
}

// One case per rule that refuses a layer.
func TestAddLayerRefuses(t *testing.T) {
	t.Parallel()
	dir := func(name string) tarFile { return tarFile{Name: name, Type: tar.TypeDir, Mode: 0o755} }
	file := func(name string) tarFile { return tarFile{Name: name, Mode: 0o644, Body: "x"} }
	link := func(name, to string) tarFile {
		return tarFile{Name: name, Type: tar.TypeSymlink, Mode: 0o777, Link: to}
	}
	// The layer below: /etc/x, /usr/bin and the symlink /bin.
	base := gzipBytes(tarBytes(t, []tarFile{dir("etc/"), file("etc/x"), dir("usr/"), dir("usr/bin/"), link("bin", "usr/bin")}))
	for _, tc := range []struct {
		name  string
		files []tarFile
		limit func(*layerBuilder)
		blob  func([]byte) []byte
		want  string // "": accepted
	}{
		{name: "additions", files: []tarFile{dir("./"), dir("etc/"), file("./etc/x"), link("bin", "usr"), dir("a/"), file("a/b")}},
		{name: "name with .wh. inside", files: []tarFile{file("a.wh.b")}},

		{name: "whiteout", files: []tarFile{file("etc/.wh.x")}, want: `entry "etc/.wh.x": a whiteout`},
		{name: "opaque whiteout", files: []tarFile{file("etc/.wh..wh..opq")}, want: "a whiteout"},
		{name: "AUFS directory", files: []tarFile{dir(".wh..wh.plnk/")}, want: "a whiteout"},
		{name: "missing parent", files: []tarFile{file("srv/x")}, want: "its parent /srv is not a directory"},
		{name: "parent after its entry", files: []tarFile{file("srv/x"), dir("srv/")}, want: "its parent /srv is not a directory"},
		{name: "symlink as parent", files: []tarFile{file("bin/halvo")}, want: "its parent /bin is not a directory"},
		{name: "file as parent", files: []tarFile{file("etc/x/y")}, want: "its parent /etc/x is not a directory"},
		{name: "directory over a symlink", files: []tarFile{dir("bin/")}, want: "changes the type"},
		{name: "symlink over a directory", files: []tarFile{link("etc", "usr")}, want: "changes the type"},
		{name: "file over a symlink", files: []tarFile{file("bin")}, want: "changes the type"},
		{name: "symlink over a file", files: []tarFile{link("etc/x", "/")}, want: "changes the type"},
		{name: "path twice", files: []tarFile{file("a"), file("a")}, want: "a second entry"},
		{name: "path twice in two spellings", files: []tarFile{file("a"), file("./a")}, want: "a second entry"},
		{name: "absolute path", files: []tarFile{file("/a")}, want: "not a clean relative path"},
		{name: "parent path", files: []tarFile{file("../a")}, want: "not a clean relative path"},
		{name: "parent path inside", files: []tarFile{file("etc/../a")}, want: "not a clean relative path"},
		{name: "current directory inside", files: []tarFile{file("etc/./a")}, want: "not a clean relative path"},
		{name: "./ twice", files: []tarFile{file("././a")}, want: "not a clean relative path"},
		{name: "two slashes", files: []tarFile{file("etc//a")}, want: "not a clean relative path"},
		{name: "two slashes at the end", files: []tarFile{dir("a//")}, want: "not a clean relative path"},
		{name: "file as root", files: []tarFile{file(".")}, want: "not a clean relative path"},
		{name: "empty name", files: []tarFile{file("")}, want: "not a clean relative path"},
		{name: "hard link", files: []tarFile{{Name: "a", Type: tar.TypeLink, Link: "etc/x"}}, want: "entry type '1'"},

		{name: "entries", files: []tarFile{file("a"), file("b")}, limit: func(b *layerBuilder) { b.entries = maxLayerEntries - 1 }, want: "more than 20000 entries"},
		{name: "unpacked bytes", files: []tarFile{file("a")}, limit: func(b *layerBuilder) { b.unpacked = maxUnpackedBytes - 700 }, want: "unpack to more than 536870912 bytes"},
		{name: "no unpacked bytes left", files: []tarFile{file("a")}, limit: func(b *layerBuilder) { b.unpacked = maxUnpackedBytes }, want: "unpack to more than 536870912 bytes"},
		{name: "kept bytes", files: []tarFile{file("a")}, limit: func(b *layerBuilder) { b.kept = maxKeptBytes }, want: "more than 268435456 bytes to keep"},

		{name: "second gzip member", files: []tarFile{file("a")}, blob: func(b []byte) []byte { return append(b, gzipBytes(nil)...) }, want: "data after the gzip member"},
		{name: "data after the gzip member", files: []tarFile{file("a")}, blob: func(b []byte) []byte { return append(b, 0) }, want: "data after the gzip member"},
		{name: "no gzip", blob: func([]byte) []byte { return make([]byte, 1024) }, want: "gzip"},
		{name: "gzip checksum", files: []tarFile{file("a")}, blob: func(b []byte) []byte { b[len(b)-8] ^= 1; return b }, want: "checksum"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &layerBuilder{files: map[string]pkgEntry{}, keep: keepAll}
			if _, err := b.addLayer(bytes.NewReader(base)); err != nil {
				t.Fatal(err)
			}
			if tc.limit != nil {
				tc.limit(b)
			}
			blob := gzipBytes(tarBytes(t, tc.files))
			if tc.blob != nil {
				blob = tc.blob(blob)
			}
			_, err := b.addLayer(bytes.NewReader(blob))
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			mustContain(t, err, tc.want)
		})
	}
}
