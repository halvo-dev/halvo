//go:build linux || darwin

package archive

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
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

// readXZ decodes data with room for blocks blocks.
func readXZ(data io.Reader, blocks int) ([]byte, *xzReader, error) {
	r := newXZReader(data, maxXZDictionary, blocks)
	b, err := io.ReadAll(r)
	return b, r, err
}

// xzCompared bounds the content that compareXZ looks at.
const xzCompared = 4 << 20

const xzMark = "the next stream"

// xzNext is a stream with the content xzMark.
var xzNext = func() []byte {
	var buf bytes.Buffer
	w, err := xz.NewWriter(&buf)
	if err == nil {
		_, err = io.WriteString(w, xzMark)
	}
	if err = errors.Join(err, w.Close()); err != nil {
		panic(err)
	}
	return buf.Bytes()
}()

// libraryXZ decodes data with the reader of the xz package and reports whether
// it is a whole file. The package also takes a file for a whole one that is
// cut off where a block header should be; a stream behind it tells the two
// apart, because only a whole file is followed by its content.
func libraryXZ(data []byte) ([]byte, bool) {
	if len(data) == 0 {
		return nil, false
	}
	r, err := xz.ReaderConfig{DictCap: maxXZDictionary}.NewReader(io.MultiReader(bytes.NewReader(data), bytes.NewReader(xzNext)))
	if err != nil {
		return nil, false
	}
	b, err := io.ReadAll(io.LimitReader(r, xzCompared+int64(len(xzMark))))
	if len(b) > xzCompared {
		return b[:xzCompared], true
	}
	content, whole := bytes.CutSuffix(b, []byte(xzMark))
	return content, whole && err == nil
}

// compareXZ reads data with our reader and with that of the xz package. Both
// accept the same files with the same content. Two differences are wanted,
// where we are as strict as xz: errXZChunk and errXZHeader.
func compareXZ(t testing.TB, data []byte) {
	t.Helper()
	want, whole := libraryXZ(data)
	got, err := io.ReadAll(io.LimitReader(newXZReader(bytes.NewReader(data), maxXZDictionary, len(data)), xzCompared))
	if n := min(len(got), len(want)); !bytes.Equal(got[:n], want[:n]) {
		t.Fatalf("the content differs in the first %d bytes, %v\n%x", n, err, data)
	}
	if errors.Is(err, errXZChunk) || errors.Is(err, errXZHeader) {
		return
	}
	if whole != (err == nil) || whole && len(got) != len(want) {
		t.Fatalf("%d bytes, %v; the xz package has %d, whole: %v\n%x", len(got), err, len(want), whole, data)
	}
}

// sealXZ renews the checksums of the header of the first stream and of its
// first block, of the index at the given offset and of the footer behind it,
// so that a change behind them is not refused for the checksum.
func sealXZ(data []byte, index int) []byte {
	out := bytes.Clone(data)
	sum := func(from, to, at int) {
		binary.LittleEndian.PutUint32(out[at:], crc32.ChecksumIEEE(out[from:to]))
	}
	if len(out) < 24 {
		return out
	}
	sum(6, 8, 8)
	if end := 12 + int(out[12])*4; out[12] != 0 && end+4 <= len(out) {
		sum(12, end, end)
	}
	if footer := len(out) - 12; index >= 12 && index <= footer-8 {
		sum(index, footer-4, footer-4)
		sum(footer+4, footer+10, footer)
	}
	return out
}

// xzIndexOf is the offset of the index by the footer of the last stream.
func xzIndexOf(data []byte) int {
	if len(data) < 24 {
		return -1
	}
	return len(data) - 12 - (int(binary.LittleEndian.Uint32(data[len(data)-8:]))+1)*4
}

