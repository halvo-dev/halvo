//go:build linux || darwin

package archive

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// The transfer stream (SPEC-0011 D4, D5) is one gzip member (level 1) that
// holds a POSIX tar of the server tree followed by a fixed 64-byte trailer:
//
//	gzip( tar entries ‖ tar end marker (1024 zero bytes) ‖ trailer )
//
// The trailer is big-endian:
//
//	[0:8]   magic "HALVOTRS"
//	[8]     version 1
//	[9:16]  reserved, zero
//	[16:24] entries: the number of tar headers (tar.Reader.Next results)
//	[24:32] tar bytes: the length of the uncompressed tar incl. the end marker
//	[32:64] SHA-256 of exactly those tar bytes
//
// Nothing may follow the trailer inside the member, and nothing may follow
// the member. The gzip CRC covers the trailer; the SHA-256 lets the receiver
// prove that the tar it extracted is the tar the source produced (only the
// receiver can say the data arrived intact, D5). It is an integrity check,
// not an authentication: the source is authenticated by the data-path token
// and the pinned TLS peer (D28, D40).

// StreamTrailerSize is the size of the transfer stream trailer.
const StreamTrailerSize = 64

var streamTrailerMagic = [8]byte{'H', 'A', 'L', 'V', 'O', 'T', 'R', 'S'}

const streamTrailerVersion = 1

// ErrStreamMismatch matches a transfer stream whose tar does not match its
// trailer (entry count, length or SHA-256; transfer_verification_failed).
var ErrStreamMismatch = errors.New("transfer stream does not match its trailer")

// StreamTrailer is the trailer of a transfer stream.
type StreamTrailer struct {
	Entries  int64
	TarBytes int64
	SHA256   [sha256.Size]byte
}

// MarshalBinary encodes the trailer; it fails for values parseStreamTrailer
// would refuse.
func (t StreamTrailer) MarshalBinary() ([]byte, error) {
	if !t.valid() {
		return nil, errorf(ErrInvalid, "invalid stream trailer")
	}
	b := make([]byte, StreamTrailerSize)
	copy(b, streamTrailerMagic[:])
	b[8] = streamTrailerVersion
	binary.BigEndian.PutUint64(b[16:], uint64(t.Entries))  //nolint:gosec // non-negative, checked by valid
	binary.BigEndian.PutUint64(b[24:], uint64(t.TarBytes)) //nolint:gosec // non-negative, checked by valid
	copy(b[32:], t.SHA256[:])
	return b, nil
}

// valid: non-negative counts and a tar length that is a whole number of
// 512-byte blocks including the 1024-byte end marker.
func (t StreamTrailer) valid() bool {
	return t.Entries >= 0 && t.TarBytes >= 1024 && t.TarBytes%512 == 0
}

// parseStreamTrailer decodes exactly StreamTrailerSize bytes (S-07: fixed
// size, no allocation beyond the result).
func parseStreamTrailer(b []byte) (StreamTrailer, error) {
	if len(b) != StreamTrailerSize {
		return StreamTrailer{}, errorf(ErrInvalid, "stream trailer has %d bytes", len(b))
	}
	if !bytes.Equal(b[:8], streamTrailerMagic[:]) || b[8] != streamTrailerVersion {
		return StreamTrailer{}, errorf(ErrInvalid, "unknown stream trailer")
	}
	for _, c := range b[9:16] {
		if c != 0 {
			return StreamTrailer{}, errorf(ErrInvalid, "reserved stream trailer bytes set")
		}
	}
	entries, tarBytes := binary.BigEndian.Uint64(b[16:]), binary.BigEndian.Uint64(b[24:])
	if entries > math.MaxInt64 || tarBytes > math.MaxInt64 {
		return StreamTrailer{}, errorf(ErrInvalid, "stream trailer value out of range")
	}
	t := StreamTrailer{Entries: int64(entries), TarBytes: int64(tarBytes)}
	copy(t.SHA256[:], b[32:])
	if !t.valid() {
		return StreamTrailer{}, errorf(ErrInvalid, "stream trailer value out of range")
	}
	return t, nil
}

// readStreamTrailer reads the trailer from r and requires r to end right
// after it (a gzip reader verifies its CRC and size at that end).
func readStreamTrailer(r io.Reader) (StreamTrailer, error) {
	var b [StreamTrailerSize]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return StreamTrailer{}, errorf(ErrInvalid, "transfer stream ends before its trailer")
		}
		return StreamTrailer{}, err
	}
	t, err := parseStreamTrailer(b[:])
	if err != nil {
		return StreamTrailer{}, err
	}
	var probe [1]byte
	for range 8 { // a reader may return (0, nil); bounded retries
		n, err := r.Read(probe[:])
		switch {
		case n > 0:
			return StreamTrailer{}, errorf(ErrInvalid, "data after the stream trailer")
		case errors.Is(err, io.EOF):
			return t, nil
		case err != nil:
			return StreamTrailer{}, err
		}
	}
	return StreamTrailer{}, errorf(ErrInvalid, "transfer stream does not end after its trailer")
}

