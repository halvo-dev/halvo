//go:build linux || darwin

package archive

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"io"
	"math"

	"github.com/ulikunitz/xz/lzma"
)

// maxXZBlocks bounds the blocks of one xz archive (S-07). The reader keeps
// nothing per block, so their number costs no memory. The bound limits the
// work: a block starts a decoder of its own and takes as little as 16 bytes of
// the archive. It allows an average block of 64 KiB in an archive of the
// maximum size; xz writes one block per stream, or blocks of several MiB with
// threads.
const maxXZBlocks = 1 << 20

var (
	xzMagic  = []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}
	xzFooter = []byte{'Y', 'Z'}
	xzCRC64  = crc64.MakeTable(crc64.ECMA)

	errXZ = errorf(ErrInvalid, "corrupt xz structure")
	// Two faults that xz refuses and the packages take for a regular end:
	// bytes left in a chunk, which they read as the next chunk, or a chunk too
	// short for the start of its content; and a block header that ends within
	// its fields.
	errXZChunk  = errorf(ErrInvalid, "xz chunk with another size than its content")
	errXZHeader = errorf(ErrInvalid, "xz block header with a broken field")
)

// xzReader decodes an xz file (the .xz file format 1.0.4 with the LZMA2 filter
// only: streams, stream padding, blocks, index and footer). It reads the
// container itself and gives the lzma package the chunks of one block at a
// time. So the file has one parser: a block counted is a block decoded. The
// reader of the xz package keeps every block of a stream until the index and
// has no limit. It accepts the same files and some that xz refuses: those of
// errXZChunk and errXZHeader, and files cut off in front of a block.
type xzReader struct {
	in   *bufio.Reader
	dict int64 // largest dictionary of a block
	max  int   // most blocks of the file
	seen int   // blocks of the file
	err  error // sticky

	started  bool // the file has a stream
	inStream bool
	kind     byte      // of the integrity check of the current stream
	check    hash.Hash // nil if it has none
	blocks   uint64    // of the current stream
	records  hash.Hash // over the sizes of its blocks, for the index
	block    *xzBlock  // the current one, nil between two
}

// newXZReader decodes in, which must hold nothing behind the xz file.
func newXZReader(in io.Reader, dict int64, blocks int) *xzReader {
	return &xzReader{in: bufio.NewReaderSize(in, compressedBuffer), dict: dict, max: blocks, records: sha256.New()}
}

func (x *xzReader) Read(p []byte) (int, error) {
	for x.err == nil && len(p) > 0 {
		if x.block == nil {
			x.err = x.next()
			continue
		}
		n, err := x.block.Read(p)
		if x.check != nil {
			_, _ = x.check.Write(p[:n])
		}
		if x.err = err; errors.Is(err, io.EOF) {
			x.err = x.endBlock()
		}
		if n > 0 {
			return n, nil // an error stays for the next call
		}
	}
	return 0, x.err
}

// next begins the next block and reads all that comes before it: the index of
// a stream, padding, the header of the next stream. io.EOF is the end of the
// file.
func (x *xzReader) next() error {
	for {
		if !x.inStream {
			if err := x.streamHeader(); err != nil {
				return err
			}
		}
		size, err := x.in.ReadByte()
		if err != nil {
			return xzCut(err)
		}
		if size != 0 {
			return x.blockHeader(size)
		}
		if err = x.index(); err != nil {
			return err
		}
		x.inStream = false
	}
}

func (x *xzReader) streamHeader() error {
	var h [12]byte
	for {
		_, err := io.ReadFull(x.in, h[:4])
		if x.started && errors.Is(err, io.EOF) {
			return io.EOF // nothing follows the last stream
		}
		if err != nil {
			return xzCut(err)
		}
		if !x.started || !xzZeros(h[:4]) {
			break
		}
	}
	if _, err := io.ReadFull(x.in, h[4:]); err != nil {
		return xzCut(err)
	}
	if !bytes.Equal(h[:6], xzMagic) || h[6] != 0 || binary.LittleEndian.Uint32(h[8:]) != crc32.ChecksumIEEE(h[6:8]) {
		return errXZ
	}
	switch x.kind = h[7]; x.kind {
	case 0x0:
		x.check = nil
	case 0x1:
		x.check = crc32.NewIEEE()
	case 0x4:
		x.check = crc64.New(xzCRC64)
	case 0xa:
		x.check = sha256.New()
	default:
		return errXZ
	}
	x.started, x.inStream, x.blocks = true, true, 0
	x.records.Reset()
	return nil
}

