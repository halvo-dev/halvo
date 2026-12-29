//go:build linux || darwin

package sftp

import (
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"path"
	"time"

	"github.com/pkg/sftp"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/daemon/fs"
)

// statusError carries a fixed client message and an SFTP status code
// (pkg/sftp sends err.Error() and takes the code from the wrapped fxerr).
type statusError struct {
	code error
	msg  string
}

func (e *statusError) Error() string { return e.msg }
func (e *statusError) Unwrap() error { return e.code }

func failure(msg string) error { return &statusError{code: sftp.ErrSSHFxFailure, msg: msg} }

var (
	errPermission  = &statusError{code: sftp.ErrSSHFxPermissionDenied, msg: "permission denied"}
	errNoSuchFile  = &statusError{code: sftp.ErrSSHFxNoSuchFile, msg: "no such file"}
	errUnsupported = &statusError{code: sftp.ErrSSHFxOpUnsupported, msg: "operation unsupported"}
	errDenied      = &statusError{code: sftp.ErrSSHFxPermissionDenied, msg: "path denied by the file denylist"}
	errBeingWriten = failure("file is being written")
	errCopying     = failure("another file of this server is being copied, try again later")
	errReplaced    = failure("the file was replaced by another one during the upload")
	errExists      = failure("file exists")
	errTooMany     = failure("too many open handles")
	// SSH_FX_QUOTA_EXCEEDED (15) of draft-ietf-secsh-filexfer-13; clients
	// that do not know the number take it as a failure (OpenSSH prints
	// "Unknown status"). pkg/sftp has no constant for it. The free-space reserve of the node is no quota of
	// the server and stays a plain failure.
	errQuota = &statusError{code: sftp.ErrSSHFxFailure + 11, msg: "quota exceeded"}
)

// fsStatus maps an fs error to a fixed status (§ 5.7): no host path, fs
// internal or reader error ever reaches the client.
func fsStatus(err error) error {
	var st *statusError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &st):
		return st
	case errors.Is(err, fs.ErrDenied):
		return errDenied // SPEC-0014 D15
	case errors.Is(err, fs.ErrNotFound), errors.Is(err, fs.ErrOutsideRoot), errors.Is(err, fs.ErrInvalidPath):
		return errNoSuchFile
	case errors.Is(err, fs.ErrUsageUnknown):
		return failure("disk usage unknown")
	case errors.Is(err, fs.ErrBusy):
		return failure("server_busy") // SPEC-0004 D61, D76: repair-gate wait expired.
	case errors.Is(err, fs.ErrQuotaExceeded):
		return errQuota
	case errors.Is(err, fs.ErrNoSpace):
		return failure("disk reserve exceeded")
	case errors.Is(err, fs.ErrExists):
		return errExists
	case errors.Is(err, fs.ErrSymlinkRefused):
		return failure("symlinks are not followed")
	case errors.Is(err, fs.ErrLinkTarget):
		return failure("the link target must be an existing file or directory of this server, reached without a link")
	case errors.Is(err, fs.ErrHardlinkRefused):
		return failure("multiply linked files are not supported")
	case errors.Is(err, fs.ErrNotRegular):
		return failure("not a regular file or directory")
	case errors.Is(err, fs.ErrNotEmpty):
		return failure("directory not empty")
	case errors.Is(err, fs.ErrLimitExceeded):
		return failure("limit exceeded")
	case errors.Is(err, fs.ErrPermission):
		return failure("permission denied by the filesystem")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return failure("operation timed out")
	}
	return failure("operation failed")
}

// rel maps a client path (absolute, cleaned by pkg/sftp; "/" is the server
// root) to an fs path.
func rel(p string) string {
	p = path.Clean("/" + p)
	if p == "/" {
		return "."
	}
	return p[1:]
}

// handlers implements the pkg/sftp request handlers on one session.
type handlers struct{ ss *session }

func (h *handlers) root() (*fs.Root, error) {
	h.ss.mu.Lock()
	defer h.ss.mu.Unlock()
	if h.ss.closed || h.ss.root == nil {
		return nil, failure("session closed")
	}
	return h.ss.root, nil
}

func (h *handlers) need(ok bool) error {
	if !ok {
		return errPermission
	}
	return nil
}

