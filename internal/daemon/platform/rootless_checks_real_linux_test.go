//go:build linux && halvo_rootless

package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// One test for every check that no attack of the other tests reaches, because
// another check refuses it as well. Each fails when only its check is missing.

// kit is the real Docker behind its RootlessKit.
func (n *realNode) kit() *rootlessProcess {
	n.t.Helper()
	p, err := findRootless(n.t.Context(), n.host.socket)
	if err != nil {
		n.t.Fatal(err)
	}
	n.t.Cleanup(func() { _ = p.Close() })
	return p
}

// like is a process that passes for the one behind the socket.
func like(t *testing.T, pid int) *rootlessProcess {
	t.Helper()
	p := &rootlessProcess{dockerd: pid, kit: pid}
	var err error
	if p.dockerdFD, err = unix.PidfdOpen(pid, 0); err != nil {
		t.Fatal(err)
	}
	if p.kitFD, err = unix.PidfdOpen(pid, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func refusedWith(t *testing.T, name string, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Errorf("%s: %v, want %q", name, err, text)
	}
}

// diskDir is a directory on a filesystem without nosuid and nodev, which the
// /tmp of these tests has.
func diskDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(".", "disk")
	if err == nil {
		dir, err = filepath.Abs(dir)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// The network namespace of the machine never counts as the one of the
// containers: the firewall for them would replace its own.
//
// Task: TASK-0585 AC-02
func TestAttackRealRootlessHostNamespace(t *testing.T) {
	ns, err := like(t, os.Getpid()).netns()
	if err == nil {
		_ = ns.Close()
	}
	refusedWith(t, "the namespace of the machine", err, "the one of this machine")
}

// A network namespace of another user namespace is not the one of Docker.
//
// Task: TASK-0585 AC-02
func TestAttackRealRootlessForeignNamespace(t *testing.T) {
	n := newRealNode(t)
	ns, err := n.kit().netns()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ns.Close() }()
	dir := t.TempDir()
	file := filepath.Join(dir, "netns")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("/proc/self/fd/"+strconv.Itoa(ns.fd), file, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(file, unix.MNT_DETACH) })
	p := like(t, os.Getpid()) // in the user namespace of the machine
	p.options = rootlessKit{DetachNetns: true, StateDir: dir}
	foreign, err := p.netns()
	if err == nil {
		_ = foreign.Close()
	}
	refusedWith(t, "the namespace of another user namespace", err, "another user namespace")
}