// StreamResult is the outcome of StreamTree: the walk's counters (skipped
// special files, symlinks and unrepresentable names included) and the
// trailer that was sent.
type StreamResult struct {
	fs.WalkStats
	Trailer StreamTrailer
}

// StreamTree writes the transfer stream of the whole root to w (SPEC-0011
// D4): a tar produced by fs.Root.WalkTree (no link followed, special files
// skipped and counted, multiply-linked files as one regular entry plus hard
// link entries, sparse files as plain regular entries), gzip level 1, and
// the trailer. lim bounds the walk (fs.WalkTree; pass the measured
// fs.WalkStats.Bytes as MaxTotalBytes, so a tree that grew since the
// measurement fails), its MaxDuration and IdleTimeout bound the stream. A
// file that changes while it streams fails with fs.ErrBusy. w must enforce
// its own transport deadline: a blocked Write cannot be interrupted. On an
// error the stream is incomplete (no trailer) and the receiver refuses it.
func StreamTree(ctx context.Context, root *fs.Root, w io.Writer, lim fs.RestoreLimits, report func(Progress)) (StreamResult, error) {
	if root == nil || w == nil {
		return StreamResult{}, fs.ErrInvalidArgument
	}
	l, err := fs.NormalizeRestoreLimits(lim, root.QuotaBytes())
	if err != nil {
		return StreamResult{}, err
	}
	g, stop := newGuard(ctx, Limits{MaxDuration: l.MaxDuration, IdleTimeout: l.IdleTimeout})
	defer stop()
	out := &guardWriter{g: g, w: w}
	gz, err := gzip.NewWriterLevel(out, gzip.BestSpeed)
	if err != nil {
		return StreamResult{}, err
	}
	sum := sha256.New()
	tarOut := &countWriter{w: io.MultiWriter(sum, gz)}
	tw := tar.NewWriter(tarOut)
	var written, payload int64
	last := time.Now()
	progress := func(force bool) {
		if report != nil && (force || time.Since(last) >= time.Second) {
			last = time.Now()
			report(Progress{Entries: int(written), ProcessedBytes: payload, TotalBytes: -1})
		}
	}
	buf := make([]byte, 256<<10)
	stats, err := root.WalkTree(g.ctx, lim, func(e fs.TreeEntry, content io.Reader) error {
		hdr := &tar.Header{Name: e.Name, Mode: int64(e.Perm), ModTime: e.ModTime.Truncate(time.Second), Format: tar.FormatPAX}
		switch e.Kind {
		case fs.TreeDir:
			hdr.Typeflag, hdr.Name = tar.TypeDir, e.Name+"/"
		case fs.TreeFile:
			hdr.Typeflag, hdr.Size = tar.TypeReg, e.Size
		case fs.TreeSymlink:
			hdr.Typeflag, hdr.Linkname = tar.TypeSymlink, e.Target
		case fs.TreeHardlink:
			hdr.Typeflag, hdr.Linkname = tar.TypeLink, e.Target
		default:
			return errorf(ErrInvalid, "unknown tree entry kind")
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return streamWriteError(err)
		}
		if e.Kind == fs.TreeFile {
			n, err := copyContent(g, tw, content, buf, &payload)
			if err != nil {
				return err
			}
			if n != e.Size {
				return errorf(ErrInvalid, "a file changed size during the stream")
			}
		}
		written++
		g.touch()
		progress(false)
		return nil
	})
	if err != nil {
		if gerr := g.err(); gerr != nil {
			return StreamResult{WalkStats: stats}, gerr
		}
		if errors.Is(err, fs.ErrLimitExceeded) {
			return StreamResult{WalkStats: stats}, fmt.Errorf("%w: %w", ErrLimit, err)
		}
		return StreamResult{WalkStats: stats}, err
	}
	if stats.Entries != written {
		return StreamResult{WalkStats: stats}, errorf(ErrInvalid, "walk and stream disagree on the entry count")
	}
	if err = tw.Close(); err != nil {
		return StreamResult{WalkStats: stats}, streamWriteError(err)
	}
	t := StreamTrailer{Entries: written, TarBytes: tarOut.n}
	sum.Sum(t.SHA256[:0])
	b, err := t.MarshalBinary()
	if err != nil {
		return StreamResult{WalkStats: stats}, err
	}
	if _, err = gz.Write(b); err != nil {
		return StreamResult{WalkStats: stats}, streamWriteError(err)
	}
	if err = gz.Close(); err != nil {
		return StreamResult{WalkStats: stats}, streamWriteError(err)
	}
	if gerr := g.err(); gerr != nil {
		return StreamResult{WalkStats: stats}, gerr
	}
	progress(true)
	return StreamResult{WalkStats: stats, Trailer: t}, nil
}

