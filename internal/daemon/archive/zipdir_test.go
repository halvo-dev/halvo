//go:build linux || darwin

package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// lyingZip (the TASK-0022 review's shape) has one local header and n central
// directory headers that all point to it. The end record declares
// declared entries and a directory of dirSize bytes at the real offset
// (dirSize < 0 means the real size).
func lyingZip(n, declared int, dirSize int) []byte {
	var b bytes.Buffer
	le := func(v any) { _ = binary.Write(&b, binary.LittleEndian, v) }
	le(uint32(0x04034b50))
	le([5]uint16{20, 0, 0, 0, 0})
	le([3]uint32{0, 0, 0})
	le([2]uint16{1, 0})
	b.WriteString("a")
	cdStart := b.Len()
	for i := 0; i < n; i++ {
		le(uint32(0x02014b50))
		le([6]uint16{20, 20, 0, 0, 0, 0})
		le([3]uint32{0, 0, 0})
		le([5]uint16{1, 0, 0, 0, 0})
		le([2]uint32{0, 0})
		b.WriteString("a")
	}
	if dirSize < 0 {
		dirSize = b.Len() - cdStart
	}
	le(uint32(0x06054b50))
	le([4]uint16{0, 0, uint16(declared), uint16(declared)}) //nolint:gosec // wraps on purpose
	le([2]uint32{uint32(dirSize), uint32(cdStart)})         //nolint:gosec // test sizes
	le(uint16(0))
	return b.Bytes()
}