// fileInfo renders an fs.Entry as os.FileInfo (no uid/gid, no host data).
type fileInfo struct{ e fs.Entry }

func (i fileInfo) Name() string       { return i.e.Name }
func (i fileInfo) Size() int64        { return i.e.Size }
func (i fileInfo) ModTime() time.Time { return i.e.ModTime }
func (i fileInfo) IsDir() bool        { return i.e.IsDir() }
func (i fileInfo) Sys() any           { return nil }
func (i fileInfo) Mode() iofs.FileMode {
	m := i.e.Perm()
	switch i.e.Mode & 0o170000 {
	case 0o040000:
		m |= iofs.ModeDir
	case 0o120000:
		m |= iofs.ModeSymlink
	case 0o010000:
		m |= iofs.ModeNamedPipe
	case 0o140000:
		m |= iofs.ModeSocket
	case 0o020000:
		m |= iofs.ModeDevice | iofs.ModeCharDevice
	case 0o060000:
		m |= iofs.ModeDevice
	}
	return m
}

type singleLister struct{ fi iofs.FileInfo }

func (l singleLister) ListAt(ls []iofs.FileInfo, off int64) (int, error) {
	if off > 0 || len(ls) == 0 {
		return 0, io.EOF
	}
	ls[0] = l.fi
	return 1, io.EOF
}

type directoryCursor interface {
	Next(context.Context, int) ([]fs.Entry, error)
	Close() error
}

// Page by estimated encoded bytes, preserving pkg/sftp's 100-entry batches
// whenever they fit. One lookahead entry is retained when a page fills.
type dirLister struct {
	h          *handlers
	d          directoryCursor
	ctx        context.Context
	next       int64
	closed     bool
	pending    *fs.Entry
	pendingErr error
}

func (l *dirLister) ListAt(ls []iofs.FileInfo, off int64) (int, error) {
	l.h.ss.srv.testHook("ListAt")
	if off != l.next {
		return 0, failure("directory offset out of sequence")
	}
	n, estimate := 0, 13 // NAME prefix/type/id/count
	limit := min(len(ls), 100)
	var err error
pageLoop:
	for n < limit {
		var page []fs.Entry
		if l.pending != nil {
			page = []fs.Entry{*l.pending}
			l.pending = nil
			err = l.pendingErr
			l.pendingErr = nil
		} else {
			// Fetch only as many worst-case names as fit in the remaining
			// allowance. A final single-entry probe may become lookahead;
			// no large batch can remain retained outside the response credit.
			want := min(limit-n, max(1, (maxResponseBytes-estimate)/(2*4096+256)))
			page, err = l.d.Next(l.ctx, want)
			if len(page) == 0 {
				if err == nil {
					err = io.EOF
				}
				break
			}
		}
		for _, e := range page {
			if len(e.Name) > 4096 {
				return 0, failure("directory name too long")
			}
			// Two copies of Name, fixed attributes, and ample runLs slack.
			entryBytes := 2*len(e.Name) + 256
			if estimate+entryBytes > maxResponseBytes {
				l.pending = &e
				l.pendingErr = err
				err = nil
				break pageLoop
			}
			ls[n] = fileInfo{e}
			n++
			estimate += entryBytes
		}
		if err != nil {
			break
		}
	}
	l.next += int64(n)
	l.h.ss.touch()
	if errors.Is(err, io.EOF) || (err == nil && n == 0) {
		return n, io.EOF
	}
	if err != nil {
		return n, fsStatus(err)
	}
	return n, nil
}

func (l *dirLister) Close() (err error) {
	if l.closed {
		return nil
	}
	l.closed = true
	defer l.h.ss.closeHandle()
	defer func() { err = l.d.Close() }() // runs when the hook panics too
	l.h.ss.srv.testHook("ListClose")
	return nil
}

