//go:build linux || darwin

package decoder

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	iofs "io/fs"
	"math"

	"github.com/bodgit/sevenzip"
	"github.com/klauspost/compress/zstd"

	"github.com/halvo/halvo/internal/daemon/archive"
)

// signatureHeader is the length of the fixed start of a 7z archive.
const signatureHeader = 32

// sevenZip decodes a 7z archive. The module has no limits, so header is
// checked first (sevenZipHeader). The module then reads that checked header
// from memory, whatever happens to the file meanwhile, and only the packed
// data from r.
func sevenZip(r io.ReaderAt, size int64, out *output) error {
	header, err := readHeader(r, size)
	if err != nil || header == nil {
		return err
	}
	directories, err := checkHeader(header, size)
	if err != nil {
		return err
	}
	a, err := openWith(r, size, header)
	if err != nil {
		return err
	}
	// The dictionary of a folder is garbage when the next one begins. Two
	// large ones do not fit into the cgroup, so the helper runs with a memory
	// limit for the collector that is below it (backup.ArchiveHelper).
	for i, f := range a.File {
		if err = sevenZipFile(f, i < len(directories) && directories[i], out); err != nil {
			return err
		}
	}
	return nil
}

func sevenZipFile(f *sevenzip.File, directory bool, out *output) error {
	if f.UncompressedSize > 1<<62 {
		return errInvalid
	}
	mode := f.Mode()
	const reparsePoint = 0x400 // a link of Windows; Unix types are in the upper half
	if f.Attributes&0xf0000000 == 0 && f.Attributes&reparsePoint != 0 {
		mode = iofs.ModeSymlink
	}
	if directory && mode.IsRegular() { // the attributes do not say it, or there are none
		mode = iofs.ModeDir | 0o777
	}
	body, err := f.Open()
	if err != nil {
		return sevenZipError(err)
	}
	sum := crc32.NewIEEE()
	if err = out.entry(f.Name, mode, int64(f.UncompressedSize), io.TeeReader(body, sum)); err != nil {
		return sevenZipError(err)
	}
	if err = body.Close(); err != nil {
		return sevenZipError(err)
	}
	// The module does not say whether the archive has a checksum: 0 is none.
	if f.CRC32 != 0 && f.CRC32 != sum.Sum32() {
		return errInvalid
	}
	return nil
}

func sevenZipError(err error) error {
	var read *sevenzip.ReadError
	switch {
	case errors.Is(err, errInvalid):
		return err
	case errors.As(err, &read) && read.Encrypted:
		return errEncrypted
	case errors.Is(err, zstd.ErrWindowSizeExceeded), errors.Is(err, zstd.ErrDecoderSizeExceeded):
		return errTooLarge
	}
	return fmt.Errorf("%w: %w", errInvalid, err)
}

// readHeader returns the plain header of the archive, nil when it has no
// entries at all.
func readHeader(r io.ReaderAt, size int64) ([]byte, error) {
	var start [signatureHeader]byte
	if size < signatureHeader {
		return nil, errMultiVolume
	}
	if _, err := io.ReadFull(io.NewSectionReader(r, 0, signatureHeader), start[:]); err != nil {
		return nil, errInvalid
	}
	if crc32.ChecksumIEEE(start[12:]) != binary.LittleEndian.Uint32(start[8:]) {
		return nil, errInvalid
	}
	offset, length := binary.LittleEndian.Uint64(start[12:]), binary.LittleEndian.Uint64(start[20:])
	if length == 0 {
		return nil, nil
	}
	if length > maxHeader {
		return nil, errTooLarge
	}
	data := size - signatureHeader
	if offset > math.MaxInt64 || int64(offset) > data || int64(length) > data-int64(offset) {
		return nil, errMultiVolume // the header is at the end of the last volume
	}
	header := make([]byte, length)
	if _, err := io.ReadFull(io.NewSectionReader(r, signatureHeader+int64(offset), int64(length)), header); err != nil {
		return nil, errInvalid
	}
	if crc32.ChecksumIEEE(header) != binary.LittleEndian.Uint32(start[28:]) {
		return nil, errInvalid
	}
	if header[0] != idEncodedHeader {
		return header, nil
	}
	return unpackHeader(r, size, header)
}