// The reader decodes what the writer of the xz package makes, whatever the
// reads look like, and counts the blocks.
// AC: SPEC-0003 AC-54
// Task: TASK-0765 AC-03
func TestXZReader(t *testing.T) {
	noise := make([]byte, 200<<10) // larger than one stored LZMA2 chunk
	state := uint32(7)
	for i := range noise {
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		noise[i] = byte(state & 0xff)
	}
	text := []byte(strings.Repeat("level-name=world\n", 5000))
	tar, err := os.ReadFile(filepath.Join("testdata", "tree-gnu.tar"))
	must(t, err)
	real9e, err := os.ReadFile(filepath.Join("testdata", "tree-gnu.tar.xz"))
	must(t, err)
	multi := append(append(xzed(t, text), make([]byte, 12)...), xzBlocksOf(t, text, 10_000, xz.SHA256)...)
	for _, c := range []struct {
		name    string
		data    []byte
		content []byte
		blocks  int
	}{
		{"xz -9e", real9e, tar, 1},
		{"text, no check", xzBlocksOf(t, text, 10_000, xz.None), text, 9},
		{"text, CRC32", xzBlocksOf(t, text, 10_000, xz.CRC32), text, 9},
		{"noise, CRC64", xzBlocksOf(t, noise, 70_000, xz.CRC64), noise, 3},
		{"chunks of 2 MiB", xzed(t, bytes.Repeat(text, 60)), bytes.Repeat(text, 60), 1},
		{"streams with padding", multi, append(bytes.Clone(text), text...), 10},
		{"no block", emptyXZStream(0), nil, 0},
		{"empty blocks", emptyXZStream(300), nil, 300},
	} {
		for i, wrap := range []func(io.Reader) io.Reader{func(r io.Reader) io.Reader { return r }, iotest.OneByteReader, iotest.DataErrReader} {
			got, r, err := readXZ(wrap(bytes.NewReader(c.data)), c.blocks)
			if err != nil || !bytes.Equal(got, c.content) || r.seen != c.blocks {
				t.Fatalf("%s, reads %d: %d bytes in %d blocks, %v", c.name, i, len(got), r.seen, err)
			}
			if c.blocks == 0 {
				continue
			}
			_, r, err = readXZ(wrap(bytes.NewReader(c.data)), c.blocks-1)
			if !errors.Is(err, ErrLimit) {
				t.Fatalf("%s, reads %d: one block too many: %v", c.name, i, err)
			}
			if _, err = r.Read(make([]byte, 1)); !errors.Is(err, ErrLimit) {
				t.Fatalf("%s, reads %d: the refusal does not stay: %v", c.name, i, err)
			}
		}
		got, err := io.ReadAll(iotest.OneByteReader(newXZReader(bytes.NewReader(c.data), maxXZDictionary, c.blocks)))
		if err != nil || !bytes.Equal(got, c.content) {
			t.Fatalf("%s, one byte at a time: %d bytes, %v", c.name, len(got), err)
		}
	}
}

