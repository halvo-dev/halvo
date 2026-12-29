package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// xzFile is an xz stream without content.
var xzFile = []byte{0xfd, '7', 'z', 'X', 'Z', 0, 0, 4, 0xe6, 0xd6, 0xb4, 0x46, 0, 0, 0, 0, 0x1c, 0xdf, 0x44, 0x21, 0x1f, 0xb6, 0xf3, 0x7d, 1, 0, 0, 0, 0, 4, 'Y', 'Z'}

type sourceMember struct {
	name string
	data []byte
	kind byte
}

// sourceList pins the two source files of sourceMembers.
func sourceList() string {
	var b strings.Builder
	for _, m := range sourceMembers()[:2] {
		fmt.Fprintf(&b, "netbase 6.5 %d %x debian/20261104T212339Z/pool/main/n/netbase/%s\n", len(m.data), sha256.Sum256(m.data), m.name)
	}
	return b.String()
}

func sourceMembers() []sourceMember {
	return []sourceMember{
		{"netbase_6.5.dsc", []byte("Source: netbase\n"), tar.TypeReg},
		{"netbase_6.5.tar.xz", xzFile, tar.TypeReg},
		{"README.txt", []byte("Source code\n"), tar.TypeReg},
		{"packages-halvod.txt", []byte("netbase 6.5 netbase 6.5\n"), tar.TypeReg},
		{"packages-halvo-panel.txt", []byte("netbase 6.5 netbase 6.5\n"), tar.TypeReg},
		{"source-packages.txt", []byte("the list\n"), tar.TypeReg},
	}
}