// Filelist serves opendir ("List"), stat and fstat ("Stat"; pkg/sftp turns
// fstat into a path Stat, D46).
func (h *handlers) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	h.ss.srv.testHook("Filelist")
	if err := h.need(h.ss.currentPerms().Read); err != nil {
		return nil, err
	}
	root, err := h.root()
	if err != nil {
		return nil, err
	}
	p := rel(r.Filepath)
	switch r.Method {
	case "List":
		if !h.ss.openHandle() {
			return nil, errTooMany
		}
		// Released on every exit without a handle, a panic included.
		var d directoryCursor
		handed := false
		defer func() {
			if !handed {
				if d != nil {
					_ = d.Close()
				}
				h.ss.closeHandle()
			}
		}()
		dir, err := root.OpenDir(h.ss.ctx, p)
		if err != nil {
			return nil, fsStatus(err)
		}
		d = dir
		l := &dirLister{h: h, d: d, ctx: h.ss.ctx}
		h.ss.srv.testHook("Filelist.opened")
		handed = true
		return l, nil
	case "Stat":
		if w := h.ss.srv.writerFor(h.ss.info.ServerID, p); w != nil {
			return singleLister{w.stat(path.Base(p))}, nil
		}
		return h.lstat(root, p)
	}
	return nil, errUnsupported
}

// Lstat serves lstat with fs.Lstat (no-follow, metadata only).
func (h *handlers) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	h.ss.srv.testHook("Lstat")
	if err := h.need(h.ss.currentPerms().Read); err != nil {
		return nil, err
	}
	root, err := h.root()
	if err != nil {
		return nil, err
	}
	return h.lstat(root, rel(r.Filepath))
}

func (h *handlers) lstat(root *fs.Root, p string) (sftp.ListerAt, error) {
	e, err := root.Lstat(h.ss.ctx, p)
	if err != nil {
		return nil, fsStatus(err)
	}
	if p == "." {
		e.Name = "/"
	}
	return singleLister{fileInfo{e}}, nil
}

// Readlink returns the stored text of a link, never resolved (D56).
func (h *handlers) Readlink(p string) (string, error) {
	h.ss.srv.testHook("Readlink")
	if err := h.need(h.ss.currentPerms().Read); err != nil {
		return "", err
	}
	root, err := h.root()
	if err != nil {
		return "", err
	}
	text, err := root.Readlink(h.ss.ctx, rel(p))
	if errors.Is(err, fs.ErrInvalidArgument) {
		return "", failure("not a symbolic link")
	}
	return text, fsStatus(err)
}

// RealPath cleans the path without resolving links.
func (h *handlers) RealPath(p string) (string, error) { return path.Clean("/" + p), nil }

// reader is a read handle: positional reads on an fs.Reader.
type reader struct {
	h      *handlers
	f      *fs.Reader
	closed bool
}

func (rd *reader) ReadAt(p []byte, off int64) (int, error) {
	rd.h.ss.srv.testHook("ReadAt")
	n, err := rd.f.ReadAt(p, off)
	if n > 0 {
		rd.h.ss.touch()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return n, fsStatus(err)
	}
	return n, err
}

func (rd *reader) Close() (err error) {
	if rd.closed {
		return nil
	}
	rd.closed = true
	defer rd.h.ss.closeHandle()
	defer func() { err = fsStatus(rd.f.Close()) }() // runs when the hook panics too
	rd.h.ss.srv.testHook("ReadClose")
	return nil
}

// Fileread opens a read handle (files.read_content).
func (h *handlers) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	h.ss.srv.testHook("Fileread")
	if err := h.need(h.ss.currentPerms().ReadContent); err != nil {
		return nil, err
	}
	root, err := h.root()
	if err != nil {
		return nil, err
	}
	if !h.ss.openHandle() {
		return nil, errTooMany
	}
	// Released on every exit without a handle, a panic included.
	var f *fs.Reader
	handed := false
	defer func() {
		if !handed {
			if f != nil {
				_ = f.Close()
			}
			h.ss.closeHandle()
		}
	}()
	p := rel(r.Filepath)
	e, err := root.Lstat(h.ss.ctx, p)
	if err != nil {
		return nil, fsStatus(err)
	}
	// Files are bounded by the quota, not by fs's default read cap; a file
	// that is already larger (external writes, sparse) stays readable.
	opened, err := root.Open(h.ss.ctx, p, max(e.Size, root.QuotaBytes(), 1))
	if err != nil {
		return nil, fsStatus(err)
	}
	f = opened
	h.ss.srv.testHook("Fileread.opened")
	handed = true
	return &reader{h: h, f: f}, nil
}