// Archives of the xz tool extract: every check, blocks with and without their
// sizes in the header, stored chunks, other properties, streams with padding.
// A further filter was never supported.
// AC: SPEC-0003 AC-54
// Task: TASK-0765 AC-03
func TestXZArchivesOfTheTool(t *testing.T) {
	var content []byte // as in testdata/xz/generate.sh
	for i := range 1000 {
		content = fmt.Appendln(content, i+1)
	}
	for i := range 100 {
		sum := sha256.Sum256([]byte(strconv.Itoa(i + 1)))
		content = append(content, sum[:]...)
	}
	e := newEnv(t, 0)
	for name, times := range map[string]int{
		"none": 1, "crc32": 1, "crc64": 1, "sha256": 1, "threads": 1, "uneven": 1, "options": 1, "streams": 2, "filter": 0,
	} {
		data, err := os.ReadFile(filepath.Join("testdata", "xz", name+".xz")) //nolint:gosec // fixed testdata names
		must(t, err)
		dest, _, err := e.extractAs(t, "content.xz", data, DefaultLimits())
		if times == 0 {
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err != nil || e.content(t, dest+"/content") != strings.Repeat(string(content), times) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Each rule of the container is checked. The checksums are right again after
// each change, unless they are the change.
// Task: TASK-0765 AC-01
func TestXZReaderRefusals(t *testing.T) {
	valid := xzBlocksOf(t, []byte(strings.Repeat("block ", 9)), 30, xz.CRC32)
	index := xzIndexOf(valid)
	threads, err := os.ReadFile(filepath.Join("testdata", "xz", "threads.xz"))
	must(t, err)
	e := newEnv(t, 0)
	footer := len(valid) - 12
	first := 12 + (int(valid[12])+1)*4 // the first chunk
	second := first + 6 + int(binary.BigEndian.Uint16(valid[first+3:])) + 1
	packed := second + 1 - first
	check := first + packed + -packed&3
	if valid[second] != 0 || packed%4 == 0 || valid[index] != 0 || valid[index+1] != 2 || valid[index+7] != 0 {
		t.Fatalf("the test data has another layout: %x", valid)
	}
	edit := func(at int, b ...byte) []byte {
		out := bytes.Clone(valid)
		copy(out[at:], b)
		return sealXZ(out, index)
	}
	flip := func(at int) []byte {
		out := bytes.Clone(valid)
		out[at] ^= 1
		return out
	}
	sizes := func(at int, by byte) []byte {
		out := bytes.Clone(threads)
		out[at] += by
		return sealXZ(out, xzIndexOf(threads))
	}
	if threads[13] != 0xc0 {
		t.Fatalf("no sizes in the block header: %x", threads[:24])
	}
	// Instead of the end marker of the only block, a chunk that is too short
	// for the start of its content; the index has the size up to there.
	noMarker := func() []byte {
		one := xzBlocksOf(t, []byte(strings.Repeat("block ", 9)), 100, xz.None)
		end := first + 6 + int(binary.BigEndian.Uint16(one[first+3:])) + 1
		at := xzIndexOf(one)
		out := append(bytes.Clone(one[:end]), 0x80, 0, 0, 0, 0, 0) // six bytes for one
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
		moved := len(out)
		out = append(out, one[at:]...)
		out[moved+2] += 5
		return sealXZ(out, moved)
	}()
	// A block header that ends within the size of its chunks.
	shortHeader := func(flags byte) []byte {
		out := append(bytes.Clone(valid[:12]), 1, flags, 0x80, 0x80)
		return binary.LittleEndian.AppendUint32(out, crc32.ChecksumIEEE(out[12:]))
	}
	for name, data := range map[string][]byte{
		"no end marker":             noMarker,
		"short block header":        shortHeader(0x40),
		"short header, two filters": shortHeader(0x41),
		"empty file":                {},
		"wrong magic":               edit(4, 'x'),
		"unknown stream flag":       edit(6, 1),
		"unknown check":             edit(7, 2),
		"stream header checksum":    flip(8),
		"reserved block flag":       edit(13, 0x04),
		"two filters":               edit(13, 0x01),
		"another filter":            edit(14, 0x03),
		"filter properties":         edit(15, 2),
		"unknown dictionary":        edit(16, 41),
		"block header padding":      edit(17, 1),
		"block header checksum":     flip(20),
		"packed size too small":     sizes(14, 0xff),
		"packed size too large":     sizes(14, 1),
		"plain size too small":      sizes(16, 0xff),
		"plain size too large":      sizes(16, 1),
		"first chunk needs a reset": edit(first, 0x80),
		"reserved LZMA2 control":    edit(first, 0x40),
		"shorter chunk":             edit(first+4, valid[first+4]-1),
		"longer chunk":              edit(first+4, valid[first+4]+1),
		"shorter content":           edit(first+2, valid[first+2]-1),
		"longer content":            edit(first+2, valid[first+2]+1),
		"block padding":             edit(second+1, 1),
		"block checksum":            flip(check),
		"fewer blocks in the index": edit(index+1, 1),
		"more blocks in the index":  edit(index+1, 3),
		"overlong integer":          edit(index+1, 0x82, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x00),
		"unpadded size":             edit(index+2, valid[index+2]+1),
		"content size":              edit(index+3, valid[index+3]+1),
		"swapped sizes":             edit(index+2, valid[index+4], valid[index+5], valid[index+2], valid[index+3]),
		"index padding":             edit(index+7, 1),
		"index checksum":            flip(footer - 4),
		"index size":                edit(footer+4, valid[footer+4]+1),
		"footer checksum":           flip(footer),
		"footer flag":               edit(footer+8, 1),
		"another check in footer":   edit(footer+9, xz.CRC64),
		"footer magic":              edit(len(valid)-1, 'X'),
		"padding first":             append(make([]byte, 4), valid...),
		"cut between two blocks":    valid[:check+4],
		"three bytes of padding":    append(bytes.Clone(valid), 0, 0, 0),
		"garbage after a stream":    append(bytes.Clone(valid), "garbage"...),
	} {
		if got, _, err := readXZ(bytes.NewReader(data), 10); err == nil {
			t.Errorf("%s: %d bytes read", name, len(got))
		}
		if _, _, err := e.extractAs(t, "refused.xz", data, DefaultLimits()); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
		compareXZ(t, data)
	}
	for n := range valid {
		if got, _, err := readXZ(bytes.NewReader(valid[:n]), 10); err == nil {
			t.Fatalf("cut after %d bytes: %d bytes read", n, len(got))
		}
	}
}

// Both readers agree about every change of one byte.
// Task: TASK-0765 AC-04
func TestXZReaderAgreesOnChangedBytes(t *testing.T) {
	valid := xzBlocksOf(t, []byte(strings.Repeat("block ", 10)), 30, xz.CRC32)
	index := xzIndexOf(valid)
	for i := range valid {
		for v := range 256 {
			data := bytes.Clone(valid)
			data[i] = byte(v)
			compareXZ(t, data)
			if sealed := sealXZ(data, index); !bytes.Equal(sealed, data) {
				compareXZ(t, sealed)
			}
		}
	}
}

// xz refuses a chunk that is longer than its content, and so do we. With one
// byte more the file is right in all else: the chunk ends with the end marker,
// and the padding that follows is taken for the marker.
// AC: SPEC-0003 AC-54
// Task: TASK-0765 AC-02
func TestAttackXZChunkLongerThanItsContent(t *testing.T) {
	const size = 12 + 12 + 3 // of the first chunk, behind both headers
	content, valid := "block block ", []byte(nil)
	for padded := false; !padded; padded = (binary.BigEndian.Uint16(valid[size:])+1+6+1)%4 != 0 {
		content += "x"
		valid = xzed(t, []byte(content))
	}
	e := newEnv(t, 0)
	dest, _, err := e.extractAs(t, "right.xz", valid, DefaultLimits())
	must(t, err)
	if e.content(t, dest+"/right") != content {
		t.Fatal("other content")
	}
	declared := int(binary.BigEndian.Uint16(valid[size:]))
	for more := 1; size+declared+more < len(valid); more++ {
		data := bytes.Clone(valid)
		binary.BigEndian.PutUint16(data[size:], uint16(declared+more)) //nolint:gosec // smaller than the file
		if _, _, err := e.extractAs(t, "longer.xz", data, DefaultLimits()); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%d bytes more: %v", more, err)
		}
	}
}

// S-07: no size in an archive hides a block from the limit. Here one chunk in
// a few thousand blocks declares the blocks that follow as its own.
// AC: SPEC-0003 AC-54
// Task: TASK-0765 AC-01
func TestAttackXZHiddenBlocks(t *testing.T) {
	// A block with the stored chunk "x", without a check: 20 bytes, the end
	// marker is byte 16.
	plain := append(emptyXZBlock()[:12:12], 1, 0, 0, 'x', 0, 0, 0, 0)
	compressed := xzBlocksOf(t, bytes.Repeat([]byte("x"), 100), 100, xz.None)
	loud := bytes.Clone(compressed[12:xzIndexOf(compressed)])
	const chunk = 12 + 6 // the content of its chunk
	if loud[12] != 0xe0 {
		t.Fatal("the chunk is not compressed")
	}
	hidden := (chunk + 1<<16 - len(loud) - 16) / len(plain)
	binary.BigEndian.PutUint16(loud[chunk-3:], uint16(len(loud)+(hidden-1)*len(plain)+16-chunk-1)) //nolint:gosec // at most 1<<16-1
	group := append(loud, bytes.Repeat(plain, hidden)...)
	groups := maxXZBlocks/(hidden+1) + 2
	data := append(bytes.Clone(compressed[:12]), bytes.Repeat(group, groups)...)

	g, stop := newGuard(t.Context(), DefaultLimits().normalized())
	defer stop()
	x := &extractor{g: g}
	r, end, err := x.decoder(FormatTarXz, bytes.NewReader(data))
	must(t, err)
	defer end()
	n, err := io.Copy(io.Discard, r)
	if err = x.decodeError(err); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	// Each block has at least one byte of content.
	if n > maxXZBlocks {
		t.Fatalf("%d bytes from %d blocks decoded, the limit is %d", n, groups*(hidden+1), maxXZBlocks)
	}
}

// The reader keeps nothing of a block that it has read.
// Task: TASK-0765 AC-01
func TestXZReaderKeepsNoBlocks(t *testing.T) {
	const blocks = 200_000
	stream := emptyXZStream(blocks)
	last := append(emptyXZBlock()[:12:12], 1, 0, 0, 'x', 0, 0, 0, 0)
	data := append(stream[:12+blocks*16:12+blocks*16], last...) // cut off before the index
	heap := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc) //nolint:gosec // smaller than the memory
	}
	r := newXZReader(bytes.NewReader(data), maxXZDictionary, blocks+1)
	before := heap()
	if _, err := io.ReadFull(r, make([]byte, 1)); err != nil || r.seen != blocks+1 {
		t.Fatalf("%d blocks, %v", r.seen, err)
	}
	if grown := heap() - before; grown > blocks {
		t.Fatalf("%d bytes more in memory after %d blocks", grown, blocks)
	}
	runtime.KeepAlive(r)
	runtime.KeepAlive(data)
}

// S-07: an archive of more empty blocks than any real one has is refused at
// the limit; a few are fine.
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
