//go:build linux || darwin

package archive

import (
	"bytes"
	"encoding/binary"
	"io"
)

// maxXZBlocks bounds the blocks of one xz archive (S-07). The xz package
// keeps 16 bytes per block of a stream until it has checked the stream's
// index and has no limit of its own, while a block takes as little as 16
// bytes of the archive. The bound costs at most a few dozen MiB and allows an
// average block of 64 KiB in an archive of the maximum size; xz writes one
// block per stream, or blocks of several MiB with threads.
const maxXZBlocks = 1 << 20

var (
	xzMagic  = []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}
	xzFooter = []byte{'Y', 'Z'}
)

// xzBlocks passes an xz file through and follows its container structure (the
// .xz file format 1.0.4: streams, stream padding, blocks, LZMA2 chunks, index
// and footer) to count the blocks before the decoder sees them. It checks
// only what it needs to find the next block; all checksums and sizes are the
// decoder's. Data that does not have the structure is ErrInvalid, so the two
// can never disagree about where a block starts.
type xzBlocks struct {
	r    io.Reader
	max  int
	seen int // blocks of the whole file

	next   func(*xzBlocks, []byte) error // handles the next need bytes
	need   int                           // bytes next waits for
	head   []byte                        // bytes collected for next
	skip   int64                         // bytes to pass over before next
	err    error                         // sticky
	inFile bool                          // a first stream has begun

	check  int64 // length of a block's integrity check
	data   int64 // compressed size of the current block, for its padding
	blocks int   // blocks of the current stream
	ints   int64 // integers left in the index
	index  int64 // bytes of the index
	digits int   // bytes of the current integer
	value  uint64
}

func newXZBlocks(r io.Reader, limit int) *xzBlocks {
	b := &xzBlocks{r: r, max: limit, head: make([]byte, 0, 16)}
	b.expect(4, (*xzBlocks).streamStart)
	return b
}

func (b *xzBlocks) expect(n int, next func(*xzBlocks, []byte) error) {
	b.need, b.next, b.head = n, next, b.head[:0]
}

func (b *xzBlocks) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	n, err := b.r.Read(p)
	if serr := b.scan(p[:n]); serr != nil {
		b.err = serr
		return 0, serr // the decoder never sees the refused part
	}
	return n, err
}

func (b *xzBlocks) scan(p []byte) error {
	for len(p) > 0 {
		if b.skip > 0 {
			n := min(b.skip, int64(len(p)))
			b.skip -= n
			p = p[n:]
			continue
		}
		n := min(b.need-len(b.head), len(p))
		b.head = append(b.head, p[:n]...)
		p = p[n:]
		if len(b.head) == b.need {
			if err := b.next(b, b.head); err != nil {
				return err
			}
		}
	}
	return nil
}

var errXZ = errorf(ErrInvalid, "corrupt xz structure")

// streamStart handles the first four bytes of a stream, or four zero bytes of
// padding after a stream.
func (b *xzBlocks) streamStart(h []byte) error {
	switch {
	case bytes.Equal(h, xzMagic[:4]):
		b.expect(8, (*xzBlocks).streamHeader)
	case b.inFile && bytes.Equal(h, make([]byte, 4)):
		b.expect(4, (*xzBlocks).streamStart)
	default:
		return errXZ
	}
	b.inFile = true
	return nil
}

func (b *xzBlocks) streamHeader(h []byte) error {
	if !bytes.Equal(h[:2], xzMagic[4:]) || h[2] != 0 {
		return errXZ
	}
	switch h[3] { // the checks the decoder knows
	case 0x0:
		b.check = 0
	case 0x1:
		b.check = 4
	case 0x4:
		b.check = 8
	case 0xa:
		b.check = 32
	default:
		return errXZ
	}
	b.blocks = 0
	b.expect(1, (*xzBlocks).block)
	return nil
}

// block handles the size byte of a block header; zero starts the index.
func (b *xzBlocks) block(h []byte) error {
	if h[0] == 0 {
		b.index, b.ints, b.digits, b.value = 1, -1, 0, 0
		b.expect(1, (*xzBlocks).indexByte)
		return nil
	}
	b.blocks++
	if b.seen++; b.seen > b.max {
		return errorf(ErrLimit, "more than %d xz blocks", b.max)
	}
	b.skip = (int64(h[0])+1)*4 - 1
	b.data = 0
	b.expect(1, (*xzBlocks).chunk)
	return nil
}

// chunk handles the control byte of an LZMA2 chunk; zero ends the block.
func (b *xzBlocks) chunk(h []byte) error {
	switch c := h[0]; {
	case c == 0:
		b.data++
		b.skip = (4-b.data%4)%4 + b.check
		b.expect(1, (*xzBlocks).block)
	case c <= 2:
		b.expect(2, (*xzBlocks).storedChunk)
	case c >= 0xc0:
		b.skipChunk(1) // a properties byte precedes the data
	case c >= 0x80:
		b.skipChunk(0)
	default:
		return errXZ
	}
	return nil
}

func (b *xzBlocks) storedChunk(h []byte) error {
	size := int64(binary.BigEndian.Uint16(h)) + 1
	b.data += 3 + size
	b.skip = size
	b.expect(1, (*xzBlocks).chunk)
	return nil
}

func (b *xzBlocks) skipChunk(properties int64) {
	b.expect(4, func(b *xzBlocks, h []byte) error {
		size := int64(binary.BigEndian.Uint16(h[2:])) + 1 + properties
		b.data += 5 + size
		b.skip = size
		b.expect(1, (*xzBlocks).chunk)
		return nil
	})
}

// indexByte handles one byte of the index's integers: the number of blocks,
// then two sizes per block.
func (b *xzBlocks) indexByte(h []byte) error {
	b.index++
	if b.digits == 9 {
		return errXZ // an integer has at most nine bytes
	}
	b.value |= uint64(h[0]&0x7f) << (7 * b.digits)
	b.digits++
	b.head = b.head[:0]
	if h[0]&0x80 != 0 {
		return nil
	}
	if b.ints < 0 {
		if b.value != uint64(b.blocks) { //nolint:gosec // blocks is a count
			return errXZ
		}
		b.ints = 2 * int64(b.blocks)
	} else {
		b.ints--
	}
	b.digits, b.value = 0, 0
	if b.ints == 0 {
		b.skip = (4-b.index%4)%4 + 4 + 10 // padding, CRC32, footer without its magic
		b.expect(2, (*xzBlocks).footer)
	}
	return nil
}

func (b *xzBlocks) footer(h []byte) error {
	if !bytes.Equal(h, xzFooter) {
		return errXZ
	}
	b.expect(4, (*xzBlocks).streamStart)
	return nil
}