// Filecmd serves setstat/fsetstat, rename, remove, rmdir, mkdir and symlink;
// hard links are unsupported (D3). Every method is a mutation: in read-only
// mode all of them are refused before the filesystem is touched (SPEC-0010
// D29), and each runs inside the read-only gate.
func (h *handlers) Filecmd(r *sftp.Request) error {
	if r.Method == "Setstat" {
		return h.setstat(r)
	}
	return h.gated(r.Method, func(root *fs.Root) error { return h.change(root, r) })
}

// gated runs one mutation inside the read-only gate.
func (h *handlers) gated(method string, f func(*fs.Root) error) error {
	release, err := h.ss.srv.admitWrite(nil)
	if err != nil {
		return err
	}
	defer release()
	h.ss.srv.testHook("Filecmd") // inside the gate: a panic must release it
	if hook := h.ss.srv.inGate; hook != nil {
		hook(method)
	}
	root, err := h.root()
	if err != nil {
		return err
	}
	return f(root)
}

// change is one mutation of the namespace, inside the read-only gate.
func (h *handlers) change(root *fs.Root, r *sftp.Request) error {
	perms := h.ss.currentPerms()
	p := rel(r.Filepath)
	srv := h.ss.srv
	switch r.Method {
	case "Rename":
		if err := h.need(perms.Update); err != nil {
			return err
		}
		t := rel(r.Target)
		if srv.writerFor(h.ss.info.ServerID, p) != nil || srv.writerFor(h.ss.info.ServerID, t) != nil {
			return errBeingWriten
		}
		return h.done(gen.ServerSftpRename, p, root.Rename(h.ss.ctx, p, t))
	case "Remove":
		if err := h.need(perms.Delete); err != nil {
			return err
		}
		if srv.writerFor(h.ss.info.ServerID, p) != nil {
			return errBeingWriten
		}
		e, err := root.Lstat(h.ss.ctx, p)
		if err != nil {
			return fsStatus(err)
		}
		if e.IsDir() {
			return failure("is a directory")
		}
		return h.done(gen.ServerSftpDelete, p, root.Remove(h.ss.ctx, p))
	case "Rmdir":
		if err := h.need(perms.Delete); err != nil {
			return err
		}
		e, err := root.Lstat(h.ss.ctx, p)
		if err != nil {
			return fsStatus(err)
		}
		if !e.IsDir() {
			return failure("not a directory")
		}
		return h.done(gen.ServerSftpDelete, p, root.Remove(h.ss.ctx, p)) // never recursive
	case "Mkdir":
		if err := h.need(perms.Create); err != nil {
			return err
		}
		return h.done(gen.ServerSftpCreate, p, root.Mkdir(h.ss.ctx, p, 0))
	case "Symlink":
		if err := h.need(perms.Create); err != nil {
			return err
		}
		// pkg/sftp follows OpenSSH's argument order: Target is the cleaned
		// path of the link, Filepath the raw target as the client sent it.
		link := rel(r.Target)
		if srv.writerFor(h.ss.info.ServerID, link) != nil {
			return errBeingWriten
		}
		return h.done(gen.ServerSftpCreate, link, root.Symlink(h.ss.ctx, r.Filepath, link))
	}
	return errUnsupported
}

// done maps an fs result to its status and reports a success as activity.
func (h *handlers) done(name gen.Name, p string, err error) error {
	if err != nil {
		return fsStatus(err)
	}
	h.ss.activity(name, p)
	return nil
}

// PosixRename never overwrites either (posix-rename@openssh.com).
func (h *handlers) PosixRename(r *sftp.Request) error {
	r.Method = "Rename"
	return h.Filecmd(r)
}

// StatVFS reports the server's quota and last reconciled usage.
func (h *handlers) StatVFS(r *sftp.Request) (*sftp.StatVFS, error) {
	if err := h.need(h.ss.currentPerms().Read); err != nil {
		return nil, err
	}
	used, quota, _, ok := h.ss.srv.usage.Usage(h.ss.info.ServerID)
	if !ok || quota <= 0 {
		return nil, failure("disk usage unknown")
	}
	const block = 4096
	free := max(quota-used, 0)
	return &sftp.StatVFS{
		Bsize: block, Frsize: block,
		Blocks: uint64(quota / block), Bfree: uint64(free / block), Bavail: uint64(free / block),
		Namemax: 255,
	}, nil
}
