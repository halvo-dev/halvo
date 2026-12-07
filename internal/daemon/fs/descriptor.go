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
