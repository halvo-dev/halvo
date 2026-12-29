//go:build linux || darwin

package archive

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// RestoreLimits are restore-only budgets. RootPrefix is an optional literal
// archive prefix to remove ("data" for restic dump <snapshot> /data). No path
// is cleaned: a member outside that prefix, an absolute name or traversal is
// refused. With an empty prefix, the input is already relative to the root
// (for example restic dump <snapshot>:/data /).
type RestoreLimits struct {
	fs.RestoreLimits
	RootPrefix string
	// AbortAbsoluteSymlinks selects fail-fast policy. By default symlinks that
	// leave the root, absolute or relative, and those with a malformed target
	// are omitted and counted in Result.Skipped and
	// Result.SkippedAbsoluteSymlinks, wherever the links they lead through are
	// in the archive; every other unsafe entry still aborts the restore.
	AbortAbsoluteSymlinks bool
}

// ExtractStream reads one tar stream and writes exclusively through the trusted
// restore-staging API. It never publishes or removes the staging tree; callers
// verify it and journal the publishing phase first. Header ownership and all
// xattrs/ACLs are ignored; fs maps the owner and masks modes to permission bits.
func ExtractStream(ctx context.Context, staging *fs.RestoreStaging, src io.Reader, lim RestoreLimits, report func(Progress)) (Result, error) {
	if staging == nil || src == nil {
		return Result{}, fs.ErrInvalidArgument
	}
	l, err := fs.NormalizeRestoreLimits(lim.RestoreLimits, 0)
	if err != nil {
		return Result{}, err
	}
	if lim.RootPrefix != "" {
		// Prefixes are trusted caller configuration, still validated without
		// widening the archive path policy or accepting cleaned spellings.
		if fs.ValidatePath(lim.RootPrefix) != nil {
			return Result{}, fs.ErrInvalidArgument
		}
	}
	g, stop := newGuard(ctx, Limits{MaxDuration: l.MaxDuration, IdleTimeout: l.IdleTimeout})
	defer stop()
	return extractRestore(g, staging, &restoreInput{g: g, src: src}, lim, l, l.MaxTotalBytes, nil, report)
}

