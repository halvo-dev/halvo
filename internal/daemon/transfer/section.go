//go:build linux || darwin

package transfer

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"
)

// The streamTransfer body (contracts/openapi/daemon.yaml, SPEC-0011 D47(2),
// D30) is the data section, then the repository section exactly when the
// claim took the node-local repository, and nothing after the last section.
// Each section is a 24-byte header followed by exactly one
// archive.StreamTree gzip member:
//
//	[0:8]   magic "HALVOSEC"
//	[8]     version 1
//	[9]     kind 1 = data, 2 = repository
//	[10:16] reserved, zero
//	[16:24] the measured bytes of the section's tree (uint64, big-endian,
//	        at most math.MaxInt64)

// SectionHeaderSize is the size of one section header.
const SectionHeaderSize = 24

// Section kinds of the stream body.
const (
	SectionData       uint8 = 1
	SectionRepository uint8 = 2
)

var sectionMagic = [8]byte{'H', 'A', 'L', 'V', 'O', 'S', 'E', 'C'}

const sectionVersion = 1

// ErrFraming matches a body that violates the section framing (422
// validation_failed): a wrong magic or version, an unknown kind, non-zero
// reserved bytes, a size above math.MaxInt64, a section out of order,
// repeated, missing or extra, a truncated header and any byte after the last
// section.
var ErrFraming = errors.New("transfer: invalid stream framing")

// Section is one decoded section header.
type Section struct {
	Kind uint8
	Size int64
}

// MarshalBinary encodes the header; it refuses values ParseSection refuses.
func (s Section) MarshalBinary() ([]byte, error) {
	if (s.Kind != SectionData && s.Kind != SectionRepository) || s.Size < 0 {
		return nil, ErrFraming
	}
	b := make([]byte, SectionHeaderSize)
	copy(b, sectionMagic[:])
	b[8] = sectionVersion
	b[9] = s.Kind
	binary.BigEndian.PutUint64(b[16:], uint64(s.Size))
	return b, nil
}

// ParseSection decodes exactly SectionHeaderSize bytes (S-07: fixed size).
// The size is decoded as an unsigned 64-bit value and refused above
// math.MaxInt64 before any conversion or arithmetic.
func ParseSection(b []byte) (Section, error) {
	if len(b) != SectionHeaderSize {
		return Section{}, fmt.Errorf("%w: section header has %d bytes", ErrFraming, len(b))
	}
	if !bytes.Equal(b[:8], sectionMagic[:]) {
		return Section{}, fmt.Errorf("%w: wrong section magic", ErrFraming)
	}
	if b[8] != sectionVersion {
		return Section{}, fmt.Errorf("%w: unknown section version", ErrFraming)
	}
	if b[9] != SectionData && b[9] != SectionRepository {
		return Section{}, fmt.Errorf("%w: unknown section kind", ErrFraming)
	}
	for _, c := range b[10:16] {
		if c != 0 {
			return Section{}, fmt.Errorf("%w: reserved section bytes set", ErrFraming)
		}
	}
	size := binary.BigEndian.Uint64(b[16:])
	if size > math.MaxInt64 {
		return Section{}, fmt.Errorf("%w: section size out of range", ErrFraming)
	}
	return Section{Kind: b[9], Size: int64(size)}, nil
}

// framer reads a framed body: headers in the required order, each section's
// gzip member exactly, and the end of the body after the last section.
type framer struct {
	br   *bufio.Reader
	want []uint8 // the kinds still expected, in order
}

func newFramer(body io.Reader, repository bool) *framer {
	want := []uint8{SectionData}
	if repository {
		want = append(want, SectionRepository)
	}
	return &framer{br: bufio.NewReaderSize(body, 64<<10), want: want}
}

// next reads the next section header and checks it is the expected one.
func (f *framer) next() (Section, error) {
	var b [SectionHeaderSize]byte
	if _, err := io.ReadFull(f.br, b[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return Section{}, fmt.Errorf("%w: missing or truncated section", ErrFraming)
		}
		return Section{}, err
	}
	s, err := ParseSection(b[:])
	if err != nil {
		return Section{}, err
	}
	if len(f.want) == 0 {
		return Section{}, fmt.Errorf("%w: extra section", ErrFraming)
	}
	if s.Kind != f.want[0] {
		if s.Kind == SectionRepository && f.want[0] == SectionData {
			return Section{}, fmt.Errorf("%w: section out of order", ErrFraming)
		}
		if s.Kind == SectionData {
			return Section{}, fmt.Errorf("%w: repeated section", ErrFraming)
		}
		return Section{}, fmt.Errorf("%w: unexpected section", ErrFraming)
	}
	f.want = f.want[1:]
	return s, nil
}