// blockHeader begins a block; size is the first byte of its header.
func (x *xzReader) blockHeader(size byte) error {
	x.blocks++
	if x.seen++; x.seen > x.max {
		return errorf(ErrLimit, "more than %d xz blocks", x.max)
	}
	h := make([]byte, (int(size)+1)*4)
	h[0] = size
	if _, err := io.ReadFull(x.in, h[1:]); err != nil {
		return xzCut(err)
	}
	end := len(h) - 4
	const furtherFilters, hasPacked, hasPlain = 0x03, 0x40, 0x80
	flags := h[1]
	if crc32.ChecksumIEEE(h[:end]) != binary.LittleEndian.Uint32(h[end:]) || flags&^(furtherFilters|hasPacked|hasPlain) != 0 {
		return errXZ
	}
	b := &xzBlock{chunks: xzChunks{in: x.in}, header: int64(len(h))}
	r := bytes.NewReader(h[2:end])
	var err error
	field := func(present bool) int64 {
		size := int64(-1)
		if present && err == nil {
			size, err = xzSize(r)
		}
		return size
	}
	b.packed, b.plain = field(flags&hasPacked != 0), field(flags&hasPlain != 0)
	if err == nil && flags&furtherFilters != 0 {
		return errXZ
	}
	filter := field(true)
	properties := h[end-r.Len() : end]
	const lzma2 = 0x21
	if err != nil || filter == lzma2 && len(properties) < 2 {
		return errXZHeader
	}
	if filter != lzma2 || properties[0] != 1 || !xzZeros(properties[2:]) {
		return errXZ
	}
	if b.dict, err = lzma.DecodeDictCap(properties[1]); err != nil || b.dict > x.dict {
		return errXZ
	}
	if x.check != nil {
		x.check.Reset()
	}
	x.block = b
	return nil
}

// endBlock checks what follows the chunks of a block.
func (x *xzReader) endBlock() error {
	b := x.block
	x.block = nil
	packed := b.chunks.size
	if b.packed >= 0 && b.packed != packed || b.plain >= 0 && b.plain != b.size {
		return errXZ
	}
	var sum []byte
	switch check := x.check.(type) {
	case nil:
	case hash.Hash32:
		sum = binary.LittleEndian.AppendUint32(nil, check.Sum32())
	case hash.Hash64:
		sum = binary.LittleEndian.AppendUint64(nil, check.Sum64())
	default:
		sum = check.Sum(nil)
	}
	padding := int(-packed & 3)
	tail := make([]byte, padding+len(sum))
	if _, err := io.ReadFull(x.in, tail); err != nil {
		return xzCut(err)
	}
	if !xzZeros(tail[:padding]) || !bytes.Equal(tail[padding:], sum) {
		return errXZ
	}
	xzRecord(x.records, b.header+packed+int64(len(sum)), b.size)
	return nil
}

// index checks the index and the footer of a stream. The first byte of the
// index is read. The sizes are compared by their hash, so the blocks need no
// list.
func (x *xzReader) index() error {
	r := &xzIndex{in: x.in}
	r.add(0)
	blocks, err := binary.ReadUvarint(r)
	if err != nil || blocks != x.blocks {
		return xzCut(err)
	}
	records := sha256.New()
	for range blocks {
		unpadded, err := xzSize(r)
		if err != nil {
			return xzCut(err)
		}
		plain, err := xzSize(r)
		if err != nil {
			return xzCut(err)
		}
		xzRecord(records, unpadded, plain)
	}
	for r.size%4 != 0 {
		if b, err := r.ReadByte(); err != nil || b != 0 {
			return xzCut(err)
		}
	}
	var tail [4 + 12]byte // the checksum of the index, the footer
	if _, err := io.ReadFull(x.in, tail[:]); err != nil {
		return xzCut(err)
	}
	footer := tail[4:]
	size := (int64(binary.LittleEndian.Uint32(footer[4:])) + 1) * 4
	if !bytes.Equal(records.Sum(nil), x.records.Sum(nil)) || binary.LittleEndian.Uint32(tail[:]) != r.crc ||
		binary.LittleEndian.Uint32(footer) != crc32.ChecksumIEEE(footer[4:10]) || size != r.size+4 ||
		footer[8] != 0 || footer[9] != x.kind || !bytes.Equal(footer[10:], xzFooter) {
		return errXZ
	}
	return nil
}

// xzIndex reads the bytes of an index that its checksum covers.
type xzIndex struct {
	in   *bufio.Reader
	size int64
	crc  uint32
	last [1]byte
}

