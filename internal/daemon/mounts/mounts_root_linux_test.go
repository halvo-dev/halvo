//go:build linux && halvo_root

package mounts

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

// mountEntry is one /proc/<pid>/mountinfo line.
type mountEntry struct {
	point    string
	options  []string // per-mount options
	optional []string // propagation tags (shared:N, master:N, ...)
}

// mountInfo parses a mountinfo file and returns the entries at point.
func mountInfo(t *testing.T, file, point string) []mountEntry {
	t.Helper()
	b, err := os.ReadFile(file) //nolint:gosec // test: /proc mountinfo
	if err != nil {
		t.Fatal(err)
	}
	var out []mountEntry
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		fields := strings.Fields(line)
		sep := slices.Index(fields, "-")
		if len(fields) < 7 || sep < 6 {
			t.Fatalf("mountinfo line %q", line)
		}
		if strings.ReplaceAll(fields[4], `\040`, " ") == point {
			out = append(out, mountEntry{point: fields[4], options: strings.Split(fields[5], ","), optional: fields[6:sep]})
		}
	}
	return out
}

// hasOptions checks the per-mount options of the single mount at point.
func hasOptions(t *testing.T, file, point string, want, absent []string) {
	t.Helper()
	entries := mountInfo(t, file, point)
	if len(entries) != 1 {
		t.Fatalf("%s: %d mounts at %s", file, len(entries), point)
	}
	for _, o := range want {
		if !slices.Contains(entries[0].options, o) {
			t.Fatalf("%s: options %v lack %s", point, entries[0].options, o)
		}
	}
	for _, o := range absent {
		if slices.Contains(entries[0].options, o) {
			t.Fatalf("%s: options %v contain %s", point, entries[0].options, o)
		}
	}
	for _, tag := range entries[0].optional {
		if strings.HasPrefix(tag, "shared:") {
			t.Fatalf("%s: staging mount is shared (%v), want private", point, entries[0].optional)
		}
	}
}

type rootNode struct {
	t       *testing.T
	root    string // a --mount-root
	staging string
	shared  string // stands for --servers-dir (D34)
	s       *Stager
	id      Identity
}

var testContainer = idmap.IDs{UID: 988, GID: 988}

func newRootNode(t *testing.T, root string, id Identity) *rootNode {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	if root == "" {
		root = filepath.Join(t.TempDir(), "mounts")
		mkdir(t, root, 0o755, 0, 0)
	}
	n := &rootNode{t: t, root: root, staging: filepath.Join(t.TempDir(), "state", "mounts"), shared: t.TempDir(), id: id}
	s, err := New(Config{Roots: []string{root}, StagingDir: n.staging, SharedFS: []string{n.shared}, Container: id, Logger: defaultLogger()})
	if err != nil {
		t.Fatal(err)
	}
	n.s = s
	t.Cleanup(func() {
		names, _ := s.os.servers()
		for _, name := range names {
			_ = s.Release(name)
		}
		_ = unix.Unmount(n.staging, unix.MNT_DETACH)
	})
	return n
}

