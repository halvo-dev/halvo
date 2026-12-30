//go:build linux || darwin

package archive

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

// twoVersions is a file with the content first for the given number of reads
// and with the content then afterwards. It counts what is read.
type twoVersions struct {
	first, then []byte
	change      int
	reads       int
	bytes       int64
}

func (f *twoVersions) ReadAt(p []byte, off int64) (int, error) {
	data := f.first
	if f.reads >= f.change {
		data = f.then
	}
	f.reads++
	n, err := bytes.NewReader(data).ReadAt(p, off)
	f.bytes += int64(n)
	return n, err
}

// zipVersions extracts a zip archive once for each point at which the file can
// turn from one version into the other, and once without a change.
func zipVersions(t *testing.T, first, then []byte, lim Limits, check func(x *extractor, f *twoVersions, err error)) {
	t.Helper()
	if len(first) != len(then) {
		t.Fatalf("versions of %d and %d bytes", len(first), len(then))
	}
	e := newEnv(t, 0)
	lim = lim.normalized()
	for change := 0; ; change++ {
		g, stop := newGuard(t.Context(), lim)
		staging, err := e.root.CreateStaging(t.Context(), fmt.Sprintf("versions-%d", change))
		must(t, err)
		f := &twoVersions{first: first, then: then, change: change}
		x := newExtractor(g, e.root, "out", staging, lim, nil)
		check(x, f, x.zip(f, int64(len(first))))
		stop()
		e.cleanup(t, staging)
		if f.reads < change {
			return
		}
	}
}

// S-07: the directory that archive/zip parses is the one that was checked, and
// it is read once. A directory above the limits is never read as a whole,
// whenever the file changes.
// AC: SPEC-0003 AC-11
// Task: TASK-0767 AC-01
func TestZipDirectoryIsReadOnce(t *testing.T) {
	const entries = 50_000 // a directory of 2.3 MB
	large := lyingZip(entries, entries, -1)
	at := len(large) - zipEndLen
	small := bytes.Clone(large) // the same bytes with the end record of an empty archive
	clear(small[at+8 : at+16])
	binary.LittleEndian.PutUint32(small[at+16:], uint32(at)) //nolint:gosec // a small file
	lim := Limits{MaxEntries: 100}
	for name, v := range map[string][2][]byte{"grows": {small, large}, "shrinks": {large, small}} {
		var opened, refused int
		zipVersions(t, v[0], v[1], lim, func(_ *extractor, f *twoVersions, err error) {
			switch {
			case err == nil:
				opened++
			case errors.Is(err, ErrLimit), errors.Is(err, ErrInvalid):
				refused++
			default:
				t.Fatalf("%s after %d reads: %v", name, f.change, err)
			}
			if most := int64(2*zipEndSearch + 4096); f.bytes > most {
				t.Fatalf("%s after %d reads: %d bytes read to open an archive, want at most %d", name, f.change, f.bytes, most)
			}
		})
		if opened == 0 || refused == 0 {
			t.Fatalf("%s: %d times opened, %d times refused", name, opened, refused)
		}
	}
}

// What passed the check is what archive/zip gets, also if the file has another
// directory at the same place later.
// AC: SPEC-0003 AC-11
// Task: TASK-0767 AC-01
func TestZipDirectoryIsCheckedInMemory(t *testing.T) {
	const entries = 1000
	many := lyingZip(entries, entries, -1)
	one := bytes.Clone(many) // the comment of its only entry covers the others
	binary.LittleEndian.PutUint16(one[bytes.Index(one, []byte("PK\x01\x02"))+32:], (entries-1)*47)
	binary.LittleEndian.PutUint16(one[len(one)-zipEndLen+10:], 1)
	for name, v := range map[string][2][]byte{"more entries": {one, many}, "fewer entries": {many, one}} {
		var opened, refused int
		for f := (&twoVersions{first: v[0], then: v[1]}); f.reads >= f.change; f.change++ {
			f.reads = 0
			src, dir, err := readZipEnd(f, int64(len(one)), 100)
			if err != nil {
				refused++
				continue
			}
			opened++
			zr, err := zip.NewReader(src, int64(len(one)))
			if err != nil || len(zr.File) != 1 || dir.entries != 1 {
				t.Fatalf("%s after %d reads: %d entries checked, %v", name, f.change, dir.entries, err)
			}
		}
		if opened == 0 || refused == 0 {
			t.Fatalf("%s: %d times opened, %d times refused", name, opened, refused)
		}
	}
}

