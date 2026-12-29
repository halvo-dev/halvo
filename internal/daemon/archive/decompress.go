//go:build linux || darwin

package archive

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"io"
	"path"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// Decoder bounds of SPEC-0003 D59 (S-07). Both decoders allocate by sizes the
// archive declares; a larger one is refused from the header, before anything
// is allocated (ErrInvalid). xz -9 uses the full 64 MiB.
const (
	maxXZDictionary  = 64 << 20
	maxZstdWindow    = 128 << 20
	maxDecoderMemory = 256 << 20
)

// compressedBuffer is the read-ahead of the decoders, which read single
// bytes. The ratio rule counts what was read ahead as consumed.
const compressedBuffer = 64 << 10

// decoder returns the decompressed stream of format and a function that ends
// it; compressed is the archive.
func (x *extractor) decoder(format Format, compressed io.Reader) (io.Reader, func(), error) {
	switch format {
	case FormatTarGzip:
		r, err := gzip.NewReader(bufio.NewReaderSize(compressed, compressedBuffer))
		if err != nil {
			return nil, nil, x.decodeError(err)
		}
		return r, func() {}, nil
	case FormatTarBzip2:
		return bzip2.NewReader(bufio.NewReaderSize(compressed, compressedBuffer)), func() {}, nil
	case FormatTarXz:
		blocks := newXZBlocks(compressed, maxXZBlocks)
		r, err := xz.ReaderConfig{DictCap: maxXZDictionary}.NewReader(bufio.NewReaderSize(blocks, compressedBuffer))
		if err != nil {
			return nil, nil, x.decodeError(err)
		}
		return r, func() {}, nil
	case FormatTarZstd:
		r, err := zstd.NewReader(bufio.NewReaderSize(compressed, compressedBuffer),
			zstd.WithDecoderMaxWindow(maxZstdWindow), zstd.WithDecoderMaxMemory(maxDecoderMemory),
			zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
		if err != nil {
			return nil, nil, x.decodeError(err)
		}
		return r, r.Close, nil
	}
	return nil, nil, errorf(ErrInvalid, "unsupported archive format")
}

// decodeError maps a decoder's error: the guard's and a limit's cause keep
// their identity, everything else is a corrupt, truncated or refused stream.
func (x *extractor) decodeError(err error) error {
	switch {
	case x.g.err() != nil:
		return x.g.err()
	case x.workErr != nil:
		return x.workErr
	case errors.Is(err, ErrLimit), errors.Is(err, ErrInvalid):
		return err
	}
	return errorf(ErrInvalid, "corrupt, truncated or unsupported compressed stream")
}

// compressed extracts a gzip, bzip2, xz or zstd stream: a tar when its
// content starts with a tar header, otherwise the one file src is the
// compressed form of (D59).
func (x *extractor) compressed(format Format, src string, stream io.Reader) error {
	decoded, end, err := x.decoder(format, stream)
	if err != nil {
		return err
	}
	defer end()
	var block [512]byte
	n, err := 0, error(nil)
	for n < len(block) && err == nil {
		var k int
		k, err = decoded.Read(block[n:])
		n += k
	}
	switch {
	case errors.Is(err, io.EOF):
		decoded = bytes.NewReader(block[:n])
	case err != nil:
		return x.decodeError(err)
	default:
		decoded = io.MultiReader(bytes.NewReader(block[:]), decoded)
	}
	if n < len(block) || !tarHeader(&block) {
		return x.single(src, decoded)
	}
	work := &tarWork{x: x, r: decoded}
	if err = x.tar(work); err != nil {
		return err
	}
	if format == FormatTarXz || format == FormatTarZstd {
		return x.drain(work)
	}
	return nil
}

// drain reads what follows the tar, so that the decoder reaches and checks
// the last checksums of the stream. The total and the ratio bound apply, not
// the window of one entry.
func (x *extractor) drain(work *tarWork) error {
	buf := make([]byte, 32<<10)
	for {
		x.windowStart = x.decoded - x.bytes
		n, err := work.Read(buf)
		if n > 0 {
			x.g.touch()
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return x.decodeError(err)
		}
	}
}

// tarHeader reports whether block is a tar header: a name and a valid
// checksum, which the ustar, GNU and V7 layouts share. Old writers summed
// signed bytes.
func tarHeader(block *[512]byte) bool {
	const from, to = 148, 156
	want, err := strconv.ParseInt(strings.Trim(string(block[from:to]), " \x00"), 8, 64)
	if err != nil || block[0] == 0 {
		return false
	}
	var unsigned, signed int64
	for i, c := range block {
		if i >= from && i < to {
			c = ' '
		}
		unsigned += int64(c)
		signed += int64(int8(c)) // the reinterpretation is the point
	}
	return want == unsigned || want == signed
}

// singleName is the output name of a single-file decompression (D59): the
// archive's name without its last extension when that names a compression,
// otherwise with ".out" appended. Names inside the archive are ignored (S-12).
func singleName(src string) string {
	base := path.Base(src)
	ext := path.Ext(base)
	switch strings.ToLower(ext) {
	case ".gz", ".bz2", ".xz", ".zst":
		if name := strings.TrimSuffix(base, ext); fs.ValidatePath(name) == nil {
			return name
		}
	}
	return base + ".out"
}

// single writes the whole decoded stream as one file. Its size is unknown, so
// fs reserves it in windows (S-06).
func (x *extractor) single(src string, body io.Reader) error {
	if err := x.header(); err != nil {
		return err
	}
	name, err := entryName(singleName(src), false, false)
	if err != nil {
		return err
	}
	if err = x.denied(name, false); err != nil {
		return err
	}
	r := &wholeReader{x: x, r: body}
	err = x.root.StagingCreate(x.g.ctx, x.staging, name, r, fs.SizeUnknown, x.fileMode)
	if r.err != nil {
		return r.err
	}
	if err != nil {
		return x.fsError(err)
	}
	x.progress()
	return nil
}

// wholeReader delivers a decoded stream up to its end under the total-size
// and ratio limits. err keeps the archive error that fs renders as an I/O
// error.
type wholeReader struct {
	x   *extractor
	r   io.Reader
	err error
}

func (w *wholeReader) Read(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.err = w.x.g.err(); w.err != nil {
		return 0, w.err
	}
	n, err := w.r.Read(p)
	if w.err = w.x.payload(n); w.err != nil {
		return 0, w.err
	}
	if err != nil && !errors.Is(err, io.EOF) {
		w.err = w.x.decodeError(err)
		return 0, w.err
	}
	w.x.progress() // there is no other entry that would report it
	return n, err
}