func mkdir(t *testing.T, path string, mode os.FileMode, uid, gid int) {
	t.Helper()
	if err := os.MkdirAll(path, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(path, uid, gid); err != nil {
		t.Fatal(err)
	}
}

// prepare stages one mount and returns its bind source or the skip reason.
func (n *rootNode) prepare(server string, m *daemonv1.Mount) (string, string) {
	n.t.Helper()
	binds, skipped := n.s.Prepare(server, []*daemonv1.Mount{m}, unmoved(m), nil)
	switch {
	case len(binds) == 1 && len(skipped) == 0:
		return binds[0].Source, ""
	case len(binds) == 0 && len(skipped) == 1 && skipped[0].GetMountId() == m.GetMountId():
		return "", skipped[0].GetReason()
	}
	n.t.Fatalf("prepare %v %v", binds, skipped)
	return "", ""
}

func (n *rootNode) refused(source string, readOnly bool, reason string) {
	n.t.Helper()
	server := ids.New(ids.Server)
	if bind, got := n.prepare(server, mount(source, "/mnt/x", readOnly)); got != reason {
		n.t.Fatalf("%s: staged at %q, reason %q (want %s)", source, bind, got, reason)
	}
	if entries, _ := os.ReadDir(filepath.Join(n.staging, server)); len(entries) != 0 {
		n.t.Fatalf("%s: staging point left behind", source)
	}
}

// AC-06, D31, D35(7), D38: the staging point is the opened source with
// MOUNT_ATTR_NOSUID|NODEV and RDONLY (read-only) or NOEXEC (writable),
// private propagation, bound to the inode (a rename after the start does
// not change it); Release unmounts and removes it.
// AC: SPEC-0011 AC-06
func TestRootStagingFlags(t *testing.T) {
	writable := testfs.Filesystem(t, testfs.Tmpfs, 0)
	mkdir(t, writable, 0o755, 0, 0)
	n := newRootNode(t, "", ContainerIdentity(testContainer, idmap.Mapping{}))
	rw := newRootNode(t, writable, ContainerIdentity(testContainer, idmap.Mapping{}))
	mkdir(t, filepath.Join(n.root, "maps"), 0o755, 0, 0)
	if err := os.WriteFile(filepath.Join(n.root, "maps", "world.txt"), []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	mkdir(t, filepath.Join(writable, "data"), 0o770, 988, 988) // the source itself may be the container's
	server := ids.New(ids.Server)
	ro, reason := n.prepare(server, mount(filepath.Join(n.root, "maps"), "/mnt/maps", true))
	if reason != "" {
		t.Fatal(reason)
	}
	hasOptions(t, "/proc/self/mountinfo", ro, []string{"ro", "nosuid", "nodev"}, []string{"noexec"})
	if err := os.WriteFile(filepath.Join(ro, "new"), nil, 0o600); !strings.Contains(errString(err), "read-only") {
		t.Fatalf("write to the read-only staging: %v", err)
	}
	// Bound to the opened directory: replacing the path changes nothing.
	if err := os.Rename(filepath.Join(n.root, "maps"), filepath.Join(n.root, "moved")); err != nil {
		t.Fatal(err)
	}
	mkdir(t, filepath.Join(n.root, "maps"), 0o755, 0, 0)
	if b, err := os.ReadFile(filepath.Join(ro, "world.txt")); err != nil || string(b) != "original" { //nolint:gosec // test staging point
		t.Fatalf("staging follows the path: %q %v", b, err)
	}
	server2 := ids.New(ids.Server)
	wr, reason := rw.prepare(server2, mount(filepath.Join(writable, "data"), "/mnt/data", false))
	if reason != "" {
		t.Fatal(reason)
	}
	hasOptions(t, "/proc/self/mountinfo", wr, []string{"rw", "nosuid", "nodev", "noexec"}, []string{"ro"})
	if err := n.s.Release(server); err != nil {
		t.Fatal(err)
	}
	if len(mountInfo(t, "/proc/self/mountinfo", ro)) != 0 {
		t.Fatal("staging mount left after Release")
	}
	if _, err := os.Stat(filepath.Join(n.staging, server)); !os.IsNotExist(err) {
		t.Fatalf("staging directory left: %v", err)
	}
	// A second Prepare of the same server replaces the earlier staging.
	if _, reason = rw.prepare(server2, mount(filepath.Join(writable, "data"), "/mnt/data", false)); reason != "" {
		t.Fatal(reason)
	}
	if len(mountInfo(t, "/proc/self/mountinfo", wr)) != 0 {
		t.Fatal("the earlier staging point is still mounted")
	}
	if err := rw.s.Reconcile(func(string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(rw.staging); len(entries) != 0 {
		t.Fatalf("Reconcile left %v", entries)
	}
	if fi, err := os.Stat(n.staging); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("staging directory mode: %v %v", fi, err)
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// T-X02, D16: a symlink anywhere on the path (intermediate, final, the
// root itself, pointing outside) or "..", and a source outside every
// root, are skipped and never mounted.
func TestRootSymlinksAndOutside(t *testing.T) {
	n := newRootNode(t, "", ContainerIdentity(testContainer, idmap.Mapping{}))
	mkdir(t, filepath.Join(n.root, "real", "x"), 0o755, 0, 0)
	outside := t.TempDir()
	for name, target := range map[string]string{"link": "real", "final": "real/x", "escape": outside, "etc": "/etc"} {
		if err := os.Symlink(target, filepath.Join(n.root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if bind, reason := n.prepare(ids.New(ids.Server), mount(filepath.Join(n.root, "real", "x"), "/mnt/x", true)); reason != "" || bind == "" {
		t.Fatalf("plain source refused: %s", reason)
	}
	for _, source := range []string{"link/x", "final", "escape", "etc", "etc/ssl"} {
		n.refused(filepath.Join(n.root, source), true, ReasonInvalid)
	}
	n.refused(filepath.Join(n.root, "real", "missing"), true, ReasonInvalid)
	n.refused(outside, true, ReasonInvalid)
	n.refused(n.root+"/../"+filepath.Base(outside), true, ReasonInvalid)
	// The root itself as a symlink is refused at daemon start.
	link := filepath.Join(t.TempDir(), "root-link")
	if err := os.Symlink(n.root, link); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{Roots: []string{link}, StagingDir: filepath.Join(t.TempDir(), "s"), Logger: defaultLogger()}); err == nil {
		t.Fatal("symlinked --mount-root accepted")
	}
	// A file is not a mount source.
	if err := os.WriteFile(filepath.Join(n.root, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	n.refused(filepath.Join(n.root, "file"), true, ReasonInvalid)
}

func setACL(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := unix.Setxattr(path, aclAccessName, b, 0); err != nil {
		t.Fatalf("setxattr ACL (the test filesystem needs POSIX ACLs): %v", err)
	}
}

// T-X02, D16, D33: every directory from the root to the source's parent
// must not be container-writable by owner, mode or ACL; the remapped range
// counts as container IDs. The source itself may be writable.
func TestRootWritableParents(t *testing.T) {
	fsys := testfs.Filesystem(t, testfs.Ext4, 0) // ACLs on
	mkdir(t, fsys, 0o755, 0, 0)
	n := newRootNode(t, fsys, ContainerIdentity(testContainer, idmap.Mapping{}))
	cases := []struct {
		name  string
		setup func(parent string)
	}{
		{"others writable", func(p string) { mkdir(t, p, 0o777, 0, 0) }},
		{"sticky others writable", func(p string) { mkdir(t, p, 0o1777, 0, 0) }},
		{"owned by the container user", func(p string) { mkdir(t, p, 0o755, 988, 0) }},
		{"container group writable", func(p string) { mkdir(t, p, 0o775, 0, 988) }},
		{"ACL user write", func(p string) {
			mkdir(t, p, 0o755, 0, 0)
			setACL(t, p, acl([3]uint32{aclUserObj, 7, 0}, [3]uint32{aclUser, 7, 988}, [3]uint32{aclGroupObj, 5, 0}, [3]uint32{aclMask, 7, 0}, [3]uint32{aclOther, 5, 0}))
		}},
		{"ACL group write", func(p string) {
			mkdir(t, p, 0o755, 0, 0)
			setACL(t, p, acl([3]uint32{aclUserObj, 7, 0}, [3]uint32{aclGroupObj, 5, 0}, [3]uint32{aclGroup, 7, 988}, [3]uint32{aclMask, 7, 0}, [3]uint32{aclOther, 5, 0}))
		}},
	}
	for i, c := range cases {
		parent := filepath.Join(fsys, fmt.Sprintf("case%d", i))
		c.setup(parent)
		// The writable directory as the immediate parent (of a
		// container-writable source) and as an ancestor.
		mkdir(t, filepath.Join(parent, "src"), 0o777, 988, 988)
		n.refused(filepath.Join(parent, "src"), true, ReasonInvalid)
		mkdir(t, filepath.Join(parent, "deep", "src"), 0o755, 0, 0)
		n.refused(filepath.Join(parent, "deep", "src"), true, ReasonInvalid)
		t.Logf("%s refused", c.name)
	}
	// Readable ACL entries and a container-writable source are fine.
	ok := filepath.Join(fsys, "ok")
	mkdir(t, ok, 0o755, 0, 0)
	setACL(t, ok, acl([3]uint32{aclUserObj, 7, 0}, [3]uint32{aclUser, 5, 988}, [3]uint32{aclGroupObj, 5, 0}, [3]uint32{aclMask, 5, 0}, [3]uint32{aclOther, 5, 0}))
	mkdir(t, filepath.Join(ok, "src"), 0o777, 988, 988)
	if _, reason := n.prepare(ids.New(ids.Server), mount(filepath.Join(ok, "src"), "/mnt/ok", true)); reason != "" {
		t.Fatalf("readable parents refused: %s", reason)
	}
	// The root itself is a parent of every source beneath it.
	mkdir(t, fsys, 0o777, 0, 0)
	n.refused(filepath.Join(ok, "src"), true, ReasonInvalid)
	mkdir(t, fsys, 0o755, 0, 0)
	// userns-remap: a parent owned by a remapped ID (the container's root
	// or user) is refused; the plain container ID 988 is still refused.
	remapped := newRootNode(t, fsys, ContainerIdentity(testContainer, idmap.Mapping{Remapped: true, UIDBase: 100000, UIDSize: 65536, GIDBase: 100000, GIDSize: 65536}))
	for i, owner := range []int{100000, 100988, 988} {
		p := filepath.Join(fsys, "remap", fmt.Sprintf("o%d", i))
		mkdir(t, filepath.Join(p, "src"), 0o755, 0, 0)
		mkdir(t, p, 0o755, owner, 0)
		remapped.refused(filepath.Join(p, "src"), true, ReasonInvalid)
	}
	g := filepath.Join(fsys, "remap", "group")
	mkdir(t, filepath.Join(g, "src"), 0o755, 0, 0)
	mkdir(t, g, 0o775, 0, 100988)
	remapped.refused(filepath.Join(g, "src"), true, ReasonInvalid)
}

// D34: a writable mount on the filesystem of --servers-dir, --backups-dir
// or --state-dir is refused with mount_shares_filesystem; read-only is not
// restricted; a separate filesystem is accepted.
func TestRootSharedFilesystem(t *testing.T) {
	n := newRootNode(t, "", ContainerIdentity(testContainer, idmap.Mapping{}))
	n.s.cfg.SharedFS = []string{n.root} // the same filesystem as the source
	n.s.os.(*system).cfg.SharedFS = n.s.cfg.SharedFS
	mkdir(t, filepath.Join(n.root, "rw"), 0o755, 0, 0)
	n.refused(filepath.Join(n.root, "rw"), false, ReasonSharesFS)
	if _, reason := n.prepare(ids.New(ids.Server), mount(filepath.Join(n.root, "rw"), "/mnt/ro", true)); reason != "" {
		t.Fatalf("read-only on a shared filesystem refused: %s", reason)
	}
	separate := testfs.Filesystem(t, testfs.Tmpfs, 0)
	mkdir(t, separate, 0o755, 0, 0)
	other := newRootNode(t, separate, ContainerIdentity(testContainer, idmap.Mapping{}))
	mkdir(t, filepath.Join(separate, "rw"), 0o755, 0, 0)
	if _, reason := other.prepare(ids.New(ids.Server), mount(filepath.Join(separate, "rw"), "/mnt/rw", false)); reason != "" {
		t.Fatalf("separate filesystem refused: %s", reason)
	}
	// An unreadable shared directory counts as shared (fail closed).
	other.s.os.(*system).cfg.SharedFS = []string{filepath.Join(t.TempDir(), "missing")}
	other.refused(filepath.Join(separate, "rw"), false, ReasonSharesFS)
}

// D33: refused roots at daemon start, by name and by identity (a bind
// mount of /etc elsewhere); a source that is a refused directory under
// another name is skipped.
func TestRootForbiddenRoots(t *testing.T) {
	state := t.TempDir()
	staging := filepath.Join(t.TempDir(), "s")
	for _, root := range []string{"/etc", "/", "/proc", "/var/lib/docker", state, filepath.Join(state, "x"), filepath.Dir(state)} {
		if _, err := New(Config{Roots: []string{root}, StagingDir: staging, Forbidden: []string{state}, Logger: defaultLogger()}); err == nil {
			t.Errorf("root %s accepted", root)
		}
	}
	bind := filepath.Join(t.TempDir(), "etc-bind")
	mkdir(t, bind, 0o755, 0, 0)
	if err := unix.Mount("/etc", bind, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(bind, unix.MNT_DETACH) })
	if _, err := New(Config{Roots: []string{bind}, StagingDir: staging, Logger: defaultLogger()}); err == nil {
		t.Fatal("a bind mount of /etc accepted as --mount-root")
	}
	n := newRootNode(t, "", ContainerIdentity(testContainer, idmap.Mapping{}))
	inner := filepath.Join(n.root, "etc")
	mkdir(t, inner, 0o755, 0, 0)
	if err := unix.Mount("/etc", inner, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(inner, unix.MNT_DETACH) })
	n.refused(inner, true, ReasonInvalid)
	// ... and so is a directory beneath it (the bind is a crossed parent).
	entries, err := os.ReadDir("/etc")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(entries, func(e os.DirEntry) bool { return e.IsDir() })
	if i < 0 {
		t.Fatal("no directory in /etc")
	}
	n.refused(filepath.Join(inner, entries[i].Name()), true, ReasonInvalid)
	// Docker's configured data root is refused like /var/lib/docker.
	docker := t.TempDir()
	if _, err := New(Config{Roots: []string{filepath.Join(docker, "volumes")}, StagingDir: staging, Forbidden: []string{docker}, Logger: defaultLogger()}); err == nil {
		t.Fatal("a root beneath Docker's data root accepted")
	}
}

// After a restart of halvod its staging directory is still there. It is one of
// the daemon's own directories (config.OwnDirs), so a root may not be it, but
// mounts are staged there as before, and what a server still has is released.
func TestRootStagingAfterARestart(t *testing.T) {
	n := newRootNode(t, "", ContainerIdentity(testContainer, idmap.Mapping{}))
	source := filepath.Join(n.root, "maps")
	mkdir(t, source, 0o755, 0, 0)
	server, m := ids.New(ids.Server), mount(source, "/mnt/maps", true)
	restart := func(own ...string) {
		t.Helper()
		s, err := New(Config{Roots: []string{n.root}, StagingDir: n.staging, Forbidden: own, SharedFS: []string{n.shared}, Container: n.id, Logger: defaultLogger()})
		if err != nil {
			t.Fatal(err)
		}
		n.s = s
	}
	for range 2 {
		restart(n.shared, n.staging)
		bind, reason := n.prepare(server, m)
		if want := filepath.Join(n.staging, server, m.GetMountId()); bind != want {
			t.Fatalf("staged at %q, reason %q (want %s)", bind, reason, want)
		}
		hasOptions(t, "/proc/self/mountinfo", bind, []string{"ro", "nosuid", "nodev"}, nil)
	}
	if err := n.s.Release(server); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(n.staging, server)); !os.IsNotExist(err) {
		t.Fatalf("the staging point of the last run is left: %v", err)
	}
	// Another directory of the daemon under the name of the staging directory
	// stays refused.
	other := filepath.Join(t.TempDir(), "state")
	mkdir(t, other, 0o700, 0, 0)
	if err := unix.Mount(other, n.staging, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(n.staging, unix.MNT_DETACH) })
	restart(other, n.staging)
	n.refused(source, true, ReasonInvalid)
}

// D38: the test process runs in PID 1's mount namespace.
func TestRootSameMountNamespace(t *testing.T) {
	same, err := SameMountNamespace()
	if err != nil || !same {
		t.Fatalf("mount namespace: %v %v", same, err)
	}
}

// Review L1: a pseudo filesystem, a bind of /dev/shm and a bind of a Halvo
// filesystem placed below a root are refused (read-only too); a separate
// data filesystem mounted below a root is accepted.
func TestRootMountsBelowARoot(t *testing.T) {
	n := newRootNode(t, "", ContainerIdentity(testContainer, idmap.Mapping{}))
	bind := func(source, name string) string {
		t.Helper()
		target := filepath.Join(n.root, name)
		mkdir(t, target, 0o755, 0, 0)
		if err := unix.Mount(source, target, "", unix.MS_BIND, ""); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unix.Unmount(target, unix.MNT_DETACH) })
		return target
	}
	shm, err := os.MkdirTemp("/dev/shm", "t0108-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shm) })
	mkdir(t, filepath.Join(shm, "x"), 0o755, 0, 0)
	n.refused(bind("/dev/shm", "shm"), true, ReasonInvalid)
	n.refused(filepath.Join(n.root, "shm", filepath.Base(shm), "x"), true, ReasonInvalid)
	n.refused(bind("/sys/kernel", "sys"), true, ReasonInvalid)
	n.refused(bind("/proc/sys", "procsys"), true, ReasonInvalid)
	other := filepath.Join(n.shared, ids.New(ids.Server))
	mkdir(t, other, 0o755, 0, 0)
	n.refused(bind(other, "other-server"), true, ReasonInvalid)
	data := testfs.Filesystem(t, testfs.Tmpfs, 0)
	mkdir(t, data, 0o755, 0, 0)
	if _, reason := n.prepare(ids.New(ids.Server), mount(bind(data, "data"), "/mnt/data", false)); reason != "" {
		t.Fatalf("a separate filesystem below the root refused: %s", reason)
	}
}

// Review L2, I3: a parent owned by a non-root host user is refused unless
// it is an --mount-owner-uid; the root itself is a valid source.
func TestRootOwnerRuleAndRootSource(t *testing.T) {
	n := newRootNode(t, "", ContainerIdentity(testContainer, idmap.Mapping{}))
	mkdir(t, filepath.Join(n.root, "operator", "src"), 0o755, 0, 0)
	mkdir(t, filepath.Join(n.root, "operator"), 0o755, 1000, 1000)
	n.refused(filepath.Join(n.root, "operator", "src"), true, ReasonInvalid)
	n.s.cfg.Owners = []uint32{1000}
	n.s.os.(*system).cfg.Owners = n.s.cfg.Owners
	if _, reason := n.prepare(ids.New(ids.Server), mount(filepath.Join(n.root, "operator", "src"), "/mnt/src", true)); reason != "" {
		t.Fatalf("--mount-owner-uid parent refused: %s", reason)
	}
	if bind, reason := n.prepare(ids.New(ids.Server), mount(n.root, "/mnt/all", true)); reason != "" {
		t.Fatalf("the root as source refused: %s", reason)
	} else {
		hasOptions(t, "/proc/self/mountinfo", bind, []string{"ro", "nosuid", "nodev"}, nil)
	}
}

// Review L5: without --mount-root no staging directory is created and no
// mount is made at start.
func TestRootNoRootsNoStaging(t *testing.T) {
	staging := filepath.Join(t.TempDir(), "run", "mounts")
	s, err := New(Config{StagingDir: staging, Logger: defaultLogger()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(staging); !os.IsNotExist(err) {
		t.Fatalf("staging directory created without roots: %v", err)
	}
	if err = s.Reconcile(func(string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	m := mount("/srv/m/a", "/mnt/a", true)
	if binds, skipped := s.Prepare(ids.New(ids.Server), []*daemonv1.Mount{m}, unmoved(m), nil); len(binds) != 0 || len(skipped) != 1 {
		t.Fatalf("staged without roots: %v %v", binds, skipped)
	}
}

// Review L6: verifyIn compares each target, resolved in the container's
// root, with the staging point; an unmounted (empty) target is reported.
func TestRootVerifyIn(t *testing.T) {
	n := newRootNode(t, "", ContainerIdentity(testContainer, idmap.Mapping{}))
	mkdir(t, filepath.Join(n.root, "a"), 0o755, 0, 0)
	mkdir(t, filepath.Join(n.root, "b"), 0o755, 0, 0)
	server := ids.New(ids.Server)
	a, b := mount(filepath.Join(n.root, "a"), "/mnt/a", true), mount(filepath.Join(n.root, "b"), "/mnt/b", true)
	binds, skipped := n.s.Prepare(server, []*daemonv1.Mount{a, b}, unmoved(a, b), nil)
	if len(binds) != 2 || len(skipped) != 0 {
		t.Fatalf("prepare %v %v", binds, skipped)
	}
	container := t.TempDir()
	mkdir(t, filepath.Join(container, "mnt", "a"), 0o755, 0, 0)
	mkdir(t, filepath.Join(container, "mnt", "b"), 0o755, 0, 0)
	if err := unix.Mount(binds[0].Source, filepath.Join(container, "mnt", "a"), "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(filepath.Join(container, "mnt", "a"), unix.MNT_DETACH) })
	if got := n.s.os.verifyIn(server, container, binds); !slices.Equal(got, []string{b.GetMountId()}) {
		t.Fatalf("verifyIn %v", got)
	}
	// The symlinks of the image are resolved in the target already: one that is
	// on the way now makes the mount count as missing, also when it leads to
	// the mount (TASK-0558 AC-02).
	mkdir(t, filepath.Join(container, "run"), 0o755, 0, 0)
	for link, to := range map[string]string{"in": "/mnt", "out": "../../../../.." + container + "/mnt"} {
		if err := os.Symlink(to, filepath.Join(container, "run", link)); err != nil {
			t.Fatal(err)
		}
		moved := []runtime.Mount{{Source: binds[0].Source, Target: "/run/" + link + "/a"}}
		if got := n.s.os.verifyIn(server, container, moved); len(got) != 1 {
			t.Fatalf("verifyIn followed the symlink %q: %v", link, got)
		}
	}
	if got := n.s.Verify(server, os.Getpid(), []string{a.GetMountId(), b.GetMountId()}, binds); len(got) != 2 {
		t.Fatalf("Verify against the test's own root: %v", got)
	}
}