func (r *xzIndex) ReadByte() (byte, error) {
	b, err := r.in.ReadByte()
	if err == nil {
		r.add(b)
	}
	return b, err
}

func (r *xzIndex) add(b byte) {
	r.last[0] = b
	r.crc = crc32.Update(r.crc, crc32.IEEETable, r.last[:])
	r.size++
}

// xzBlock decodes the chunks of one block.
type xzBlock struct {
	chunks  xzChunks
	decoder *lzma.Reader2 // begins with the first chunk
	dict    int64
	header  int64 // length of the header
	packed  int64 // size of the chunks by the header, -1 if it has none
	plain   int64 // size of the content by the header, -1 if it has none
	size    int64 // of the content so far
}

// Read returns io.EOF behind the last chunk. It never asks the decoder for
// more than the current chunk holds: a decoder that has returned the last byte
// of a chunk has also read all it needs of it.
func (b *xzBlock) Read(p []byte) (int, error) {
	c := &b.chunks
	if c.plain == 0 {
		if err := c.next(); err != nil {
			return 0, err
		}
	}
	if b.decoder == nil {
		var err error
		if b.decoder, err = (lzma.Reader2Config{DictCap: int(b.dict)}).NewReader2(c); err != nil {
			return 0, err
		}
	}
	n, err := b.decoder.Read(p[:min(len(p), max(c.plain, 1))])
	switch end := errors.Is(err, io.EOF); {
	case end && !c.last:
		return 0, errXZChunk
	case c.last && !end, n > c.plain:
		return 0, errXZ
	}
	c.plain -= n
	b.size += int64(n)
	return n, err
}

// xzChunks is what the decoder of a block reads from: whole LZMA2 chunks, one
// after the other, and nothing behind the current one.
type xzChunks struct {
	in    *bufio.Reader
	head  int   // bytes left of the header
	body  int   // bytes left behind the header
	plain int   // bytes of the content that the decoder has not returned
	last  bool  // the chunk is the end marker
	size  int64 // of all chunks so far
}

// next goes on to the next chunk. The decoder is done with the current one.
func (c *xzChunks) next() error {
	if c.head+c.body > 0 {
		return errXZChunk
	}
	h, err := c.in.Peek(1)
	if err != nil {
		return xzCut(err)
	}
	control := h[0]
	switch {
	case control == 0:
		c.head, c.last = 1, true
	case control <= 2: // stored
		c.head = 3
	case control >= 0xc0: // compressed, with a properties byte
		c.head = 6
	case control >= 0x80: // compressed
		c.head = 5
	default:
		return errXZ
	}
	if h, err = c.in.Peek(c.head); err != nil {
		return xzCut(err)
	}
	if c.head > 1 {
		c.plain = int(binary.BigEndian.Uint16(h[1:])) + 1
		c.body = c.plain
	}
	if c.head > 3 {
		c.plain += int(control&0x1f) << 16
		c.body = int(binary.BigEndian.Uint16(h[3:])) + 1
	}
	c.size += int64(c.head + c.body)
	return nil
}

func (c *xzChunks) Read(p []byte) (int, error) {
	left := &c.head
	if c.head == 0 {
		left = &c.body
	}
	if *left == 0 {
		return 0, errXZ // the content needs more than the chunk has
	}
	n, err := c.in.Read(p[:min(len(p), *left)])
	*left -= n
	if errors.Is(err, io.EOF) {
		err = errXZ
	}
	return n, err
}

// xzRecord adds the sizes of a block to a hash.
func xzRecord(h hash.Hash, unpadded, plain int64) {
	b := binary.LittleEndian.AppendUint64(make([]byte, 0, 16), uint64(unpadded)) //nolint:gosec // a bijection
	_, _ = h.Write(binary.LittleEndian.AppendUint64(b, uint64(plain)))           //nolint:gosec // a bijection
}

// xzSize reads a size, which has at most 63 bits.
func xzSize(r io.ByteReader) (int64, error) {
	v, err := binary.ReadUvarint(r)
	if err == nil && v > math.MaxInt64 {
		err = errXZ
	}
	return int64(v), err //nolint:gosec // checked above
}

// xzCut is the error for a structure that is wrong (nil) or cannot be read:
// the end of the file inside a structure is not its end.
func xzCut(err error) error {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errXZ
	}
	return err
}

func xzZeros(b []byte) bool {
	return bytes.Count(b, []byte{0}) == len(b)
}