// hugeFile is a file of zeros with a few bytes at its end.
type hugeFile struct {
	size int64
	end  []byte
}

func (f hugeFile) ReadAt(p []byte, off int64) (int, error) {
	n := int(min(int64(len(p)), f.size-off))
	clear(p[:n])
	if at := f.size - int64(len(f.end)); off+int64(n) > at {
		if off < at {
			copy(p[at-off:n], f.end)
		} else {
			copy(p[:n], f.end[off-at:])
		}
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// S-07: how much of a file is read into memory is bounded before, also when the
// end record names a directory far in front of it.
// AC: SPEC-0003 AC-11
// Task: TASK-0767 AC-01
func TestZipEndIsBounded(t *testing.T) {
	le := binary.LittleEndian
	end := func(size int64, entries, dirSize, offset uint32) hugeFile {
		b := append([]byte("PK\x05\x06"), make([]byte, zipEndLen-4)...)
		le.PutUint16(b[10:], uint16(entries)) //nolint:gosec // a small count
		le.PutUint32(b[12:], dirSize)
		le.PutUint32(b[16:], offset)
		return hugeFile{size: size, end: b}
	}
	const at = 1 << 30
	for _, c := range []struct {
		name string
		file hugeFile
		want error
	}{
		{"directory above the limit", end(at+maxCentralDir+1+zipEndLen, 1, maxCentralDir+1, at), ErrLimit},
		{"directory in front of the file", end(1<<20, 1, 1<<21, 0), ErrInvalid},
		{"gap behind the directory", end(at, 1, 46, 0), ErrInvalid},
		{"no entry, gap in front of the end record", end(1<<50, 0, 0, 0), ErrInvalid},
	} {
		if _, _, err := readZipEnd(c.file, c.file.size, 100); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// A ZIP64 record at the start of a file that ends with its locator.
	far := farZIP64(1 << 50)
	if _, _, err := readZipEnd(far, far.size, 100); !errors.Is(err, ErrInvalid) {
		t.Errorf("ZIP64 record far in front of its locator: %v", err)
	}
}

// farZIP64 is an empty archive whose ZIP64 record is at offset 0 and whose
// locator is at the end of the file.
func farZIP64(size int64) startAndEnd {
	record := append([]byte("PK\x06\x06"), make([]byte, zip64EndLen-4)...)
	end := append([]byte("PK\x06\x07"), make([]byte, zip64LocLen-4)...)
	end[16] = 1
	end = append(end, "PK\x05\x06\x00\x00\x00\x00\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\x00\x00"...)
	return startAndEnd{hugeFile: hugeFile{size: size, end: end}, start: record}
}

// startAndEnd is a hugeFile that begins with some bytes.
type startAndEnd struct {
	hugeFile
	start []byte
}

func (f startAndEnd) ReadAt(p []byte, off int64) (int, error) {
	n, err := f.hugeFile.ReadAt(p, off)
	if off < int64(len(f.start)) {
		copy(p[:n], f.start[off:])
	}
	return n, err
}

// The directory alone says how many bytes an entry has, compressed and not. A
// local header can move the content of an entry, but that adds nothing: what
// is read stays within the size of the archive, and what is written within the
// sizes of the directory.
// AC: SPEC-0003 AC-11
// Task: TASK-0767 AC-02
func TestZipSizesComeFromTheDirectory(t *testing.T) {
	const entries = 4
	content := strings.Repeat("the same content ", 200)
	var list []zipEntry
	for i := range entries {
		list = append(list, zipEntry{name: fmt.Sprintf("entry-%d", i), data: content})
	}
	honest := makeZip(t, list...)
	zr, err := zip.NewReader(bytes.NewReader(honest), int64(len(honest)))
	must(t, err)
	last, err := zr.File[entries-1].DataOffset()
	must(t, err)
	local := func(change func(header []byte, data int64)) []byte {
		out := bytes.Clone(honest)
		for _, f := range zr.File {
			data, err := f.DataOffset()
			must(t, err)
			change(out[data-30-int64(len(f.Name)):], data)
		}
		return out
	}
	le := binary.LittleEndian
	for name, c := range map[string]struct {
		then    []byte
		refused bool // for some points of the change
	}{
		"no change": {honest, false},
		// An overlap: refused only if zipOverlaps sees it.
		"one content":      {local(func(h []byte, data int64) { le.PutUint16(h[28:], uint16(last-data)) }), true}, //nolint:gosec // a small file
		"other sizes":      {local(func(h []byte, _ int64) { le.PutUint64(h[18:], 1<<40) }), false},
		"behind the end":   {local(func(h []byte, _ int64) { le.PutUint16(h[28:], 0xffff) }), true},
		"no header":        {local(func(h []byte, _ int64) { h[0] = 'x' }), true},
		"longer name":      {local(func(h []byte, _ int64) { h[26]++ }), true},
		"nothing but zero": {make([]byte, len(honest)), true},
	} {
		var whole, refused int
		zipVersions(t, honest, c.then, Limits{}, func(x *extractor, f *twoVersions, err error) {
			switch {
			case err == nil && x.bytes == int64(entries*len(content)):
				whole++
			case errors.Is(err, ErrInvalid):
				refused++
			default:
				t.Fatalf("%s after %d reads: %d bytes, %v", name, f.change, x.bytes, err)
			}
			// So small a file is read twice as a whole to open it. Each entry
			// adds its content, two looks at its local header and one at its
			// data descriptor.
			if most := int64(3*len(honest) + entries*(2*30+24)); f.bytes > most || x.consumed.Load() != f.bytes {
				t.Fatalf("%s after %d reads: %d bytes read, %d counted, want at most %d", name, f.change, f.bytes, x.consumed.Load(), most)
			}
			if x.bytes > int64(entries*len(content)) {
				t.Fatalf("%s after %d reads: %d bytes written", name, f.change, x.bytes)
			}
		})
		if whole == 0 || (refused > 0) != c.refused {
			t.Fatalf("%s: %d times whole, %d times refused", name, whole, refused)
		}
	}
}

// The end record of the copy may be another one than that of the first look, and
// have no room in front of it for the ZIP64 records that its gap speaks of.
// Task: TASK-0768 AC-01
func TestZipEndRecordAtTheStartOfTheCopy(t *testing.T) {
	const size = 2 * zipEndSearch
	empty := func(at, offset int) []byte {
		data := make([]byte, size)
		copy(data[at:], "PK\x05\x06")
		binary.LittleEndian.PutUint32(data[at+16:], uint32(offset)) //nolint:gosec // a small file
		return data
	}
	const at = size - zipEndSearch + 10
	f := &twoVersions{first: empty(size-zipEndLen, size-zipEndLen), then: empty(at, at-zip64EndLen-zip64LocLen)}
	for ; f.reads >= f.change; f.change++ {
		f.reads = 0
		if _, dir, err := readZipEnd(f, size, 100); (err != nil || dir.entries != 0) && !errors.Is(err, ErrInvalid) {
			t.Fatalf("after %d reads: %d entries, %v", f.change, dir.entries, err)
		}
	}
	if f.change < 3 {
		t.Fatalf("the file was read %d times", f.change)
	}
}