// copyContent copies one file's content into the tar writer under the guard.
func copyContent(g *guard, tw *tar.Writer, content io.Reader, buf []byte, payload *int64) (int64, error) {
	if content == nil {
		return 0, errorf(ErrInvalid, "file entry without content")
	}
	var n int64
	for {
		if err := g.err(); err != nil {
			return n, err
		}
		m, rerr := content.Read(buf)
		if m > 0 {
			if _, werr := tw.Write(buf[:m]); werr != nil {
				return n, streamWriteError(werr)
			}
			n += int64(m)
			*payload += int64(m)
			g.touch()
		}
		if errors.Is(rerr, io.EOF) {
			return n, nil
		}
		if rerr != nil {
			return n, rerr
		}
	}
}

// streamWriteError keeps the transport's error identity (the caller maps a
// failed attempt) and marks tar encoding errors as ErrInvalid.
func streamWriteError(err error) error {
	if errors.Is(err, tar.ErrWriteTooLong) || errors.Is(err, tar.ErrFieldTooLong) || errors.Is(err, tar.ErrHeader) {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return err
}

// guardWriter fails writes once the guard ended and records progress.
type guardWriter struct {
	g *guard
	w io.Writer
}

func (w *guardWriter) Write(p []byte) (int, error) {
	if err := w.g.err(); err != nil {
		return 0, err
	}
	n, err := w.w.Write(p)
	if n > 0 {
		w.g.touch()
	}
	return n, err
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// TransferLimits bound ExtractTransferStream. The restore limits apply as
// for ExtractStream (the staging admits every byte against the server's
// quota and the ledger, S-06); ClaimedBytes is the payload size the stream
// header claims (D30, the source's fs.WalkStats.Bytes), and extraction
// fails with ErrLimit beyond min(ClaimedBytes, MaxTotalBytes).
type TransferLimits struct {
	fs.RestoreLimits
	ClaimedBytes int64
}

// TransferResult is the outcome of ExtractTransferStream.
type TransferResult struct {
	Result
	Trailer StreamTrailer
}

// discardTimeout bounds the staging discard after a failed transfer stream.
var discardTimeout = 10 * time.Minute

// streamHeaderAllowance bounds the tar bytes per entry that are not file
// payload (SPEC-0011 D44, at most 64 KiB): the header block, a PAX header
// with path and link records of up to 4096 bytes each, and the data padding
// need about 10 KiB; nothing else may arrive between two entries.
const streamHeaderAllowance = 16 << 10

// ExtractTransferStream receives a transfer stream (SPEC-0011 D5): it
// decompresses src, extracts the tar into staging exclusively through the
// trusted restore-staging API (the ExtractStream rules: no path leaves the
// staging root, links are created only as checked by fs, absolute symlinks
// abort because a conforming source never sends them), computes the
// SHA-256 of the tar while extracting and compares entry count, length and
// digest with the trailer. Truncated, corrupt or trailing data is ErrInvalid,
// a trailer mismatch ErrStreamMismatch, a limit ErrLimit (or the fs quota
// and space errors). It never verifies or publishes the staging tree; the
// caller runs fs.Root.VerifyTree next. On every failure the staging tree is
// discarded (RestoreStaging.Discard) before returning; a failed discard is
// joined to the error and the caller's journal must retry
// fs.Root.DiscardRestoreStaging. A panic skips that discard; the journal's
// DiscardRestoreStaging covers it as well. Invalid arguments and limits
// return before any effect and leave the staging tree to the caller.
//
// The decompressed tar is bounded absolutely (D44): at most the claimed
// payload plus streamHeaderAllowance per entry seen so far (and one more for
// the next header) plus the 1024-byte end marker. A stream of metadata-only
// headers (PAX or GNU long-name records produce no entry) therefore ends
// with ErrLimit after at most one allowance, whatever its compression ratio.
// File and directory modes and modification times are kept.
func ExtractTransferStream(ctx context.Context, staging *fs.RestoreStaging, src io.Reader, lim TransferLimits, report func(Progress)) (res TransferResult, err error) {
	if staging == nil || src == nil || lim.ClaimedBytes < 0 {
		return res, fs.ErrInvalidArgument
	}
	l, err := fs.NormalizeRestoreLimits(lim.RestoreLimits, 0)
	if err != nil {
		return res, err
	}
	defer func() {
		if err == nil {
			return
		}
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), discardTimeout)
		defer cancel()
		if derr := staging.Discard(dctx); derr != nil {
			err = errors.Join(err, derr)
		}
	}()
	g, stop := newGuard(ctx, Limits{MaxDuration: l.MaxDuration, IdleTimeout: l.IdleTimeout})
	defer stop()
	in := &transferInput{g: g, src: src}
	compressed := bufio.NewReaderSize(in, 64<<10) // an io.ByteReader: gzip reads no further than its member
	plain := &plainReader{}
	hashed := &hashingReader{}
	cause := func(err error) error {
		if gerr := g.err(); gerr != nil {
			return gerr
		}
		if in.err != nil {
			return fmt.Errorf("%w: transfer source failed: %w", ErrInvalid, in.err)
		}
		if hashed.limited {
			return errorf(ErrLimit, "tar headers beyond the per-entry allowance")
		}
		if plain.err != nil {
			return errorf(ErrInvalid, "corrupt or truncated transfer stream")
		}
		return err
	}
	zr, err := gzip.NewReader(compressed)
	if err != nil {
		return res, cause(errorf(ErrInvalid, "transfer stream is not gzip"))
	}
	zr.Multistream(false)
	plain.r = zr
	payload := min(l.MaxTotalBytes, lim.ClaimedBytes)
	hashed.r, hashed.h = plain, sha256.New()
	hashed.setLimit(payload, 0)
	restore := RestoreLimits{RestoreLimits: lim.RestoreLimits, AbortAbsoluteSymlinks: true}
	res.Result, err = extractRestore(g, staging, &restoreInput{g: g, src: hashed}, restore, l, payload, func(entries int) { hashed.setLimit(payload, entries) }, report)
	if err != nil {
		return res, cause(err)
	}
	t, err := readStreamTrailer(plain)
	if err != nil {
		return res, cause(err)
	}
	if err = streamEnd(compressed); err != nil {
		return res, cause(err)
	}
	res.Trailer = t
	var sum [sha256.Size]byte
	hashed.h.Sum(sum[:0])
	if t.Entries != int64(res.Entries) || t.TarBytes != hashed.n || t.SHA256 != sum {
		return res, ErrStreamMismatch
	}
	if err = g.err(); err != nil {
		return res, err
	}
	return res, nil
}

