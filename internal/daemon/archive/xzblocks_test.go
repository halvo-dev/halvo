//go:build linux || darwin

package archive

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/ulikunitz/xz"
)

// emptyXZBlock is the shortest block there is: a header, the end marker of an
// empty LZMA2 stream and its padding, 16 bytes without a check.
func emptyXZBlock() []byte {
	b := []byte{2, 0, 0x21, 1, 0, 0, 0, 0}
	b = binary.LittleEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
	return append(b, 0, 0, 0, 0)
}

// emptyXZStream is a valid xz stream of n empty blocks without checks.
func emptyXZStream(n int) []byte {
	flags := []byte{0, 0}
	out := append(bytes.Clone(xzMagic), flags...)
	out = binary.LittleEndian.AppendUint32(out, crc32.ChecksumIEEE(flags))
	out = append(out, bytes.Repeat(emptyXZBlock(), n)...)
	index := binary.AppendUvarint([]byte{0}, uint64(n)) //nolint:gosec // a small count
	for range n {
		index = append(index, 13, 0) // unpadded and uncompressed size
	}
	for len(index)%4 != 0 {
		index = append(index, 0)
	}
	index = binary.LittleEndian.AppendUint32(index, crc32.ChecksumIEEE(index))
	out = append(out, index...)
	tail := binary.LittleEndian.AppendUint32(nil, uint32(len(index)/4-1)) //nolint:gosec // a small size
	tail = append(tail, flags...)
	out = binary.LittleEndian.AppendUint32(out, crc32.ChecksumIEEE(tail))
	return append(append(out, tail...), xzFooter...)
}

// xzBlocksOf compresses b in blocks of size bytes.
func xzBlocksOf(t testing.TB, b []byte, size int64, check byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := xz.WriterConfig{DictCap: 1 << 16, BlockSize: size, CheckSum: check, NoCheckSum: check == xz.None}.NewWriter(&buf)
	must(t, err)
	_, err = w.Write(b)
	must(t, err)
	must(t, w.Close())
	return buf.Bytes()
}

// The block counter follows every structure the decoder accepts, whatever
// the reads look like, and passes the bytes on unchanged.
// AC: SPEC-0003 AC-54
func TestXZBlocksCount(t *testing.T) {
	noise := make([]byte, 200<<10) // larger than one stored LZMA2 chunk
	state := uint32(7)
	for i := range noise {
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		noise[i] = byte(state & 0xff)
	}
	text := []byte(strings.Repeat("level-name=world\n", 5000))
	real9e, err := os.ReadFile(filepath.Join("testdata", "tree-gnu.tar.xz"))
	must(t, err)
	multi := append(append(xzed(t, text), make([]byte, 12)...), xzBlocksOf(t, text, 10_000, xz.SHA256)...)
	for _, c := range []struct {
		name   string
		data   []byte
		blocks int
	}{
		{"xz -9e", real9e, 1},
		{"text, no check", xzBlocksOf(t, text, 10_000, xz.None), 9},
		{"text, CRC32", xzBlocksOf(t, text, 10_000, xz.CRC32), 9},
		{"noise, CRC64", xzBlocksOf(t, noise, 70_000, xz.CRC64), 3},
		{"streams with padding", multi, 10},
		{"no block", emptyXZStream(0), 0},
		{"empty blocks", emptyXZStream(300), 300},
	} {
		for _, wrap := range []func(io.Reader) io.Reader{func(r io.Reader) io.Reader { return r }, iotest.OneByteReader, iotest.DataErrReader} {
			if _, err := io.Copy(io.Discard, must2(t)(xz.NewReader(bytes.NewReader(c.data)))); err != nil {
				t.Fatalf("%s: the decoder refuses the test data: %v", c.name, err)
			}
			b := newXZBlocks(wrap(bytes.NewReader(c.data)), c.blocks)
			got, err := io.ReadAll(b)
			if err != nil || !bytes.Equal(got, c.data) || b.seen != c.blocks {
				t.Fatalf("%s: %d blocks, %v", c.name, b.seen, err)
			}
			if c.blocks == 0 {
				continue
			}
			b = newXZBlocks(wrap(bytes.NewReader(c.data)), c.blocks-1)
			if _, err = io.ReadAll(b); !errors.Is(err, ErrLimit) {
				t.Fatalf("%s: one block too many: %v", c.name, err)
			}
			if _, err = b.Read(make([]byte, 1)); !errors.Is(err, ErrLimit) {
				t.Fatalf("%s: the refusal does not stay: %v", c.name, err)
			}
		}
	}
}

func must2(t *testing.T) func(*xz.Reader, error) io.Reader {
	return func(r *xz.Reader, err error) io.Reader {
		t.Helper()
		must(t, err)
		return r
	}
}

// What the counter cannot follow is refused, never passed on uncounted.
func TestXZBlocksRefusesOtherStructures(t *testing.T) {
	valid := emptyXZStream(2)
	edit := func(at int, b ...byte) []byte {
		out := bytes.Clone(valid)
		copy(out[at:], b)
		return out
	}
	const index = 12 + 2*16
	for name, data := range map[string][]byte{
		"wrong magic":            edit(4, 'x'),
		"padding first":          append(make([]byte, 4), valid...),
		"unknown stream flag":    edit(6, 1),
		"unknown check":          edit(7, 2),
		"reserved LZMA2 control": edit(12+12, 0x40),
		"index count":            edit(index+1, 3),
		"overlong integer":       edit(index+1, 0x82, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x00),
		"footer magic":           edit(len(valid)-1, 'X'),
		"garbage after a stream": append(bytes.Clone(valid), "garbage"...),
	} {
		if _, err := io.ReadAll(newXZBlocks(bytes.NewReader(data), 10)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// S-07: the xz package remembers every block of a stream. An archive of more
// empty blocks than any real one has is refused at the limit, before the
// decoder's memory grows further; a few are fine.
// AC: SPEC-0003 AC-54
// Task: TASK-0576 AC-01
func TestAttackXZBlockFlood(t *testing.T) {
	e := newEnv(t, 0)
	dest, _, err := e.extractAs(t, "few.xz", emptyXZStream(1000), DefaultLimits())
	must(t, err)
	if e.content(t, dest+"/few") != "" {
		t.Fatal("content of empty blocks")
	}
	if _, _, err = e.extractAs(t, "flood.xz", emptyXZStream(maxXZBlocks+1), DefaultLimits()); !errors.Is(err, ErrLimit) {
		t.Fatalf("flood: %v", err)
	}
}