// unpackHeader decodes a packed header. To the module it is the only file of
// an archive whose header names the same packed stream.
func unpackHeader(r io.ReaderAt, size int64, packed []byte) ([]byte, error) {
	p := &parser{b: packed[1:]}
	sizes, files := p.streams(size)
	if p.err != nil {
		return nil, p.err
	}
	if len(p.b) != 0 || len(sizes) != 1 || files != 1 {
		return nil, errInvalid
	}
	header := append([]byte{idHeader, idMainStreamsInfo}, packed[1:]...)
	header = append(header, idFilesInfo, 1, idEnd, idEnd)
	a, err := openWith(r, size, header)
	if err != nil {
		return nil, err
	}
	f := a.File[0]
	if f.UncompressedSize > maxHeader {
		return nil, errTooLarge
	}
	body, err := f.Open()
	if err != nil {
		return nil, sevenZipError(err)
	}
	plain := make([]byte, f.UncompressedSize)
	if _, err = io.ReadFull(body, plain); err != nil {
		return nil, sevenZipError(err)
	}
	if err = body.Close(); err != nil {
		return nil, sevenZipError(err)
	}
	if len(plain) == 0 || f.CRC32 != 0 && f.CRC32 != crc32.ChecksumIEEE(plain) {
		return nil, errInvalid
	}
	return plain, nil
}

// openWith opens the archive r with header in the place of its own.
func openWith(r io.ReaderAt, size int64, header []byte) (*sevenzip.Reader, error) {
	start := make([]byte, signatureHeader)
	copy(start, archive.Magic7z)
	start[7] = 4 // version 0.4
	binary.LittleEndian.PutUint64(start[12:], uint64(max(size-signatureHeader, 0)))
	binary.LittleEndian.PutUint64(start[20:], uint64(len(header)))
	binary.LittleEndian.PutUint32(start[28:], crc32.ChecksumIEEE(header))
	binary.LittleEndian.PutUint32(start[8:], crc32.ChecksumIEEE(start[12:]))
	a, err := sevenzip.NewReader(&replaced{start: start, data: r, size: size, header: header}, size+int64(len(header)))
	if err != nil {
		return nil, sevenZipError(err)
	}
	return a, nil
}

// replaced is an archive with another start and the header behind its end.
type replaced struct {
	start  []byte
	data   io.ReaderAt
	size   int64
	header []byte
}