// extractRestore is ExtractStream's loop over raw under g. maxBytes bounds
// the regular-file payload (l.MaxTotalBytes, or less for a transfer's
// claimed size). headers, if set, receives the number of entries after each
// header. It returns at the tar end marker without reading beyond it. File
// and directory modification times are kept (SPEC-0011 D44).
func extractRestore(g *guard, staging *fs.RestoreStaging, raw io.Reader, lim RestoreLimits, l fs.RestoreLimits, maxBytes int64, headers func(int), report func(Progress)) (Result, error) {
	var err error
	tr := tar.NewReader(raw)
	result := Result{}
	last := time.Now()
	skip := func(name string) {
		result.Skipped++
		result.SkippedAbsoluteSymlinks++
		if len(result.SkippedAbsoluteSymlinkNames) < 16 {
			result.SkippedAbsoluteSymlinkNames = append(result.SkippedAbsoluteSymlinkNames, restoreSampleName(name))
		}
	}
	progress := func(force bool) {
		if report != nil && (force || time.Since(last) >= time.Second) {
			last = time.Now()
			report(Progress{Entries: result.Entries, ProcessedBytes: result.Bytes, TotalBytes: -1, SkippedAbsoluteSymlinks: result.SkippedAbsoluteSymlinks, SkippedAbsoluteSymlinkNames: append([]string(nil), result.SkippedAbsoluteSymlinkNames...)})
		}
	}
	for {
		if err = g.err(); err != nil {
			return result, err
		}
		h, e := tr.Next()
		if errors.Is(e, io.EOF) {
			omitted, e := staging.OmitLeavingSymlinks(g.ctx, g.touch)
			if e != nil {
				if err = g.err(); err != nil {
					return result, err
				}
				return result, e
			}
			for _, name := range omitted {
				skip(name)
			}
			progress(true)
			return result, nil
		}
		if e != nil {
			if err = g.err(); err != nil {
				return result, err
			}
			return result, errorf(ErrInvalid, "invalid restore tar stream")
		}
		result.Entries++
		if headers != nil {
			headers(result.Entries)
		}
		if int64(result.Entries) > l.MaxEntries {
			return result, ErrLimit
		}
		if sparse(h) {
			return result, errorf(ErrInvalid, "sparse restore tar entry")
		}
		name, e := restoreMember(h.Name, h.Typeflag == tar.TypeDir, lim.RootPrefix, l)
		if e != nil {
			return result, e
		}
		if name == "" { // only the exact prefix directory is a wrapper
			if h.Typeflag != tar.TypeDir || h.Size != 0 {
				return result, ErrUnsafeEntry
			}
			g.touch()
			continue
		}
		if h.Size < 0 || (h.Typeflag != tar.TypeReg && h.Typeflag != 0 && h.Size != 0) {
			return result, ErrInvalid
		}
		switch h.Typeflag {
		case tar.TypeDir:
			e = staging.MkdirTime(g.ctx, name, iofs.FileMode(h.Mode&0777), h.ModTime)
		case tar.TypeReg, 0: // NUL is the legacy regular-file header flag.
			if h.Size > maxBytes-result.Bytes {
				return result, ErrLimit
			}
			body := &restoreBody{r: tr, g: g, remaining: h.Size, onBytes: func(n int) { result.Bytes += int64(n); progress(false) }}
			e = staging.CreateFileTime(g.ctx, name, body, h.Size, iofs.FileMode(h.Mode&0777), h.ModTime)
			if e == nil && body.remaining != 0 {
				e = ErrInvalid
			}
		case tar.TypeSymlink:
			if len(h.Linkname) > l.MaxLinkBytes {
				return result, ErrLimit
			}
			switch {
			case lim.AbortAbsoluteSymlinks:
				e = staging.Symlink(g.ctx, h.Linkname, name)
			case strings.HasPrefix(h.Linkname, "/"):
				if e = staging.SkipAbsoluteSymlink(g.ctx, name); e == nil {
					skip(name)
				}
			default: // one that leaves is counted at the end, when every link is known
				var skipped bool
				if skipped, e = staging.SymlinkOmittable(g.ctx, h.Linkname, name); skipped {
					skip(name)
				}
			}
		case tar.TypeLink:
			var target string
			target, e = restoreMember(h.Linkname, false, lim.RootPrefix, l)
			if e == nil {
				e = staging.Link(g.ctx, target, name)
			}
		default:
			return result, errorf(ErrUnsafeEntry, "unsupported restore entry type")
		}
		if e != nil {
			if err = g.err(); err != nil {
				return result, err
			}
			switch {
			case errors.Is(e, fs.ErrInvalidPath), errors.Is(e, fs.ErrOutsideRoot), errors.Is(e, fs.ErrSymlinkRefused), errors.Is(e, fs.ErrHardlinkRefused), errors.Is(e, fs.ErrIdentityUnproven):
				return result, ErrUnsafeEntry
			case errors.Is(e, fs.ErrLimitExceeded):
				return result, ErrLimit
			case errors.Is(e, fs.ErrExists):
				return result, ErrInvalid
			default:
				return result, e
			}
		}
		g.touch()
		progress(false)
	}
}

func restoreSampleName(name string) string {
	var out strings.Builder
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			r = '?'
		}
		if out.Len()+utf8.RuneLen(r) > 256 {
			break
		}
		out.WriteRune(r)
	}
	return out.String()
}

func restoreMember(raw string, dir bool, prefix string, lim fs.RestoreLimits) (string, error) {
	if raw == "" || !utf8.ValidString(raw) || strings.HasPrefix(raw, "/") || strings.ContainsAny(raw, "\\\x00") {
		return "", ErrUnsafeEntry
	}
	if dir {
		raw = strings.TrimSuffix(raw, "/")
	}
	for _, p := range strings.Split(raw, "/") {
		if p == "" || p == "." || p == ".." {
			return "", ErrUnsafeEntry
		}
	}
	if prefix != "" {
		if raw == prefix && dir {
			return "", nil
		}
		if !strings.HasPrefix(raw, prefix+"/") {
			return "", ErrUnsafeEntry
		}
		raw = strings.TrimPrefix(raw, prefix+"/")
	}
	if len(raw) > lim.MaxPathBytes || strings.Count(raw, "/")+1 > lim.MaxDepth {
		return "", ErrLimit
	}
	for _, p := range strings.Split(raw, "/") {
		if len(p) > lim.MaxNameBytes {
			return "", ErrLimit
		}
	}
	return raw, nil
}

type restoreInput struct {
	g   *guard
	src io.Reader
}

func (r *restoreInput) Read(p []byte) (int, error) {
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
	if n > 0 {
		r.g.touch()
	}
	return n, err
}

type restoreBody struct {
	r         io.Reader
	g         *guard
	remaining int64
	onBytes   func(int)
}

func (r *restoreBody) Read(p []byte) (int, error) {
	if err := r.g.err(); err != nil {
		return 0, err
	}
	if r.remaining == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.r.Read(p)
	if n > 0 {
		r.remaining -= int64(n)
		r.onBytes(n)
		r.g.touch()
	}
	if errors.Is(err, io.EOF) && r.remaining > 0 {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}
