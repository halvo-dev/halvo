package fs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// hashChunk is the read size between two context checks of HashFile.
const hashChunk = 1 << 20

// HashFile is the migration's trusted read-only content hash (TASK-0032
// audit F09, SPEC-0004 D66): it returns the lowercase hex SHA-256 of the
// regular file name below the root, also when it has several hard links
// (CopyTree preserves in-tree hardlinks, which Open refuses for tenant
// access). It resolves name like Open (no-follow, checked descriptor, never
// a FIFO or device), reads at most maxBytes (> 0; a larger file is
// ErrLimitExceeded before any read), checks ctx before every 1 MiB chunk
// and adds no write capability. It is migration-only, never
// tenant-accessible.
func (r *Root) HashFile(ctx context.Context, name string, maxBytes int64) (string, error) {
	if maxBytes <= 0 {
		return "", failure("hash", name, ErrInvalidArgument)
	}
	// Only the resolution and open hold the root's metadata gate (and its
	// operation bound); the read runs on the checked descriptor under ctx.
	f, err := r.openLinked(ctx, name)
	if err != nil {
		return "", failure("hash", name, err)
	}
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &st); err != nil {
		return "", failure("hash", name, err)
	}
	if st.Size > maxBytes {
		return "", failure("hash", name, ErrLimitExceeded)
	}
	h := sha256.New()
	buf := make([]byte, hashChunk)
	var total int64
	for {
		if err = ctx.Err(); err != nil {
			return "", failure("hash", name, err)
		}
		n, e := f.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > maxBytes {
				return "", failure("hash", name, ErrLimitExceeded)
			}
			_, _ = h.Write(buf[:n])
		}
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return "", failure("hash", name, e)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (r *Root) openLinked(ctx context.Context, name string) (*os.File, error) {
	_, done, err := r.enter(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if err = validate(name, false, r.cfg.Limits); err != nil {
		return nil, err
	}
	return checkedOpenAtWith(int(r.dir.Fd()), name, checkLinkedRegular)
}

// checkLinkedRegular allows a regular file with any link count; symlinks
// and every other type stay refused.
func checkLinkedRegular(st unix.Stat_t) error {
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFLNK:
		return ErrSymlinkRefused
	case unix.S_IFREG:
		return nil
	}
	return ErrNotRegular
}