func (a *replaced) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errInvalid
	}
	n := 0
	for len(p) > 0 {
		var k int
		var err error
		switch {
		case off < signatureHeader:
			k = copy(p, a.start[off:])
		case off < a.size:
			k, err = a.data.ReadAt(p[:min(int64(len(p)), a.size-off)], off)
			if k > 0 {
				err = nil
			}
		case off < a.size+int64(len(a.header)):
			k = copy(p, a.header[off-a.size:])
		default:
			err = io.EOF
		}
		n, off, p = n+k, off+int64(k), p[k:]
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// The property IDs of a header that the limits need.
const (
	idEnd              = 0x00
	idHeader           = 0x01
	idMainStreamsInfo  = 0x04
	idFilesInfo        = 0x05
	idPackInfo         = 0x06
	idUnpackInfo       = 0x07
	idSubStreamsInfo   = 0x08
	idSize             = 0x09
	idCRC              = 0x0a
	idFolder           = 0x0b
	idCodersUnpackSize = 0x0c
	idNumUnpackStream  = 0x0d
	idEmptyStream      = 0x0e
	idEmptyFile        = 0x0f
	idEncodedHeader    = 0x17
)

// Bounds of one folder. The most a real archive has are the four coders and
// seven inputs of BCJ2, with one more for each stream when it is encrypted.
const (
	maxCoders = 8
	maxInputs = 16
	// smallDictionaries is the room for the two that BCJ2 has beside the
	// large one.
	smallDictionaries = 32 << 20
)

// checkHeader refuses a header that would make the module allocate more than
// the limits allow. It reads the streams byte by byte as the module does and
// the files only for their number, because the rest is bounded by both, and for
// what the module knows but does not tell: which of them are directories.
func checkHeader(header []byte, size int64) (directories []bool, err error) {
	p := &parser{b: header}
	p.expect(p.byte(), idHeader)
	id := p.byte()
	if id == idMainStreamsInfo {
		p.streams(size)
		id = p.byte()
	}
	if id == idFilesInfo {
		directories = p.files()
	} else {
		p.expect(id, idEnd)
	}
	return directories, p.err
}

// files reads the list of files. An entry without a stream is a directory
// unless the list calls it an empty file; not every writer adds attributes
// that say so as well.
func (p *parser) files() (directories []bool) {
	n := p.count(maxEntries, errEntries)
	var empty, files []byte
	for p.err == nil {
		id := p.byte()
		if id == idEnd {
			break
		}
		property := p.take(p.number())
		switch id {
		case idEmptyStream:
			empty = property
		case idEmptyFile:
			files = property
		}
	}
	directories = make([]bool, n)
	stream := uint64(0)
	for i := range n {
		if bit(empty, i) {
			directories[i] = !bit(files, stream)
			stream++
		}
	}
	return directories
}

// bit returns bit i of a list of the header; the ones behind its end are 0.
func bit(b []byte, i uint64) bool { return i/8 < uint64(len(b)) && b[i/8]&(0x80>>(i%8)) != 0 }

// parser reads a header. The first error stays, and every read after it gives
// zeros, so that a caller may check once at its end.
type parser struct {
	b   []byte
	err error
}

func (p *parser) fail(err error) {
	if p.err == nil {
		p.b, p.err = nil, err
	}
}

func (p *parser) take(n uint64) []byte {
	if uint64(len(p.b)) < n {
		p.fail(errInvalid)
		return nil
	}
	b := p.b[:n]
	p.b = p.b[n:]
	return b
}

func (p *parser) byte() byte {
	if b := p.take(1); b != nil {
		return b[0]
	}
	return 0
}

func (p *parser) expect(got, want byte) {
	if got != want {
		p.fail(errUnsupported)
	}
}

// number reads a 7z number: the leading ones of the first byte count the bytes
// that follow, the bits behind them are its highest ones.
func (p *parser) number() uint64 {
	first := p.byte()
	var v uint64
	for i := range 8 {
		mask := byte(0x80) >> i
		if first&mask == 0 {
			return v | uint64(first&(mask-1))<<(8*i)
		}
		v |= uint64(p.byte()) << (8 * i)
	}
	return v
}

// count reads a number from 1 to limit; tooMany is the error above that.
func (p *parser) count(limit uint64, tooMany error) uint64 {
	n := p.number()
	if n == 0 {
		p.fail(errInvalid)
	}
	if n > limit {
		p.fail(tooMany)
		return 0
	}
	return n
}

// digests skips the checksums of n streams: which have one, then those.
func (p *parser) digests(n uint64) {
	if p.byte() == 0 {
		var defined uint64
		for i, b := range p.take((n + 7) / 8) {
			for bit := range uint64(8) {
				if uint64(i)*8+bit < n && b&(0x80>>bit) != 0 {
					defined++
				}
			}
		}
		n = defined
	}
	p.take(4 * n)
}

// streams reads the description of the packed streams up to its end. It
// returns the largest output of the coders of each folder and the number of
// files in all of them.
func (p *parser) streams(size int64) (sizes []uint64, files uint64) {
	id := p.byte()
	var packed uint64
	if id == idPackInfo {
		end := p.number()
		packed = p.count(4*maxEntries, errEntries)
		p.expect(p.byte(), idSize)
		data := uint64(max(size-signatureHeader, 0))
		for range packed {
			n := p.number()
			if end > data || n > data-end {
				p.fail(errMultiVolume)
				return nil, 0
			}
			end += n
		}
		if id = p.byte(); id == idCRC {
			p.digests(packed)
			id = p.byte()
		}
		p.expect(id, idEnd)
		id = p.byte()
	}
	if id == idUnpackInfo {
		var used uint64
		if sizes, used = p.folders(); used > packed {
			p.fail(errInvalid)
		}
		id = p.byte()
	}
	files = uint64(len(sizes))
	if id == idSubStreamsInfo {
		files = p.subStreams(files)
		id = p.byte()
	}
	p.expect(id, idEnd)
	return sizes, files
}

func (p *parser) folders() (sizes []uint64, packed uint64) {
	p.expect(p.byte(), idFolder)
	n := p.count(maxEntries, errEntries)
	p.expect(p.byte(), 0) // the folders are here, not in another stream
	coders := make([]uint64, 0, min(n, 1024))
	for range n {
		outputs, streams := p.folder()
		if p.err != nil {
			return nil, 0
		}
		coders = append(coders, outputs)
		packed += streams
	}
	p.expect(p.byte(), idCodersUnpackSize)
	sizes = make([]uint64, len(coders))
	for i, outputs := range coders {
		for range outputs {
			sizes[i] = max(sizes[i], p.number())
		}
	}
	id := p.byte()
	if id == idCRC {
		p.digests(n)
		id = p.byte()
	}
	p.expect(id, idEnd)
	return sizes, packed
}

// folder reads the coders of one folder and how they are connected. It returns
// the number of its outputs, one for each coder, and of its packed streams.
func (p *parser) folder() (outputs, packed uint64) {
	outputs = p.count(maxCoders, errUnsupported)
	var inputs, memory uint64
	for range outputs {
		flags := p.byte()
		method := p.take(uint64(flags & 0x0f))
		in := uint64(1)
		if flags&0x10 != 0 {
			in = p.count(maxInputs, errUnsupported)
			p.expect(p.byte(), 1) // nothing current has a coder with more outputs
		}
		var properties []byte
		if flags&0x20 != 0 {
			properties = p.take(p.count(1024, errUnsupported))
		}
		if flags&0xc0 != 0 {
			p.fail(errUnsupported)
		}
		inputs += in
		memory += p.memory(method, properties)
	}
	if memory > maxDictionary+smallDictionaries {
		p.fail(errTooLarge)
	}
	if inputs > maxInputs {
		p.fail(errUnsupported)
	}
	if inputs < outputs {
		p.fail(errInvalid)
	}
	if p.err != nil {
		return 0, 0
	}
	for range 2 * (outputs - 1) {
		p.number() // an output is the input of another coder
	}
	packed = inputs - (outputs - 1)
	if packed > 1 {
		for range packed {
			p.number()
		}
	}
	return outputs, packed
}

// memory is what a coder allocates by its properties. It fails for a coder
// above the limit, for encryption and for properties that the module would
// read in another way than this does.
func (p *parser) memory(method, properties []byte) uint64 {
	n, length := uint64(1<<20), 0
	switch string(method) {
	case "\x03\x01\x01": // LZMA
		if length = 5; len(properties) == length {
			// The module never takes less than 8 MiB.
			n = max(uint64(binary.LittleEndian.Uint32(properties[1:])), 8<<20)
		}
	case "\x21": // LZMA2
		if length = 1; len(properties) == length {
			if properties[0] > 40 {
				p.fail(errInvalid)
				return 0
			}
			n = (2 | uint64(properties[0]&1)) << (properties[0]/2 + 11)
		}
	case "\x03\x04\x01": // PPMd
		if length = 5; len(properties) == length {
			n = uint64(binary.LittleEndian.Uint32(properties[1:]))
		}
	case "\x04\xf7\x11\x01": // zstd; the window is in the stream (zstdReader)
		return maxZstdWindow
	case "\x06\xf1\x07\x01": // AES
		p.fail(errEncrypted)
		return 0
	default:
		return n
	}
	if len(properties) != length {
		p.fail(errInvalid)
		return 0
	}
	if n > maxDictionary {
		p.fail(errTooLarge)
		return 0
	}
	return n
}

// subStreams reads how many files each folder has and what else is said about
// them. It returns the number of all.
func (p *parser) subStreams(folders uint64) (files uint64) {
	id := p.byte()
	files = folders
	sizes := uint64(0) // the last file of a folder gets the rest
	if id == idNumUnpackStream {
		files = 0
		for range folders {
			n := p.number()
			if n > maxEntries || files+n > maxEntries {
				p.fail(errEntries)
				return 0
			}
			files += n
			sizes += max(n, 1) - 1
		}
		id = p.byte()
	}
	if id == idSize {
		for range sizes {
			p.number()
		}
		id = p.byte()
	}
	if id == idCRC {
		p.digests(files)
		id = p.byte()
	}
	p.expect(id, idEnd)
	return files
}

// The limits of a zstd stream in a 7z archive, as for tar.zst (D59).
const (
	maxZstdWindow = 128 << 20
	maxZstdMemory = 256 << 20
)

// The module's own zstd reader has no limits and one decoder per processor.
func init() {
	sevenzip.RegisterDecompressor([]byte{0x04, 0xf7, 0x11, 0x01}, zstdReader)
}

func zstdReader(_ []byte, _ uint64, in []io.ReadCloser) (io.ReadCloser, error) {
	if len(in) != 1 {
		return nil, errInvalid
	}
	r, err := zstd.NewReader(in[0], zstd.WithDecoderMaxWindow(maxZstdWindow), zstd.WithDecoderMaxMemory(maxZstdMemory),
		zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
	if err != nil {
		return nil, err
	}
	return r.IOReadCloser(), nil
}
