//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"path"
	"strconv"
	"strings"
)

// ErrNameExhausted matches a copy that found no free name among its
// MaxCopyNames candidates (SPEC-0014 D10; name_exhausted, 409).
var ErrNameExhausted = errors.New("no free copy name")

// MaxCopyNames bounds the names CopyFile tries: "<name> copy<.ext>", then
// "<name> copy 2<.ext>" up to "<name> copy 50<.ext>" (D10).
const MaxCopyNames = 50

// CopyName returns the n-th copy name (1 ≤ n ≤ MaxCopyNames) of the base
// name base: "<name> copy<.ext>" for n = 1, else "<name> copy <n><.ext>".
// The extension is the last dot suffix, with a preceding ".tar" kept
// ("a.tar.gz" → "a copy.tar.gz"); a name whose only dot is its first byte
// (".env") has none.
func CopyName(base string, n int) string {
	stem, ext := base, ""
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		stem, ext = base[:i], base[i:]
		if s, ok := strings.CutSuffix(stem, ".tar"); ok && s != "" {
			stem, ext = s, ".tar"+ext
		}
	}
	if n <= 1 {
		return stem + " copy" + ext
	}
	return stem + " copy " + strconv.Itoa(n) + ext
}

// CopyFile copies the regular file name next to itself under the first free
// CopyName (D10) and returns the copy's path and entry. The source is opened
// like Open (no link followed, a directory or special file is
// ErrNotRegular, a multiply linked file ErrHardlinkRefused); the copy is
// written like Create (space reserved before any byte, temporary file,
// fsync, no-replace rename; S-06, SPEC-0003 D-FS-04) with the source's
// permission bits and exactly the source's size at open (a file that grows
// meanwhile is copied up to that size). Source and every candidate target
// go through the denylist (ErrDenied). No free name among MaxCopyNames is
// ErrNameExhausted; a candidate beyond the path limits ends the search with
// that error.
func (r *Root) CopyFile(ctx context.Context, name string) (string, Entry, error) {
	if err := validate(name, false, r.cfg.Limits); err != nil {
		return "", Entry{}, failure("copy", name, err)
	}
	info, err := r.Lstat(ctx, name)
	if err != nil {
		return "", Entry{}, failure("copy", name, err)
	}
	src, err := r.Open(ctx, name, max(info.Size, r.QuotaBytes(), 1))
	if err != nil {
		return "", Entry{}, failure("copy", name, err)
	}
	defer func() { _ = src.Close() }()
	opened := src.Stat()
	dir, base := path.Dir(name), path.Base(name)
	for n := 1; n <= MaxCopyNames; n++ {
		target := CopyName(base, n)
		if dir != "." {
			target = dir + "/" + target
		}
		if err = validate(target, false, r.cfg.Limits); err != nil {
			return "", Entry{}, failure("copy", name, err)
		}
		if _, err = r.Lstat(ctx, target); err == nil {
			continue
		} else if !errors.Is(err, ErrNotFound) {
			return "", Entry{}, failure("copy", target, err)
		}
		err = r.Create(ctx, target, io.NewSectionReader(src, 0, opened.Size), opened.Size, opened.Perm())
		if errors.Is(err, ErrExists) {
			continue // raced into place since the Lstat
		}
		if err != nil {
			return "", Entry{}, failure("copy", target, err)
		}
		e, err := r.Lstat(ctx, target)
		if err != nil {
			return "", Entry{}, failure("copy", target, err)
		}
		return target, e, nil
	}
	return "", Entry{}, failure("copy", name, ErrNameExhausted)
}
