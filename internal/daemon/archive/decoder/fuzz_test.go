//go:build linux || darwin

package decoder

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	at "github.com/halvo/halvo/internal/daemon/archive/archivetest"
)

// fuzzDecode decodes b and asserts what the daemon relies on: the decoder ends
// without a panic, and a stream that it calls complete is a complete tar
// within the limits. A bomb ends at the pipe, as it does at the daemon.
func fuzzDecode(t *testing.T, b []byte) {
	const most = 4 << 20
	out := &cappedBuffer{left: most}
	if err := Decode(bytes.NewReader(b), int64(len(b)), out); err != nil {
		if exitCode(err) == 0 {
			t.Fatal("an error without an exit code:", err)
		}
		return
	}
	entries := 0
	for r := tar.NewReader(&out.Buffer); ; entries++ {
		hdr, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal("broken stream:", err)
		}
		if _, err = io.CopyN(io.Discard, r, hdr.Size); err != nil {
			t.Fatal("broken stream:", err)
		}
	}
	if entries > maxEntries {
		t.Fatal(entries, "entries")
	}
}

type cappedBuffer struct {
	bytes.Buffer
	left int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.left -= len(p); c.left < 0 {
		return 0, io.ErrClosedPipe
	}
	return c.Buffer.Write(p)
}

func lowerDictionary(f *testing.F) {
	was := maxDictionary
	maxDictionary = 8 << 20
	f.Cleanup(func() { maxDictionary = was })
}

// FuzzHelperArchive (SPEC-0003 AC-55, S-07): whole archives. The checksums keep
// most changes away from the headers, so this one is for the methods.
// AC: SPEC-0003 AC-55
func FuzzHelperArchive(f *testing.F) {
	for _, dir := range []string{"7z", "rar"} {
		names, err := filepath.Glob(filepath.Join(testdata, dir, "*[r71z]"))
		if err != nil || len(names) < 10 {
			f.Fatal(names, err)
		}
		for _, name := range names {
			b, err := os.ReadFile(name) //nolint:gosec // fixed testdata names
			if err != nil {
				f.Fatal(err)
			}
			if len(b) < 8<<10 {
				f.Add(b)
			}
		}
	}
	lowerDictionary(f)
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) <= 1<<20 {
			fuzzDecode(t, b)
		}
	})
}

// FuzzHelperHeader (SPEC-0003 AC-55, S-07): headers with the right checksums,
// so that every change reaches the parsers.
// AC: SPEC-0003 AC-55
func FuzzHelperHeader(f *testing.F) {
	const sevenZip, rar5, rar4 = 0, 1, 2
	entry := at.Entry{Name: "a.txt", Data: "hello"}
	for _, b := range [][]byte{
		at.SevenZip(entry, at.Entry{Name: "d", Mode: at.Dir | 0o755}), at.SevenZip(entry, at.Entry{Name: "d", Mode: at.Dir, NoAttributes: true}, at.Entry{Name: "e"}), fixture(f, "7z/lzma.7z"), fixture(f, "7z/bcj2.7z"),
	} {
		offset := int(b[12]) | int(b[13])<<8
		f.Add(uint8(sevenZip), b[signatureHeader+offset:], b[signatureHeader:signatureHeader+offset])
	}
	file := at.Rar5File{Entry: entry, Extra: at.Rar5Redirect(1, "x")}
	whole := at.Rar5Files(0, file)
	skip := len(at.Rar5Signature) + len(at.Rar5Block(1, nil, nil, 0)) + 5 // checksum and size
	f.Add(uint8(rar5), whole[skip:len(whole)-len(at.Rar5Block(5, nil, nil, 0))-len(entry.Data)], []byte(entry.Data))
	f.Add(uint8(rar4), at.Rar4File(0, 5, entry)[2:][:25+len(entry.Name)+5], []byte(entry.Data))
	lowerDictionary(f)
	f.Fuzz(func(t *testing.T, format uint8, header, data []byte) {
		if len(header) > 64<<10 || len(data) > 64<<10 {
			return
		}
		switch format % 3 {
		case sevenZip:
			fuzzDecode(t, at.SevenZipHeader(data, header))
		case rar5:
			fuzzDecode(t, slices.Concat([]byte(at.Rar5Signature), at.Rar5Block(1, nil, nil, 0), at.Rar5Header(header, data), at.Rar5Block(5, nil, nil, 0)))
		case rar4:
			if len(header) < 5 {
				return
			}
			kind, flags := header[0], uint16(header[1])|uint16(header[2])<<8
			fuzzDecode(t, slices.Concat([]byte(at.Rar4Signature), at.Rar4Block(0x73, 0, make([]byte, 6), nil), at.Rar4Block(kind, flags, header[5:], data)))
		}
	})
}