// end requires the body to end after the last section: a further section
// header is an extra section, any other byte trailing data.
func (f *framer) end() error {
	if len(f.want) != 0 {
		return fmt.Errorf("%w: missing section", ErrFraming)
	}
	var probe [1]byte
	for range 8 { // a reader may return (0, nil); bounded retries
		n, err := f.br.Read(probe[:])
		switch {
		case n > 0:
			if probe[0] == sectionMagic[0] {
				return fmt.Errorf("%w: extra section or trailing data", ErrFraming)
			}
			return fmt.Errorf("%w: data after the last section", ErrFraming)
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return err
		}
	}
	return fmt.Errorf("%w: body does not end", ErrFraming)
}

// member returns a reader of exactly the compressed bytes of the gzip member
// at the current position, ending with io.EOF right after it. The member's
// end is found by a shadow gzip decoder that consumes the framer's buffered
// reader byte by byte (gzip and flate read an io.ByteReader no further than
// their member), so archive.ExtractTransferStream sees exactly one member
// followed by EOF and keeps its own trailing-data check; the framer then
// reads the next header right after the member. The shadow decoder runs at
// most one pipe chunk ahead of the consumer. stop must be called once the
// consumer is done: it ends the shadow decoder and waits for it, so the
// framer is never read concurrently; it returns the shadow decoder's error
// (nil when the member ended cleanly).
func (f *framer) member() (r io.Reader, stop func() error) {
	pr, pw := io.Pipe()
	t := &teeByteReader{r: f.br, w: pw}
	plain := &plainCounter{t: t}
	var wg sync.WaitGroup
	var shadowErr error
	wg.Go(func() {
		zr, err := gzip.NewReader(t)
		if err == nil {
			zr.Multistream(false)
			// Bounded by the consumer: the decoder advances only as far as
			// the consumer reads the forwarded member (one pipe chunk
			// ahead), and archive bounds the consumer's decompression.
			_, err = io.Copy(plain, zr) //nolint:gosec // G110: bounded by the consumer, see above

		}
		if err == nil {
			err = t.flush()
		}
		shadowErr = err
		if err != nil {
			_ = pw.CloseWithError(fmt.Errorf("transfer: stream member: %w", err))
			return
		}
		_ = pw.Close()
	})
	var once sync.Once
	return pr, func() error {
		once.Do(func() {
			_ = pr.CloseWithError(errStopped)
			wg.Wait()
		})
		return shadowErr
	}
}

var errStopped = errors.New("transfer: member consumer stopped")

// ErrCompressedLimit matches a member whose compressed bytes outgrow its
// plaintext (archive_limit_exceeded, S-07): deflate's stored blocks cost at
// most 5 bytes per 65 535, so more than plaintext + 1/8 + 1 MiB of input is
// a stream of zero-output blocks that would never trip the plaintext bound.
var ErrCompressedLimit = errors.New("transfer: compressed member exceeds its plaintext bound")

// compressedSlack is the fixed allowance of the compressed bound (gzip
// header and trailer, short members).
const compressedSlack = 1 << 20

// teeByteReader forwards exactly the bytes its reader returned to w, in
// chunks of at most teeChunk bytes, and bounds them by the plaintext the
// shadow decoder produced so far.
type teeByteReader struct {
	r     *bufio.Reader
	w     io.Writer
	buf   []byte
	n     int64 // compressed bytes read
	plain int64 // plaintext bytes decoded (same goroutine)
}

const teeChunk = 32 << 10

func (t *teeByteReader) admit(n int) error {
	t.n += int64(n)
	if t.n > t.plain+t.plain/8+compressedSlack {
		return ErrCompressedLimit
	}
	return nil
}

// plainCounter counts the shadow decoder's output.
type plainCounter struct{ t *teeByteReader }

func (p *plainCounter) Write(b []byte) (int, error) {
	p.t.plain += int64(len(b))
	return len(b), nil
}

func (t *teeByteReader) ReadByte() (byte, error) {
	c, err := t.r.ReadByte()
	if err != nil {
		return 0, err
	}
	if err = t.admit(1); err != nil {
		return 0, err
	}
	t.buf = append(t.buf, c)
	if len(t.buf) >= teeChunk {
		if err = t.flush(); err != nil {
			return 0, err
		}
	}
	return c, nil
}

func (t *teeByteReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if n > 0 {
		if aerr := t.admit(n); aerr != nil {
			return 0, aerr
		}
		t.buf = append(t.buf, p[:n]...)
		if len(t.buf) >= teeChunk {
			if ferr := t.flush(); ferr != nil {
				return 0, ferr
			}
		}
	}
	return n, err
}

func (t *teeByteReader) flush() error {
	if len(t.buf) == 0 {
		return nil
	}
	_, err := t.w.Write(t.buf)
	t.buf = t.buf[:0]
	return err
}