// streamEnd requires the compressed source to end after the gzip member.
func streamEnd(r io.Reader) error {
	var probe [1]byte
	for range 8 {
		n, err := r.Read(probe[:])
		switch {
		case n > 0:
			return errorf(ErrInvalid, "data after the transfer stream")
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return err
		}
	}
	return errorf(ErrInvalid, "transfer stream does not end")
}

// transferInput reads the compressed source under the guard. It records the
// source's first error but no progress: only decompressed bytes reset the
// idle timeout, so input that never yields output (empty deflate blocks)
// still expires.
type transferInput struct {
	g   *guard
	src io.Reader
	err error
}

func (r *transferInput) Read(p []byte) (int, error) {
	if err := r.g.err(); err != nil {
		return 0, err
	}
	var n int
	var err error
	if cr, ok := r.src.(fs.ContextReader); ok {
		n, err = cr.ReadContext(r.g.ctx, p)
	} else {
		n, err = r.src.Read(p)
	}
	if err != nil && !errors.Is(err, io.EOF) && r.err == nil {
		r.err = err
	}
	return n, err
}

// plainReader records the decompressor's first error other than io.EOF.
type plainReader struct {
	r   io.Reader
	err error
}

func (r *plainReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && r.err == nil {
		r.err = err
	}
	return n, err
}

// hashingReader hashes and counts exactly the bytes tar.Reader consumed and
// refuses to deliver more than limit of them.
type hashingReader struct {
	r       io.Reader
	h       hash.Hash
	n       int64
	limit   int64
	limited bool
}

// setLimit allows payload plus one header allowance per entry seen and one
// for the next header, plus the end marker (saturating, never negative).
func (r *hashingReader) setLimit(payload int64, entries int) {
	allow := (int64(entries) + 1) * streamHeaderAllowance
	r.limit = math.MaxInt64
	if payload <= math.MaxInt64-allow-1024 {
		r.limit = payload + allow + 1024
	}
}

func (r *hashingReader) Read(p []byte) (int, error) {
	if r.n >= r.limit {
		r.limited = true
		return 0, errorf(ErrLimit, "tar headers beyond the per-entry allowance")
	}
	if int64(len(p)) > r.limit-r.n {
		p = p[:r.limit-r.n]
	}
	n, err := r.r.Read(p)
	if n > 0 {
		_, _ = r.h.Write(p[:n])
		r.n += int64(n)
	}
	return n, err
}