// sourceArchive writes a source archive as tools/release does: everything
// below one directory. A name with a slash is written as it is.
func sourceArchive(t *testing.T, root string, members []sourceMember) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: root + "/", Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		h := &tar.Header{Typeflag: m.kind, Name: root + "/" + m.name, Mode: 0o644, Size: int64(len(m.data))}
		if strings.Contains(m.name, "/") {
			h.Name = m.name
		}
		if m.kind == tar.TypeSymlink {
			h.Linkname = "README.txt"
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(m.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The secret scan accepts the xz files of a source archive only as the list
// of the source tree pins them, and scans everything else.
//
// Task: TASK-0684 AC-01
func TestSourceArchiveSecretScan(t *testing.T) {
	const root = "halvo-sources_1.0.0-beta.3"
	pins, err := parsePins(sourceList())
	if err != nil {
		t.Fatal(err)
	}
	add := func(m ...sourceMember) func([]sourceMember) []sourceMember {
		return func(all []sourceMember) []sourceMember { return append(all, m...) }
	}
	change := func(i int, data []byte) func([]sourceMember) []sourceMember {
		return func(all []sourceMember) []sourceMember { all[i].data = data; return all }
	}
	for _, tc := range []struct {
		name, file string
		edit       func([]sourceMember) []sourceMember
		want       string
	}{
		{"as listed", root + ".tar", add(), ""},
		{"not in the list", root + ".tar", add(sourceMember{"other_1.tar.xz", xzFile, tar.TypeReg}), root + "/other_1.tar.xz is not in the list"},
		{"plain file not in the list", root + ".tar", add(sourceMember{"notes.txt", []byte("x"), tar.TypeReg}), root + "/notes.txt is not in the list"},
		{"listed name in another directory", root + ".tar", add(sourceMember{"other/netbase_6.5.tar.xz", xzFile, tar.TypeReg}), "other/netbase_6.5.tar.xz is not in the list"},
		{"link", root + ".tar", func(all []sourceMember) []sourceMember {
			all[0] = sourceMember{all[0].name, nil, tar.TypeSymlink}
			return all
		}, "netbase_6.5.dsc is not in the list"},
		{"twice", root + ".tar", add(sourceMembers()[1]), "netbase_6.5.tar.xz occurs twice"},
		{"document twice", root + ".tar", add(sourceMembers()[2]), "README.txt occurs twice"},
		{"other content of the same size", root + ".tar", change(0, []byte("Source: NETBASE\n")), "netbase_6.5.dsc has 16 bytes with SHA-256"},
		{"other size", root + ".tar", change(1, xzFile[:31]), "netbase_6.5.tar.xz has 31 bytes"},
		{"listed file missing", root + ".tar", func(all []sourceMember) []sourceMember { return all[1:] }, "lacks netbase_6.5.dsc"},
		{"key in a document", root + ".tar", change(2, testMinisignKey()), "README.txt contains a minisign secret key"},
		{"xz as a document", root + ".tar", change(2, xzFile), "README.txt: xz data cannot be scanned"},
		{"listed file in another archive", "halvod_1.0.0-beta.3_linux_amd64.tar", add(), "netbase_6.5.tar.xz: xz data cannot be scanned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeArtifact(t, dir, root+".tar", sourceArchive(t, root, sourceMembers()))
			writeArtifact(t, dir, tc.file, sourceArchive(t, strings.TrimSuffix(tc.file, ".tar"), tc.edit(sourceMembers())))
			err := scanArtifacts(dir, time.Minute, pinnedArchives{root + ".tar": pins})
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("scan: %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("archive missing", func(t *testing.T) {
		dir := t.TempDir()
		writeArtifact(t, dir, "manifest.json", []byte("{}"))
		if err := scanArtifacts(dir, time.Minute, pinnedArchives{root + ".tar": pins}); err == nil || !strings.Contains(err.Error(), root+".tar: missing") {
			t.Fatalf("scan without the source archive: %v", err)
		}
	})
}

// A source archive has no place for data that the scan does not see: archive/tar
// skips or hides each of these.
//
// Task: TASK-0684 AC-01
func TestSourceArchiveHiddenData(t *testing.T) {
	const root = "halvo-sources_1.0.0-beta.3"
	pins, err := parsePins(sourceList())
	if err != nil {
		t.Fatal(err)
	}
	key := testMinisignKey()
	plain := sourceArchive(t, root, sourceMembers())
	// pax returns the archive with a PAX record in the header of one kind.
	pax := func(global bool) []byte {
		var b bytes.Buffer
		h := &tar.Header{Typeflag: tar.TypeDir, Name: root + "/", Mode: 0o755, Format: tar.FormatPAX, PAXRecords: map[string]string{"HALVO.note": string(key)}}
		if global {
			h = &tar.Header{Typeflag: tar.TypeXGlobalHeader, Format: tar.FormatPAX, PAXRecords: h.PAXRecords}
		}
		if err := tar.NewWriter(&b).WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if global {
			return append(b.Bytes(), plain...)
		}
		return append(b.Bytes(), plain[512:]...)
	}
	// set writes data at an offset and corrects the checksum of the header in
	// the block before or at it.
	set := func(header, off int, data []byte) []byte {
		out := bytes.Clone(plain)
		copy(out[off:], data)
		h := out[header : header+512]
		copy(h[148:156], "        ")
		sum := 0
		for _, c := range h {
			sum += int(c)
		}
		copy(h[148:156], fmt.Sprintf("%06o\x00 ", sum))
		return out
	}
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"nothing", plain, ""},
		{"PAX record", pax(false), "holds data besides its files"},
		{"global PAX record", pax(true), "is not in the list"},
		{"data after the end", slices.Concat(plain, key), "holds data besides its files"},
		{"zeros after the end", slices.Concat(plain, make([]byte, 512)), "holds data besides its files"},
		{"owner name", set(0, 265, key[:31]), "holds data besides its files"},
		{"after the name", set(0, len(root)+2, key[:40]), "holds data besides its files"},
		// The first file has 16 bytes, in the block after its header.
		{"padding of a file", set(512, 1024+16, key[:200]), "holds data besides its files"},
		{"cut before the end", plain[:len(plain)-512], "holds data besides its files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeArtifact(t, dir, root+".tar", tc.data)
			err := scanArtifacts(dir, time.Minute, pinnedArchives{root + ".tar": pins})
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("scan: %v, want %q", err, tc.want)
			}
		})
	}
}

// The lists of this source tree can be read; a damaged list accepts nothing.
//
// Task: TASK-0684 AC-01
func TestPinnedSourceLists(t *testing.T) {
	got, err := readPinnedArchives(filepath.Join("..", ".."), "1.0.0", sourceArchives)
	if err != nil {
		t.Fatal(err)
	}
	if names := slices.Collect(maps.Keys(got)); !slices.Equal(names, []string{"halvo-sources_1.0.0.tar"}) || len(got[names[0]]) == 0 {
		t.Fatalf("pinned archives %q", names)
	}
	line, _, _ := strings.Cut(sourceList(), "\n")
	for name, text := range map[string]string{
		"empty": "", "twice": sourceList() + line + "\n", "no size": strings.Replace(line, " 16 ", " x ", 1),
		"short hash": strings.Replace(line, " debian/", "0 debian/", 1), "field missing": "netbase 6.5 16\n",
		"a document": strings.Replace(line, "netbase_6.5.dsc", "README.txt", 1),
	} {
		if _, err := parsePins(text); err == nil {
			t.Errorf("%s: list accepted", name)
		}
	}
}
