//go:build linux || darwin

package fs

import (
	"context"
	"os"

	"golang.org/x/sys/unix"
)

// DupDataDir duplicates the pinned data-directory descriptor without resolving
// the host pathname. Linux returns O_PATH; macOS returns O_RDONLY. These flags
// are not a write-capability boundary: openat(O_CREAT) and procfs reopens remain
// possible with the caller's permissions. The only production caller creates
// a read-only open_tree clone in backup/sandbox_linux.go and closes the inherited
// descriptor before exec. That mount plus SPEC-0006 D109's unprivileged child
// identity, capability drop and seccomp enforce the restic write boundary.
// The caller must close it and use it only as a read-only sandbox
// bind-mount source (/proc/self/fd or open_tree), never for server-file I/O.
// Registry retirement drains holders and closes the root; a closed root refuses
// this operation. A pending or held restore fence also refuses it.
func (r *Root) DupDataDir(ctx context.Context) (*os.File, error) {
	leave := func() {}
	if g := r.usageState.repair; g != nil {
		var err error
		leave, err = g.Enter(ctx, 0)
		if err != nil {
			return nil, failure("dup-data", ".", err)
		}
	}
	defer leave()
	_, done, err := r.enter(ctx)
	if err != nil {
		return nil, failure("dup-data", ".", err)
	}
	defer done()
	f, err := openDataDir(int(r.dir.Fd()))
	if err != nil {
		return nil, failure("dup-data", ".", err)
	}
	var st unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &st); err == nil && (identity(st) != r.key || st.Mode&unix.S_IFMT != unix.S_IFDIR) {
		err = ErrIdentityUnproven
	}
	if err != nil {
		_ = f.Close()
		return nil, failure("dup-data", ".", err)
	}
	return f, nil
}

// ReadOnlyFile returns a second descriptor of the file r reads, for a process
// that must be able to read this one file and nothing else (SPEC-0003 D60).
// Open made every check before (name, denylist, regular file, no hard links),
// and the descriptor is of the same open file, never of its name again.
//
// It is opened for reading only. On Linux it belongs to a private, detached
// clone of the mount that is read-only, nosuid, nodev and noexec, so opening
// it again for writing through /proc/self/fd, a truncate or a chmod fails
// also for the owner of the file and for root. That needs CAP_SYS_ADMIN;
// without it there is an error and no weaker descriptor. macOS (development
// only) returns a duplicate, which cannot be opened again for writing there.
//
// The caller must close it. It is independent of r's context, limits and
// Close. Read it with ReadAt: the duplicate shares r's offset.
func (r *Reader) ReadOnlyFile() (*os.File, error) {
	if err := streamError(r.ctx); err != nil {
		return nil, failure("read-only", r.name, err)
	}
	f, err := readOnlyFile(int(r.file.Fd()))
	if err != nil {
		return nil, failure("read-only", r.name, err)
	}
	var want, got unix.Stat_t
	if err = unix.Fstat(int(r.file.Fd()), &want); err == nil {
		err = unix.Fstat(int(f.Fd()), &got)
	}
	if err == nil && (identity(got) != identity(want) || got.Mode&unix.S_IFMT != unix.S_IFREG) {
		err = ErrIdentityUnproven
	}
	if err != nil {
		_ = f.Close()
		return nil, failure("read-only", r.name, err)
	}
	return f, nil
}