// peakHeap runs f and reports the peak heap growth over the heap before.
func peakHeap(f func()) uint64 {
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var ms runtime.MemStats
		for {
			runtime.ReadMemStats(&ms)
			if ms.HeapAlloc > peak.Load() {
				peak.Store(ms.HeapAlloc)
			}
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	f()
	close(stop)
	<-done
	if peak.Load() < before.HeapAlloc {
		return 0
	}
	return peak.Load() - before.HeapAlloc
}

// TASK-0022 review B2 (S-07): archive/zip parses every central header up to
// the next non-header signature, whatever the end record declares. A 94 MB
// archive with 2 000 001 headers behind a 47-byte declared directory made
// archive/zip allocate 458 MiB before any limit applied. The bounded
// pre-scan refuses it before archive/zip runs.
func TestZipCentralDirectoryIsScannedBeforeArchiveZip(t *testing.T) {
	e := newEnv(t, 1<<30)
	ctx := context.Background()
	const n = 2_000_001
	for _, c := range []struct {
		name string
		data []byte
		want error
	}{
		{"declared 47 bytes, 2 000 001 real headers", lyingZip(n, n, 47), ErrInvalid},
		{"real size, entry count declared modulo 65 536", lyingZip(n, n, -1), ErrLimit},
	} {
		t.Run(c.name, func(t *testing.T) {
			e.n++
			src := "bomb.zip"
			_ = e.root.Remove(ctx, src)
			must(t, e.root.Create(ctx, src, bytes.NewReader(c.data), int64(len(c.data)), 0))
			staging, err := e.root.CreateStaging(ctx, "extract-bomb")
			must(t, err)
			var xerr error
			grew := peakHeap(func() { _, xerr = Extract(ctx, e.root, src, "out", staging, DefaultLimits(), nil) })
			e.cleanup(t, staging)
			if !errors.Is(xerr, c.want) {
				t.Fatalf("err = %v, want %v", xerr, c.want)
			}
			if grew > 32<<20 {
				t.Fatalf("heap grew by %d MiB before the refusal", grew>>20)
			}
			t.Logf("refused with %v; heap growth %d KiB", xerr, grew>>10)
		})
	}
	// Smaller shapes of the same lie, each refused.
	for _, c := range []struct {
		name string
		data []byte
	}{
		{"count lies within the limit", lyingZip(10, 9, -1)},
		{"size lies within the limit", lyingZip(10, 10, 46*10)},
		{"declared size beyond the end record", lyingZip(10, 10, 47*11)},
	} {
		_, _, err := e.extract(t, c.data, Limits{})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// The honest shape of the same archive is accepted by the scan (it then
	// fails as a collision of 10 entries with the same name "a").
	_, _, err := e.extract(t, lyingZip(10, 10, -1), Limits{})
	if !errors.Is(err, ErrInvalid) || errors.Is(err, ErrLimit) {
		t.Fatalf("honest directory: %v", err)
	}
}

// zipSigned is the offset of the last record with the signature PK a b, or -1.
func zipSigned(data []byte, a, b byte) int {
	return bytes.LastIndex(data, []byte{'P', 'K', a, b})
}

// zipFields are the count, the size and the offset in the end record.
type zipFields struct{ count, size, offset bool }

// withZIP64 moves the given fields of the end record of data, which has no
// comment, into a ZIP64 record.
func withZIP64(data []byte, moved zipFields) []byte {
	le := binary.LittleEndian
	at := len(data) - zipEndLen
	end := bytes.Clone(data[at:])
	record := le.AppendUint64([]byte("PK\x06\x06"), zip64EndLen-12)
	record = append(record, 45, 0, 45, 0, 0, 0, 0, 0, 0, 0, 0, 0)
	record = le.AppendUint64(record, uint64(le.Uint16(end[8:])))
	record = le.AppendUint64(record, uint64(le.Uint16(end[10:])))
	record = le.AppendUint64(record, uint64(le.Uint32(end[12:])))
	record = le.AppendUint64(record, uint64(le.Uint32(end[16:])))
	locator := append([]byte("PK\x06\x07"), 0, 0, 0, 0)
	locator = le.AppendUint64(locator, uint64(at)) //nolint:gosec // an offset
	locator = append(locator, 1, 0, 0, 0)
	if moved.count {
		le.PutUint32(end[8:], 0xffffffff)
	}
	if moved.size {
		le.PutUint32(end[12:], 0xffffffff)
	}
	if moved.offset {
		le.PutUint32(end[16:], 0xffffffff)
	}
	return bytes.Join([][]byte{data[:at], record, locator, end}, nil)
}

// withZipComment gives data, which has no comment, one.
func withZipComment(data []byte, comment string) []byte {
	out := append(bytes.Clone(data), comment...)
	binary.LittleEndian.PutUint16(out[len(data)-2:], uint16(len(comment))) //nolint:gosec // a short comment
	return out
}

// sealZip makes the end record of data speak of the directory that begins at
// the first directory header and ends at the record, and the same for ZIP64.
// So a change of the length of something in front of the end record is not
// refused for the sizes alone.
func sealZip(data []byte) []byte {
	le := binary.LittleEndian
	start, end := bytes.Index(data, []byte("PK\x01\x02")), zipSigned(data, 5, 6)
	if start < 0 || end < start || end+zipEndLen > len(data) {
		return data
	}
	out := bytes.Clone(data)
	dirEnd := end
	if loc := end - zip64LocLen; loc >= start && bytes.HasPrefix(out[loc:], []byte("PK\x06\x07")) {
		if at := zipSigned(out[:loc], 6, 6); at >= start && at+zip64EndLen <= loc {
			dirEnd = at
			le.PutUint64(out[loc+8:], uint64(at))       //nolint:gosec // an offset
			le.PutUint64(out[at+40:], uint64(at-start)) //nolint:gosec // at ≥ start
			le.PutUint64(out[at+48:], uint64(start))
		}
	}
	for _, field := range []struct{ at, value int }{{end + 12, dirEnd - start}, {end + 16, start}} {
		if le.Uint32(out[field.at:]) != 0xffffffff {
			le.PutUint32(out[field.at:], uint32(field.value)) //nolint:gosec // smaller than the file
		}
	}
	return out
}

// compareZip reads the directory of data with our check and with archive/zip.
// It returns the number of entries that each of them has, -1 for a refusal.
// What archive/zip opens after our check has passed is the directory that we
// have checked: entry by entry, and nothing in front of or behind them. That
// holds for the part of the file that archive/zip gets, and also if it got the
// whole file with that end.
func compareZip(t testing.TB, data []byte, maxEntries int) (ours, theirs int) {
	t.Helper()
	ours, theirs = -1, -1
	size := int64(len(data))
	open := func(data []byte) (*zip.Reader, error) { return zip.NewReader(bytes.NewReader(data), size) }
	zr, zerr := open(data)
	if zerr == nil {
		theirs = len(zr.File)
	}
	src, dir, err := readZipEnd(bytes.NewReader(data), size, maxEntries)
	if err != nil {
		return ours, theirs
	}
	if dir.entries > uint64(maxEntries) || dir.size > maxCentralDir { //nolint:gosec // maxEntries is positive
		t.Fatalf("the check passes %d entries in %d bytes\n%x", dir.entries, dir.size, data)
	}
	ours = int(dir.entries) //nolint:gosec // checked above
	end, err := io.ReadAll(src.end)
	must(t, err)
	if !bytes.Equal(end, data[src.start:]) { // ZIP64 records without need
		zr, zerr = open(append(bytes.Clone(data[:src.start]), end...))
	}
	part, err := zip.NewReader(src, size)
	if (err == nil) != (zerr == nil) {
		t.Fatalf("archive/zip opens the file: %v, and its end: %v\n%x", zerr, err, data)
	}
	if err != nil {
		return ours, theirs
	}
	sameEntries(t, zr.File, dir, data)
	sameEntries(t, part.File, dir, data)
	return ours, theirs
}

// sameEntries fails unless files are the entries of the directory dir of data.
func sameEntries(t testing.TB, files []*zip.File, dir zipDir, data []byte) {
	t.Helper()
	if uint64(len(files)) != dir.entries {
		t.Fatalf("archive/zip has %d entries, we have counted %d\n%x", len(files), dir.entries, data)
	}
	le := binary.LittleEndian
	raw := data[dir.offset:dir.end]
	for i, f := range files {
		name := 46 + int(le.Uint16(raw[28:]))
		extra := name + int(le.Uint16(raw[30:]))
		next := extra + int(le.Uint16(raw[32:]))
		if f.Name != string(raw[46:name]) || !bytes.Equal(f.Extra, raw[name:extra]) || f.Comment != string(raw[extra:next]) ||
			f.Flags != le.Uint16(raw[8:]) || f.Method != le.Uint16(raw[10:]) || f.CRC32 != le.Uint32(raw[16:]) || f.ExternalAttrs != le.Uint32(raw[38:]) {
			t.Fatalf("archive/zip has another entry %d than we have checked: %q\n%x", i, f.Name, data)
		}
		raw = raw[next:]
	}
	if len(raw) != 0 {
		t.Fatalf("%d bytes behind the last entry of archive/zip\n%x", len(raw), data)
	}
}

// zipCase is an archive and the number of entries that each reader has in it,
// -1 for a refusal.
type zipCase struct {
	name         string
	data         []byte
	ours, theirs int
}

// zipCases are archives in which the readers could take different records for
// the directory. They are the seeds of FuzzZipDirectory.
func zipCases(t testing.TB) []zipCase {
	t.Helper()
	le := binary.LittleEndian
	two := makeZip(t, zipEntry{name: "a", data: "1"}, zipEntry{name: "b/c", data: "2"})
	other := makeZip(t, zipEntry{name: "other", data: "3"})
	all := zipFields{count: true, size: true, offset: true}
	edit := func(data []byte, change func(b []byte)) []byte {
		out := bytes.Clone(data)
		change(out)
		return out
	}
	endOf := func(b []byte) []byte { return b[zipSigned(b, 5, 6):] }
	recordOf := func(b []byte) []byte { return b[zipSigned(b, 6, 6):] }
	locatorOf := func(b []byte) []byte { return b[zipSigned(b, 6, 7):] }
	// The offset of the directory counts the data in front.
	behind := func(front, data []byte) []byte {
		return append(bytes.Clone(front), edit(data, func(b []byte) {
			offset := endOf(b)[16:]
			le.PutUint32(offset, le.Uint32(offset)+uint32(len(front))) //nolint:gosec // a small file
		})...)
	}
	// An entry that leaves its size to a ZIP64 field, which has none.
	shortExtra := func() []byte {
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		_, err := w.CreateHeader(&zip.FileHeader{Name: "a", Extra: []byte{1, 0, 0, 0}})
		must(t, err)
		must(t, w.Close())
		return edit(buf.Bytes(), func(b []byte) { le.PutUint32(b[zipSigned(b, 1, 2)+24:], 0xffffffff) })
	}()
	file := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixed testdata names
		must(t, err)
		return data
	}
	unneeded := withZIP64(two, zipFields{})
	gap := func(data []byte, at, length int) []byte {
		return slices.Insert(bytes.Clone(data), at, make([]byte, length)...)
	}
	// The comment of an entry that archive/zip refuses holds another one. It is
	// where the directory would begin if the ZIP64 records were in front of it.
	shifted := func() []byte {
		dir := func(data []byte) []byte { return data[zipSigned(data, 1, 2) : len(data)-zipEndLen] }
		comment := append(make([]byte, zip64EndLen+zip64LocLen-len(dir(shortExtra))), dir(other)...)
		at := len(shortExtra) - zipEndLen
		data := slices.Insert(bytes.Clone(shortExtra), at, comment...)
		le.PutUint16(data[zipSigned(shortExtra, 1, 2)+32:], uint16(len(comment))) //nolint:gosec // a short comment
		size := endOf(data)[12:]
		le.PutUint32(size, le.Uint32(size)+uint32(len(comment))) //nolint:gosec // a short comment
		return withZIP64(data, zipFields{})
	}()
	// The comment of the last entry holds ZIP64 records that repeat the end
	// record, or others, of an empty directory.
	repeatedInComment := edit(unneeded, func(b []byte) {
		le.PutUint16(b[zipSigned(b, 1, 2)+32:], zip64EndLen+zip64LocLen)
		size := le.Uint32(endOf(b)[12:]) + zip64EndLen + zip64LocLen
		le.PutUint32(endOf(b)[12:], size)
		le.PutUint64(recordOf(b)[40:], uint64(size))
	})
	zip64InComment := edit(repeatedInComment, func(b []byte) {
		clear(recordOf(b)[24:48])
		le.PutUint64(recordOf(b)[48:], uint64(len(two)-zipEndLen)) //nolint:gosec // an offset
	})
	// The locator behind them finds the ones in the comment.
	locatorOfComment := edit(withZIP64(zip64InComment, zipFields{}), func(b []byte) {
		le.PutUint64(locatorOf(b)[8:], uint64(len(two)-zipEndLen)) //nolint:gosec // an offset
	})
	return []zipCase{
		{"two entries", two, 2, 2},
		{"Info-ZIP", file("tree-infozip.zip"), 16, 16},
		{"archive/zip", file("tree-go.zip"), 16, 16},
		{"no entry", makeZip(t), 0, 0},
		{"no end record", two[:len(two)-zipEndLen], -1, -1},

		{"comment", withZipComment(two, "a comment"), 2, 2},
		{"comment longer than the first search", withZipComment(two, strings.Repeat("c", 3000)), 2, 2},
		{"longest comment", withZipComment(two, strings.Repeat("c", 65535)), 2, 2},
		{"cut comment", withZipComment(two, "a comment")[:len(two)+3], -1, -1},
		{"bytes behind the comment", append(withZipComment(two, "a comment"), "more"...), 2, 2},
		{"too much behind the end record", append(bytes.Clone(two), make([]byte, 66<<10)...), -1, -1},

		{"data in front", append([]byte("in front"), two...), -1, 2},
		{"data in front, right offset", behind([]byte("in front"), two), 2, 2},

		{"two archives", append(bytes.Clone(other), two...), -1, 2},
		{"two archives, right offset", behind(other, two), 2, 2},
		{"end record in the comment", withZipComment(two, string(makeZip(t))), -1, 0},
		{"archive in the comment", withZipComment(two, string(other)), -1, 1},
		{"archive in the comment, right offset", withZipComment(two, string(behind(two, other))[len(two):]), 1, 1},
		{"last end record with a cut comment", append(bytes.Clone(two), "PK\x05\x06"+strings.Repeat("\xff", 18)...), -1, -1},

		{"one entry too few", lyingZip(10, 9, -1), -1, -1},
		{"one entry too many", lyingZip(10, 11, -1), -1, -1},
		{"size too small", lyingZip(10, 10, 46*10), -1, 10},
		{"size too large", lyingZip(10, 10, 47*11), -1, -1},
		{"something else behind the entries", edit(two, func(b []byte) { endOf(b)[10] = 1; b[zipSigned(b, 1, 2)] = 'x' }), -1, 1},
		{"entry without its signature", edit(two, func(b []byte) { b[zipSigned(b, 1, 2)] = 'x' }), -1, -1},
		{"entry with an extra field that is too short", shortExtra, 1, -1},

		{"ZIP64", withZIP64(two, all), 2, 2},
		{"ZIP64 of Info-ZIP", file("zip/zip64.zip"), 2, 2},
		{"ZIP64 for the count", withZIP64(two, zipFields{count: true}), 2, 2},
		{"ZIP64 for the size", withZIP64(two, zipFields{size: true}), 2, 2},
		{"ZIP64 for the offset", withZIP64(two, zipFields{offset: true}), 2, 2},
		{"ZIP64 with a comment", withZipComment(withZIP64(two, all), "a comment"), 2, 2},
		{"ZIP64 of Info-ZIP, content from a pipe", file("zip/pipe.zip"), 1, 1},
		{"ZIP64 of Info-ZIP, content from the standard input", file("zip/stdin.zip"), 1, 1},
		{"ZIP64 without need", unneeded, 2, 2},
		{"ZIP64 without need, no entry", withZIP64(makeZip(t), zipFields{}), 0, 0},
		{"ZIP64 without need, with a comment", withZipComment(unneeded, "a comment"), 2, 2},
		{"ZIP64 without need, other versions", edit(unneeded, func(b []byte) { recordOf(b)[12]++; recordOf(b)[14]++ }), 2, 2},
		{"ZIP64 without need, with more in the record", edit(unneeded, func(b []byte) { recordOf(b)[4]++ }), -1, 2},
		{"ZIP64 without need, another disk", edit(unneeded, func(b []byte) { recordOf(b)[16]++ }), -1, 2},
		{"ZIP64 without need, another disk of the directory", edit(unneeded, func(b []byte) { recordOf(b)[20]++ }), -1, 2},
		{"ZIP64 without need, another count for this disk", edit(unneeded, func(b []byte) { recordOf(b)[24]++ }), -1, 2},
		{"ZIP64 without need, another count", edit(unneeded, func(b []byte) { recordOf(b)[32]++ }), -1, 2},
		{"ZIP64 without need, another size", edit(unneeded, func(b []byte) { recordOf(b)[40]++ }), -1, 2},
		{"ZIP64 without need, another offset", edit(unneeded, func(b []byte) { recordOf(b)[48]++ }), -1, 2},
		{"ZIP64 without need, no locator", edit(unneeded, func(b []byte) { clear(locatorOf(b)[:zip64LocLen]) }), -1, 2},
		{"ZIP64 without need, locator for another disk", edit(unneeded, func(b []byte) { locatorOf(b)[4]++ }), -1, 2},
		{"ZIP64 without need, locator for another record", edit(unneeded, func(b []byte) { locatorOf(b)[8]++ }), -1, 2},
		{"ZIP64 without need, locator for two disks", edit(unneeded, func(b []byte) { locatorOf(b)[16]++ }), -1, 2},
		{"ZIP64 without need, locator for a record in a comment", locatorOfComment, -1, 2},
		{"ZIP64 without need, another count in the end record", edit(unneeded, func(b []byte) { endOf(b)[10]++ }), -1, -1},
		{"ZIP64 without need, another place in the end record", edit(unneeded, func(b []byte) { endOf(b)[12]++; endOf(b)[16]-- }), -1, -1},
		{"ZIP64 without need, twice", withZIP64(unneeded, zipFields{}), -1, 2},
		{"ZIP64 without need, a byte in front", gap(unneeded, len(two)-zipEndLen, 1), -1, 2},
		{"ZIP64 without need, a byte behind", gap(unneeded, len(unneeded)-zipEndLen, 1), -1, 2},
		{"ZIP64 without need, entry with an extra field that is too short", withZIP64(shortExtra, zipFields{}), 1, -1},
		{"ZIP64 without need, another directory where they would shift it", shifted, 1, 1},
		{"ZIP64 without need, in the comment of an entry", repeatedInComment, 2, 2},
		{"ZIP64 without need, others in the comment of an entry", zip64InComment, 2, 2},
		{"the length of ZIP64 records, but zeros", gap(two, len(two)-zipEndLen, zip64EndLen+zip64LocLen), -1, 2},
		{"ZIP64 with data in front", append([]byte("in front"), withZIP64(two, all)...), -1, -1},
		{"ZIP64 with one entry too many", edit(withZIP64(two, all), func(b []byte) { recordOf(b)[32]++ }), -1, -1},
		{"ZIP64 with 65,536 entries too many", edit(withZIP64(two, all), func(b []byte) { recordOf(b)[34]++ }), -1, 2},
		{"ZIP64 with another count for this disk", edit(withZIP64(two, all), func(b []byte) { recordOf(b)[24]++ }), 2, 2},
		{"ZIP64 on another disk", edit(withZIP64(two, all), func(b []byte) { locatorOf(b)[4]++ }), -1, -1},
		{"ZIP64 on two disks", edit(withZIP64(two, all), func(b []byte) { locatorOf(b)[16]++ }), -1, -1},
		{"ZIP64 with an offset outside the file", edit(withZIP64(two, all), func(b []byte) { le.PutUint64(locatorOf(b)[8:], uint64(len(b))) }), -1, -1},
		{"ZIP64 with a negative offset", edit(withZIP64(two, zipFields{count: true}), func(b []byte) { locatorOf(b)[15] = 0x80 }), -1, -1},
		{"no ZIP64 record at the offset", edit(withZIP64(two, all), func(b []byte) { locatorOf(b)[8]++ }), -1, -1},
	}
}

// Our check and archive/zip take the same bytes for the directory. The table
// also has what each of them refuses, so that a Go version with other rules is
// noticed. Where only we refuse, archive/zip accepts records that contradict
// each other. ZIP64 records without need, as Info-ZIP writes them, may only
// repeat the end record.
// Task: TASK-0766 AC-01, AC-02
// Task: TASK-0768 AC-01
func TestZipDirectoryReaders(t *testing.T) {
	for _, c := range zipCases(t) {
		t.Run(c.name, func(t *testing.T) {
			if ours, theirs := compareZip(t, c.data, 100); ours != c.ours || theirs != c.theirs {
				t.Fatalf("we have %d entries, archive/zip has %d; want %d and %d", ours, theirs, c.ours, c.theirs)
			}
		})
	}
	// The limit on entries holds before archive/zip reads anything.
	if ours, theirs := compareZip(t, lyingZip(10, 10, -1), 9); ours != -1 || theirs != 10 {
		t.Fatalf("one entry more than the limit: %d and %d", ours, theirs)
	}
}

// Info-ZIP writes ZIP64 records without need for content that it reads from its
// standard input. Such an archive extracts. An entry from a pipe has the type of
// a pipe, so it is left out and counted like every special file (SPEC-0003 D10).
// Task: TASK-0768 AC-02
func TestZipOfStandardInputExtracts(t *testing.T) {
	e := newEnv(t, 0)
	for name, want := range map[string]struct {
		content  string
		specials int
	}{"stdin.zip": {"hello\n", 0}, "pipe.zip": {"", 1}} {
		data, err := os.ReadFile(filepath.Join("testdata", "zip", name)) //nolint:gosec // fixed testdata names
		must(t, err)
		dest, res, err := e.extract(t, data, Limits{})
		if err != nil || res.Entries != 1 || res.SkippedBy != (Skips{Specials: want.specials}) {
			t.Fatalf("%s: %+v, %v", name, res, err)
		}
		if tree := e.tree(t, dest); len(tree) != 1-want.specials {
			t.Fatalf("%s: extracted %s", name, keys(tree))
		}
		if want.specials == 0 {
			if got := e.content(t, dest+"/-"); got != want.content {
				t.Fatalf("%s: content %q", name, got)
			}
		}
	}
}

// ZIP64 records that only repeat the end record change nothing for an archive.
// Any other gap in front of the end record is refused, and so is an archive that
// archive/zip cannot read, also if it has another directory at the place to
// which the records would shift the first one.
// Task: TASK-0768 AC-01
func TestZipWithUnneededZIP64(t *testing.T) {
	e := newEnv(t, 0)
	for _, c := range zipCases(t) {
		if !strings.HasPrefix(c.name, "ZIP64 without need") && !strings.HasPrefix(c.name, "the length of ZIP64") {
			continue
		}
		_, res, err := e.extract(t, c.data, Limits{})
		sound := c.ours > 0 && c.ours == c.theirs && !strings.Contains(c.name, "another directory")
		switch {
		case c.ours == 0: // no format begins with a ZIP64 record
		case sound && (err != nil || res.Entries != c.ours):
			t.Errorf("%s: %+v, %v", c.name, res, err)
		case !sound && !errors.Is(err, ErrInvalid):
			t.Errorf("%s: %+v, %v", c.name, res, err)
		}
	}
}
