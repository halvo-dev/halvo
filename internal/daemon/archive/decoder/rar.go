//go:build linux || darwin

package decoder

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"math"

	"github.com/nwaples/rardecode/v2"
)

// rar decodes a rar 4 or rar 5 archive. The entries are in the order of the
// archive, and each is read to its end, where its checksum is compared.
func rar(r *io.SectionReader, out *output) error {
	if rarVolume(r) {
		return errMultiVolume
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return errInvalid
	}
	a, err := rardecode.NewReader(r, rardecode.MaxDictionarySize(int64(maxDictionary&math.MaxInt64)))
	if err != nil {
		return rarError(err)
	}
	for {
		h, err := a.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return rarError(err)
		}
		if h.Encrypted || h.HeaderEncrypted {
			return errEncrypted
		}
		if h.UnKnownSize {
			return errUnsupported // a tar entry says its size before its content
		}
		size, body := h.UnPackedSize, io.Reader(a)
		switch {
		case h.LinkType != rardecode.LinkTypeNone:
			size, body = 0, nil // the size is that of the target
		case h.IsDir:
			size = 0
		}
		if err = out.entry(h.Name, rarMode(h), size, body); err != nil {
			return rarError(err)
		}
	}
}

// rarMode is the type and the permission bits of an entry. A hard link and a
// reference to an equal file have no content of their own; both are links.
func rarMode(h *rardecode.FileHeader) iofs.FileMode {
	mode := h.Mode()
	switch {
	case h.LinkType != rardecode.LinkTypeNone:
		return mode.Perm() | iofs.ModeSymlink
	case h.HostOS != rardecode.HostOSUnix:
		return mode
	}
	switch h.Attributes & 0xf000 {
	case 0, 0x4000, 0x8000, 0xa000: // unknown, directory, file, symlink
		return mode
	}
	return mode.Perm() | iofs.ModeIrregular
}

func rarError(err error) error {
	switch {
	case errors.Is(err, rardecode.ErrArchiveEncrypted), errors.Is(err, rardecode.ErrArchivedFileEncrypted), errors.Is(err, rardecode.ErrBadPassword):
		return errEncrypted
	case errors.Is(err, rardecode.ErrMultiVolume), errors.Is(err, rardecode.ErrBadVolumeNumber), errors.Is(err, rardecode.ErrUnexpectedArcEnd):
		return errMultiVolume
	case errors.Is(err, rardecode.ErrDictionaryTooLarge):
		return errTooLarge
	case errors.Is(err, rardecode.ErrUnknownVersion), errors.Is(err, rardecode.ErrUnsupportedDecoder), errors.Is(err, rardecode.ErrUnknownDecoder), errors.Is(err, rardecode.ErrMultipleDecoders):
		return errUnsupported
	case errors.Is(err, errInvalid):
		return err
	}
	return fmt.Errorf("%w: %w", errInvalid, err)
}

// rarVolume reports whether the first header says that the archive is one of
// several volumes. The module reads a volume that ends behind a file to its
// end as if it were the whole archive.
func rarVolume(r io.Reader) bool {
	b := bufio.NewReader(r)
	head, _ := b.Peek(12)
	if len(head) < 12 {
		return false
	}
	const volume = 1
	if head[6] == 0 { // rar 4: signature, CRC, type, flags
		const mainHeader = 0x73
		return head[9] == mainHeader && binary.LittleEndian.Uint16(head[10:])&volume != 0
	}
	// rar 5: signature, CRC, then numbers: size, type, flags, the sizes of
	// the extra and of the data area if the flags say so, archive flags.
	_, _ = b.Discard(12)
	number := func() uint64 {
		v, _ := binary.ReadUvarint(b)
		return v
	}
	const mainHeader, hasExtra, hasData = 1, 1, 2
	_ = number()
	if number() != mainHeader {
		return false // the headers are encrypted
	}
	flags := number()
	for _, area := range []uint64{hasExtra, hasData} {
		if flags&area != 0 {
			_ = number()
		}
	}
	return number()&volume != 0
}