// What was read from /proc counts only if the process still lived afterwards:
// its PID can belong to another one by then.
//
// Task: TASK-0585 AC-02
func TestAttackRealRootlessReusedPID(t *testing.T) {
	n := newRealNode(t)
	gone := command(t.Context(), "sleep", "60")
	if err := gone.Start(); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.PidfdOpen(gone.Process.Pid, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()
	_ = gone.Process.Kill()
	_ = gone.Wait()
	for name, reuse := range map[string]func(*rootlessProcess){
		"dockerd":     func(p *rootlessProcess) { p.dockerdFD = fd },
		"RootlessKit": func(p *rootlessProcess) { p.kitFD = fd },
	} {
		p := *n.kit()
		calls := map[string]func() error{
			"mapping":     func() error { _, err := p.mapping(); return err },
			"controllers": func() error { _, err := p.controllers(); return err },
			"sees":        func() error { return p.sees("/var/lib") },
			"netns": func() error {
				ns, err := p.netns()
				if err == nil {
					_ = ns.Close()
				}
				return err
			},
		}
		for call, do := range calls {
			if err := do(); err != nil {
				t.Fatalf("%s: %v", call, err)
			}
		}
		reuse(&p)
		for call, do := range calls {
			refusedWith(t, call+" with the PID of another "+name, do(), "ended while it was examined")
		}
	}
}

// A slirp4netns that ignores --disable-host-loopback: the command line of
// RootlessKit is right, and only the connection shows it.
//
// Task: TASK-0585 AC-02
func TestAttackRealRootlessLoopbackProof(t *testing.T) {
	n := newRealNode(t)
	program := filepath.Join(diskDir(t), "slirp4netns")
	const script = `#!/bin/sh
for a; do
	shift
	[ "$a" = --disable-host-loopback ] || set -- "$@" "$a"
done
exec slirp4netns "$@"
`
	if err := os.WriteFile(program, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	n.sh("chmod", "0755", program, filepath.Dir(program))
	n.restart("DOCKERD_ROOTLESS_ROOTLESSKIT_FLAGS=--slirp4netns-binary=" + program)
	if err := n.kit().options.condition(); err != nil {
		t.Fatalf("the command line gives it away: %v", err)
	}
	ns, err := n.host.Open(t.Context())
	if err == nil {
		_ = ns.Close()
	}
	refusedWith(t, "Open", err, "127.0.0.1")
	if err := n.rootless.require(t.Context(), n.rt); !errors.Is(err, errRootlessUnsafe) {
		t.Errorf("require = %v", err)
	}
}

// Docker must see the mount itself. Otherwise the container would get the empty
// directory below it, and its files would be on the wrong disk.
//
// Task: TASK-0585 AC-01
func TestAttackRealRootlessUnseenMount(t *testing.T) {
	n := newRealNode(t)
	dir, source := filepath.Join(diskDir(t), "binds"), t.TempDir()
	b, err := newRootlessBinds(dir, []string{filepath.Dir(source)}, func(ctx context.Context) (*rootlessProcess, error) { return findRootless(ctx, n.host.socket) })
	if err != nil {
		t.Fatal(err)
	}
	stage := func() error {
		_, done, err := b.Stage([]string{source})
		if err == nil {
			done()
		}
		if serr := b.Sweep(func() ([]string, error) { return nil, nil }); serr != nil {
			t.Error(serr)
		}
		return err
	}
	if err := stage(); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(unix.Mount(dir, dir, "", unix.MS_BIND, ""), unix.Mount("", dir, "", unix.MS_PRIVATE, "")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(dir, unix.MNT_DETACH) })
	refusedWith(t, "Stage", stage(), "does not see the mounts")
}

// Only root may change the directory of the mounts.
//
// Task: TASK-0585 AC-01
func TestAttackRealRootlessBindDirectory(t *testing.T) {
	root := t.TempDir()
	open := func(name string) error {
		_, err := newRootlessBinds(filepath.Join(root, name), nil, nil)
		return err
	}
	for name, mode := range map[string]os.FileMode{"new": 0, "private": 0o700, "listed": 0o755, "group writes": 0o730, "others write": 0o702} {
		path := filepath.Join(root, name)
		if mode != 0 {
			if err := errors.Join(os.Mkdir(path, 0o700), os.Chmod(path, mode)); err != nil {
				t.Fatal(err)
			}
		}
		if err := open(name); (err == nil) != (mode&0o022 == 0) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := errors.Join(os.Mkdir(filepath.Join(root, "foreign"), 0o700), os.Chown(filepath.Join(root, "foreign"), 1, 0), os.Symlink(filepath.Join(root, "new"), filepath.Join(root, "link"))); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"foreign", "link"} {
		refusedWith(t, name, open(name), "must be a directory that belongs to root")
	}
}

// No program of a server runs with the rights of its owner on the machine, and
// no device file in its directory works, also through the staged path.
//
// Task: TASK-0585 AC-01
func TestAttackRealRootlessBindFlags(t *testing.T) {
	n := newRealNode(t)
	source := filepath.Join(diskDir(t), "data")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	n.host.binds.roots = []string{filepath.Dir(source)}
	flags := func(path string) int64 {
		t.Helper()
		var fs unix.Statfs_t
		if err := unix.Statfs(path, &fs); err != nil {
			t.Fatal(err)
		}
		return fs.Flags & (unix.ST_NOSUID | unix.ST_NODEV)
	}
	if flags(source) != 0 {
		t.Fatal("the source has the flags already: the test proves nothing")
	}
	paths, done, err := n.host.binds.Stage([]string{source})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.host.binds.Sweep(func() ([]string, error) { return nil, nil }) })
	defer done()
	if got := flags(paths[0]); got != unix.ST_NOSUID|unix.ST_NODEV {
		t.Errorf("flags %#x, want nosuid and nodev", got)
	}
}
