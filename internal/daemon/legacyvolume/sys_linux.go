//go:build linux

package legacyvolume

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"
)

// mountFlags is ro,nosuid,nodev,noexec (§ Behavior 4, T-C08).
const mountFlags = unix.MS_RDONLY | unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC

// LinuxHost is the production Host.
func LinuxHost() Host {
	return Host{
		Runner:    ExecRunner{},
		Mountinfo: func() (io.ReadCloser, error) { return os.Open("/proc/self/mountinfo") },
		SysfsRoot: "/sys",
		Mount: func(source, target, fstype string, flags uintptr) error {
			return unix.Mount(source, target, fstype, flags, "")
		},
		// The daemon's own paths; the last component is never followed.
		Unmount: func(target string) error { return unix.Unmount(target, unix.UMOUNT_NOFOLLOW) },
	}
}

// ExecRunner runs losetup without a shell, with a fixed environment and
// bounded output.
type ExecRunner struct{}

// Run runs argv; only losetup is allowed.
func (ExecRunner) Run(ctx context.Context, argv []string) ([]byte, error) {
	if len(argv) == 0 || argv[0] != "losetup" {
		return nil, errors.New("legacyvolume: only losetup is run")
	}
	cmd := exec.CommandContext(ctx, "losetup", argv[1:]...) //nolint:gosec // daemon values only, options before "--" (S-12)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	var out, errOut bytes.Buffer
	cmd.Stdout = &limited{w: &out, n: 64 << 10}
	cmd.Stderr = &limited{w: &errOut, n: 64 << 10}
	err := cmd.Run()
	return out.Bytes(), err
}

type limited struct {
	w *bytes.Buffer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if l.w.Len() < l.n {
		l.w.Write(p[:min(len(p), l.n-l.w.Len())])
	}
	return len(p), nil
}
