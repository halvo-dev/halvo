//go:build linux || darwin

package archive

import (
	"bytes"
	"encoding/binary"
	"io"
)

const (
	zipEndLen    = 22 // the end record without its comment
	zip64EndLen  = 56 // the ZIP64 end record
	zip64LocLen  = 20 // the locator of the ZIP64 end record
	zipEndSearch = 65 << 10
	maxZipEnd    = maxCentralDir + zip64EndLen + zip64LocLen + zipEndSearch
)

// zipSource is what archive/zip reads an archive from. While archive/zip opens
// the archive, it gets nothing but the end of the file from memory, which
// checkZipDirectory has seen. Afterwards the content of the entries comes from
// the file.
type zipSource struct {
	start int64         // offset of end in the file
	end   *bytes.Reader // nil once the archive is open
	file  io.ReaderAt
}

func (s *zipSource) ReadAt(p []byte, off int64) (int, error) {
	if s.end == nil {
		return s.file.ReadAt(p, off)
	}
	return s.end.ReadAt(p, off-s.start) // an error for what is not in memory
}

// opened releases the memory: archive/zip has the directory as its own values.
func (s *zipSource) opened(file io.ReaderAt) { s.file, s.end = file, nil }

// readZipEnd reads the central directory and the end records into memory, at
// most maxZipEnd bytes, and checks them there. The first look at the file only
// tells how much to read; what counts is the copy. It holds all that
// archive/zip looks at to open an archive: the bytes it searches for the end
// record and everything from the directory on. If ZIP64 records repeat the end
// record, the copy says that they count (preferZIP64).
func readZipEnd(file io.ReaderAt, size int64, maxEntries int) (*zipSource, zipDir, error) {
	dir, err := zipDirectory(file, size)
	if err == nil {
		err = dir.limits(maxEntries)
	}
	if err != nil {
		return nil, zipDir{}, err
	}
	start := max(0, min(int64(dir.offset), size-zipEndSearch)) //nolint:gosec // any value is a start, checkZipDirectory refuses a wrong one
	if size-start > maxZipEnd {
		return nil, zipDir{}, errorf(ErrInvalid, "end record far behind the central directory")
	}
	end := make([]byte, size-start)
	if n, _ := file.ReadAt(end, start); n < len(end) {
		return nil, zipDir{}, errorf(ErrInvalid, "unreadable zip archive")
	}
	s := &zipSource{start: start, end: bytes.NewReader(end)}
	if dir, err = zipDirectory(s, size); err == nil && preferZIP64(end, start, dir) {
		dir, err = zipDirectory(s, size)
	}
	if err == nil {
		err = checkZipDirectory(s, dir, maxEntries)
	}
	if err != nil {
		return nil, zipDir{}, err
	}
	return s, dir, nil
}

// preferZIP64 looks for one ZIP64 record and its locator between the directory
// d and the end record that repeat what the end record says. Info-ZIP writes
// them without need for an archive that it got from a pipe. A reader then has
// to guess whether they are something in front of the archive, so preferZIP64
// makes the end record in b, which begins at offset start of the file, refer to
// them as it does in an archive that needs them. Everything else stays a gap
// behind the directory, which checkZipDirectory refuses.
func preferZIP64(b []byte, start int64, d zipDir) bool {
	const length = zip64EndLen + zip64LocLen
	end, at := b[d.end-start:], d.end-length
	if !bytes.HasPrefix(end, []byte("PK\x05\x06")) {
		return false // the end record refers to them already
	}
	if at < start || uint64(at)-d.offset != d.size { //nolint:gosec // start ≥ 0
		return false // not as long as they are, or not in the copy
	}
	le := binary.LittleEndian
	records := b[at-start:][:length]
	want := le.AppendUint64([]byte("PK\x06\x06"), zip64EndLen-12)
	want = append(want, records[len(want):16]...) // the versions of the writer and for the reader
	want = le.AppendUint32(want, uint32(le.Uint16(end[4:])))
	want = le.AppendUint32(want, uint32(le.Uint16(end[6:])))
	want = le.AppendUint64(want, uint64(le.Uint16(end[8:])))
	want = le.AppendUint64(want, d.entries)
	want = le.AppendUint64(want, d.size)
	want = le.AppendUint64(want, d.offset)
	want = append(want, "PK\x06\x07\x00\x00\x00\x00"...)
	want = le.AppendUint64(want, uint64(at)) //nolint:gosec // at ≥ start
	want = le.AppendUint32(want, 1)
	if !bytes.Equal(records, want) {
		return false
	}
	copy(end[8:], bytes.Repeat([]byte{0xff}, 12)) // both counts, the size and the offset
	return true
}
