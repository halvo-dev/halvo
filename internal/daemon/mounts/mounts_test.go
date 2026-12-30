package mounts

import (
	"encoding/binary"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
)

// D33: refused roots, their children and roots containing them.
func TestValidateRoots(t *testing.T) {
	own := []string{"/var/lib/halvo", "/var/lib/halvo/servers", "/var/lib/halvo/backups", "/var/lib/docker-data", "/etc/halvo"}
	if err := ValidateRoots(nil, own); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRoots([]string{"/srv/halvo/mounts", "/data/shared", "/var/lib/halvo-mounts"}, own); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"/", "/etc", "/etc/ssl", "/root", "/boot/efi", "/usr", "/usr/share", "/proc", "/sys/fs", "/dev", "/run", "/run/user", "/var/run", "/var/lib/docker", "/var/lib/docker/volumes", "/var", "/var/lib",
		"/var/lib/halvo", "/var/lib/halvo/servers/srv_x", "/var/lib/halvo/backups", "/var/lib/docker-data", "/var/lib/docker-data/x", "relative", "/srv/", "/srv/../etc", "/srv//x"} {
		if err := ValidateRoots([]string{"/srv/ok", root}, own); err == nil {
			t.Errorf("accepted root %q", root)
		}
	}
}

func acl(entries ...[3]uint32) []byte {
	b := binary.LittleEndian.AppendUint32(nil, aclVersion)
	for _, e := range entries {
		b = binary.LittleEndian.AppendUint16(b, uint16(e[0])) //nolint:gosec // test tags
		b = binary.LittleEndian.AppendUint16(b, uint16(e[1])) //nolint:gosec // test perms
		b = binary.LittleEndian.AppendUint32(b, e[2])
	}
	return b
}

// D16, D33: owner, mode and POSIX ACL; the container identity includes the
// remapped range with userns-remap.
func TestContainerWritable(t *testing.T) {
	plain := ContainerIdentity(idmap.IDs{UID: 988, GID: 988}, idmap.Mapping{})
	remapped := ContainerIdentity(idmap.IDs{UID: 988, GID: 988}, idmap.Mapping{Remapped: true, UIDBase: 100000, UIDSize: 65536, GIDBase: 200000, GIDSize: 65536})
	base := []byte(nil)
	cases := []struct {
		name string
		id   Identity
		f    Facts
		ok   bool
	}{
		{"root 0755", plain, Facts{Mode: 0o755}, true},
		{"operator 0755", plain, Facts{UID: 1000, GID: 1000, Mode: 0o775}, true},
		{"group root writable", plain, Facts{Mode: 0o775}, true},
		{"owned by container", plain, Facts{UID: 988, Mode: 0o500}, false},
		{"others writable", plain, Facts{Mode: 0o777}, false},
		{"sticky others writable", plain, Facts{Mode: 0o1777}, false},
		{"container group writable", plain, Facts{GID: 988, Mode: 0o770}, false},
		{"container group read only", plain, Facts{GID: 988, Mode: 0o750}, true},
		{"remapped owner", remapped, Facts{UID: 100988, Mode: 0o755}, false},
		{"remapped root owner", remapped, Facts{UID: 100000, Mode: 0o755}, false},
		{"remapped group writable", remapped, Facts{GID: 200005, Mode: 0o770}, false},
		{"outside remap range", remapped, Facts{UID: 165536, GID: 265536, Mode: 0o775}, true},
		{"empty ACL", plain, Facts{Mode: 0o755, ACL: base}, true},
		{"ACL user read", plain, Facts{Mode: 0o755, ACL: acl([3]uint32{aclUserObj, 7, 0}, [3]uint32{aclUser, 5, 988}, [3]uint32{aclGroupObj, 5, 0}, [3]uint32{aclMask, 5, 0}, [3]uint32{aclOther, 5, 0})}, true},
		{"ACL user write", plain, Facts{Mode: 0o755, ACL: acl([3]uint32{aclUserObj, 7, 0}, [3]uint32{aclUser, 7, 988}, [3]uint32{aclGroupObj, 5, 0}, [3]uint32{aclMask, 7, 0}, [3]uint32{aclOther, 5, 0})}, false},
		{"ACL user write masked", plain, Facts{Mode: 0o755, ACL: acl([3]uint32{aclUser, 2, 988}, [3]uint32{aclMask, 5, 0})}, false},
		{"ACL other user write", plain, Facts{Mode: 0o755, ACL: acl([3]uint32{aclUser, 7, 1000})}, true},
		{"ACL group write", plain, Facts{Mode: 0o755, ACL: acl([3]uint32{aclGroup, 2, 988})}, false},
		{"ACL remapped group write", remapped, Facts{Mode: 0o755, ACL: acl([3]uint32{aclGroup, 2, 201000})}, false},
		{"ACL owning group write", plain, Facts{GID: 988, Mode: 0o755, ACL: acl([3]uint32{aclGroupObj, 7, 0})}, false},
		{"ACL other write", plain, Facts{Mode: 0o755, ACL: acl([3]uint32{aclOther, 2, 0})}, false},
		{"ACL unknown tag", plain, Facts{Mode: 0o755, ACL: acl([3]uint32{0x40, 0, 0})}, false},
		{"ACL bad version", plain, Facts{Mode: 0o755, ACL: []byte{1, 0, 0, 0}}, false},
		{"ACL truncated", plain, Facts{Mode: 0o755, ACL: acl([3]uint32{aclUser, 5, 1})[:9]}, false},
	}
	for _, c := range cases {
		if err := containerWritable(c.f, c.id); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// fakeKernel records the staging calls of Prepare.
type fakeKernel struct {
	staged   []string
	released []string
	fail     map[string]error
	names    []string
	verified []string
}

func (k *fakeKernel) stage(serverID, mountID, root string, rel []string, readOnly bool) (string, error) {
	if err := k.fail[mountID]; err != nil {
		return "", err
	}
	k.staged = append(k.staged, mountID+"="+root+"|"+strings.Join(rel, "/"))
	return "/state/mounts/" + serverID + "/" + mountID, nil
}
func (k *fakeKernel) release(serverID string) error {
	k.released = append(k.released, serverID)
	return k.fail["release"]
}
func (k *fakeKernel) servers() ([]string, error) { return k.names, nil }
func (k *fakeKernel) verifyIn(_, rootDir string, binds []runtime.Mount) []string {
	k.verified = append(k.verified, rootDir)
	var bad []string
	for _, b := range binds {
		if k.fail["verify:"+b.Target] != nil {
			bad = append(bad, filepath.Base(b.Source))
		}
	}
	return bad
}

func mount(source, target string, readOnly bool) *daemonv1.Mount {
	return &daemonv1.Mount{MountId: ids.New(ids.Mount), SourcePath: source, TargetPath: target, ReadOnly: readOnly}
}

// unmoved are the places of targets in an image without symlinks.
func unmoved(specs ...*daemonv1.Mount) map[string]string {
	at := map[string]string{}
	for _, m := range specs {
		at[m.GetMountId()] = m.GetTargetPath()
	}
	return at
}

func reasons(skipped []*daemonv1.SkippedMount) map[string]string {
	out := map[string]string{}
	for _, s := range skipped {
		out[s.GetMountId()] = s.GetReason()
	}
	return out
}

// AC-06 (unit part): a manipulated spec's entries are skipped with
// mount_invalid, the rest are staged beneath the longest root; overlapping
// targets are all skipped; D34 refusals report mount_shares_filesystem;
// a prior staging is released first.
// AC: SPEC-0011 AC-06
func TestPrepareSkipsAndStages(t *testing.T) {
	k := &fakeKernel{fail: map[string]error{}}
	s := &Stager{cfg: Config{Roots: []string{"/srv/mounts", "/srv/mounts/deep"}}, os: k}
	s.cfg.Logger = defaultLogger()
	server := ids.New(ids.Server)
	good := mount("/srv/mounts/maps", "/mnt/maps", true)
	deep := mount("/srv/mounts/deep/a/b", "/mnt/deep", false)
	rootItself := mount("/srv/mounts", "/mnt/all", true)
	outside := mount("/srv/other/x", "/mnt/x", true)
	prefixTrick := mount("/srv/mountsX/x", "/mnt/y", true)
	dotdot := mount("/srv/mounts/../../etc", "/mnt/etc", true)
	home := mount("/srv/mounts/a", "/home/container/a", true)
	root := mount("/srv/mounts/a", "/", true)
	ctrl := mount("/srv/mounts/a\u0085", "/mnt/ctrl", true)
	overlapA := mount("/srv/mounts/o1", "/mnt/shared", true)
	overlapB := mount("/srv/mounts/o2", "/mnt/shared/inner", true)
	shares := mount("/srv/mounts/rw", "/mnt/rw", false)
	symlinked := mount("/srv/mounts/link", "/mnt/link", true)
	k.fail[shares.GetMountId()] = errShares
	k.fail[symlinked.GetMountId()] = errors.New("ELOOP")
	specs := []*daemonv1.Mount{good, deep, rootItself, outside, prefixTrick, dotdot, home, root, ctrl, overlapA, overlapB, shares, symlinked}
	binds, skipped := s.Prepare(server, specs, unmoved(specs...), nil)
	want := []runtime.Mount{
		{Source: "/state/mounts/" + server + "/" + good.GetMountId(), Target: "/mnt/maps", ReadOnly: true},
		{Source: "/state/mounts/" + server + "/" + deep.GetMountId(), Target: "/mnt/deep"},
		{Source: "/state/mounts/" + server + "/" + rootItself.GetMountId(), Target: "/mnt/all", ReadOnly: true},
	}
	if !slices.Equal(binds, want) {
		t.Fatalf("binds %+v", binds)
	}
	if !slices.Equal(k.staged, []string{good.GetMountId() + "=/srv/mounts|maps", deep.GetMountId() + "=/srv/mounts/deep|a/b", rootItself.GetMountId() + "=/srv/mounts|"}) {
		t.Fatalf("staged %v", k.staged)
	}
	if !slices.Equal(k.released, []string{server}) {
		t.Fatalf("released %v", k.released)
	}
	got := reasons(skipped)
	for _, m := range []*daemonv1.Mount{outside, prefixTrick, dotdot, root, ctrl, overlapA, overlapB, symlinked} {
		if got[m.GetMountId()] != ReasonInvalid {
			t.Errorf("%s → %q", m.GetTargetPath(), got[m.GetMountId()])
		}
	}
	if got[shares.GetMountId()] != ReasonSharesFS || got[home.GetMountId()] != ReasonNotAllowed || len(skipped) != 10 {
		t.Fatalf("skipped %v", got)
	}
	// Spec order is kept.
	if skipped[0].GetMountId() != outside.GetMountId() || skipped[len(skipped)-1].GetMountId() != symlinked.GetMountId() {
		t.Fatalf("order %v", skipped)
	}
}

// A target outside /mnt/ is staged like any other, a refused one is skipped
// although the panel sent it.
//
// Task: TASK-0558 AC-02, negative case 1
func TestAttackPrepareRefusesSystemTargets(t *testing.T) {
	s := &Stager{cfg: Config{Roots: []string{"/srv/mounts"}, DataTargets: true, Logger: defaultLogger()}, os: &fakeKernel{fail: map[string]error{}}}
	all := func(string) bool { return true }
	for _, target := range []string{"/", "/proc", "/proc/self", "/sys/fs/cgroup", "/dev", "/dev/shm", "/tmp/x", "/etc", "/etc/passwd", "/etc/group", "/etc/machine-id", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf",
		"/home", "/home/container", "/home/container/", "/home/container/../container", "/mnt/../proc", "//proc", ""} {
		m := mount("/srv/mounts/a", target, true)
		if binds, skipped := s.Prepare(ids.New(ids.Server), []*daemonv1.Mount{m}, unmoved(m), all); len(binds) != 0 || reasons(skipped)[m.GetMountId()] != ReasonInvalid {
			t.Errorf("%q: %v %v", target, binds, skipped)
		}
	}
	for _, target := range []string{"/data/maps", "/mnt/maps", "/opt/tools", "/etc/ssl"} {
		m := mount("/srv/mounts/a", target, true)
		if binds, skipped := s.Prepare(ids.New(ids.Server), []*daemonv1.Mount{m}, unmoved(m), nil); len(binds) != 1 || binds[0].Target != target || len(skipped) != 0 {
			t.Errorf("%q: %v %v", target, binds, skipped)
		}
	}
}

// A target below the data directory needs the operator's flag and a mount
// point that the caller vouches for; DataTargets names the ones to prepare.
//
// Task: TASK-0558 AC-02
func TestPrepareDataTargets(t *testing.T) {
	server := ids.New(ids.Server)
	a, b, c := mount("/srv/mounts/a", "/home/container/a", true), mount("/srv/mounts/b", "/home/container/b", true), mount("/srv/mounts/c", "/data", true)
	below := mount("/srv/mounts/d", "/home/container/x/y", true)
	above := mount("/srv/mounts/e", "/home/container/x", true)
	outside := mount("relative", "/home/container/z", true)
	specs := []*daemonv1.Mount{a, b, c, below, above, outside}
	at := unmoved(specs...)
	asked := []string{}
	ready := func(target string) bool { asked = append(asked, target); return target == "/home/container/a" }

	k := &fakeKernel{fail: map[string]error{}}
	s := &Stager{cfg: Config{Roots: []string{"/srv/mounts"}, Logger: defaultLogger()}, os: k}
	binds, skipped := s.Prepare(server, specs, at, ready)
	got := reasons(skipped)
	if len(binds) != 1 || binds[0].Target != "/data" || len(asked) != 0 || len(s.DataTargets(specs, at)) != 0 {
		t.Fatalf("without the flag: %v, asked %v", binds, asked)
	}
	for _, m := range []*daemonv1.Mount{a, b, below, above} {
		if got[m.GetMountId()] != ReasonNotAllowed {
			t.Errorf("without the flag %s: %q", m.GetTargetPath(), got[m.GetMountId()])
		}
	}

	s.cfg.DataTargets = true
	if targets := s.DataTargets(specs, at); !slices.Equal(targets, []string{"/home/container/a", "/home/container/b"}) {
		t.Fatalf("targets to prepare %v", targets)
	}
	binds, skipped = s.Prepare(server, specs, at, ready)
	if len(binds) != 2 || binds[0].Target != "/home/container/a" || binds[1].Target != "/data" || !slices.Equal(asked, []string{"/home/container/a", "/home/container/b"}) {
		t.Fatalf("with the flag: %v, asked %v", binds, asked)
	}
	if got = reasons(skipped); len(got) != 4 || got[b.GetMountId()] != ReasonInvalid || got[below.GetMountId()] != ReasonInvalid || got[outside.GetMountId()] != ReasonInvalid {
		t.Fatalf("skipped %v", got)
	}
	if binds, _ = s.Prepare(server, []*daemonv1.Mount{a}, at, nil); len(binds) != 0 {
		t.Fatalf("mounted without anybody vouching for the mount point: %v", binds)
	}
	var none *Stager
	if none.DataTargets(specs, at) != nil {
		t.Fatal("a nil stager has targets")
	}
}

// D16: no --mount-root (the default) skips every mount; a nil stager and a
// failed release of the previous staging skip as well (never mounted).
func TestPrepareWithoutRoots(t *testing.T) {
	server := ids.New(ids.Server)
	m := mount("/srv/mounts/a", "/mnt/a", true)
	k := &fakeKernel{fail: map[string]error{}}
	s := &Stager{cfg: Config{Logger: defaultLogger()}, os: k}
	if binds, skipped := s.Prepare(server, []*daemonv1.Mount{m}, unmoved(m), nil); len(binds) != 0 || reasons(skipped)[m.GetMountId()] != ReasonInvalid || len(k.staged) != 0 {
		t.Fatalf("no roots: %v %v", binds, skipped)
	}
	var none *Stager
	if binds, skipped := none.Prepare(server, []*daemonv1.Mount{m}, unmoved(m), nil); len(binds) != 0 || len(skipped) != 1 {
		t.Fatalf("nil stager: %v %v", binds, skipped)
	}
	if binds, skipped := none.Prepare(server, nil, nil, nil); binds != nil || skipped != nil {
		t.Fatal("nil stager without mounts")
	}
	k.fail["release"] = errors.New("busy")
	s.cfg.Roots = []string{"/srv/mounts"}
	if binds, skipped := s.Prepare(server, []*daemonv1.Mount{m}, unmoved(m), nil); len(binds) != 0 || len(skipped) != 1 || len(k.staged) != 0 {
		t.Fatalf("failed release: %v %v", binds, skipped)
	}
	if binds, skipped := s.Prepare("../etc", []*daemonv1.Mount{m}, unmoved(m), nil); len(binds) != 0 || len(skipped) != 1 {
		t.Fatal("invalid server ID staged")
	}
	dup := &daemonv1.Mount{MountId: m.GetMountId(), SourcePath: "/srv/mounts/b", TargetPath: "/mnt/b"}
	k.fail["release"] = nil
	if _, skipped := s.Prepare(server, []*daemonv1.Mount{{MountId: "../x", SourcePath: "/srv/mounts/a", TargetPath: "/mnt/c"}, m, dup}, unmoved(m, dup), nil); len(skipped) != 2 {
		t.Fatalf("invalid and duplicate IDs: %v", skipped)
	}
}

// Reconcile releases the staging of servers without a running container.
func TestReconcile(t *testing.T) {
	a, b := ids.New(ids.Server), ids.New(ids.Server)
	k := &fakeKernel{names: []string{a, b}}
	s := &Stager{os: k}
	if err := s.Reconcile(func(id string) bool { return id == a }); err != nil || !slices.Equal(k.released, []string{b}) {
		t.Fatal(err, k.released)
	}
	if err := s.Release("not-an-id"); err != nil || len(k.released) != 1 {
		t.Fatal("released an invalid ID")
	}
	if err := s.Release(a); err != nil || !slices.Equal(k.released, []string{b, a}) {
		t.Fatal(err, k.released)
	}
}

func TestNewRefusesBadConfig(t *testing.T) {
	if _, err := New(Config{StagingDir: "relative"}); err == nil {
		t.Fatal("relative staging directory accepted")
	}
	if _, err := New(Config{StagingDir: t.TempDir(), Roots: []string{"/etc"}}); err == nil {
		t.Fatal("/etc accepted as a root")
	}
}

func defaultLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

// Review L3: nested or equal roots are refused.
func TestValidateRootsRefusesNestedRoots(t *testing.T) {
	for _, roots := range [][]string{{"/srv/m", "/srv/m/shared/maps"}, {"/srv/m/a", "/srv/m"}, {"/srv/m", "/srv/m"}} {
		if err := ValidateRoots(roots, nil); err == nil {
			t.Errorf("accepted %v", roots)
		}
	}
	if err := ValidateRoots([]string{"/srv/m", "/srv/mx", "/data/m"}, nil); err != nil {
		t.Fatal(err)
	}
}

// Review L2: only root and the --mount-owner-uid values may own a parent;
// an owner UID that is a container ID is refused.
func TestOwnerRule(t *testing.T) {
	if !ownerAllowed(0, nil) || ownerAllowed(1000, nil) || !ownerAllowed(1000, []uint32{1000}) || ownerAllowed(33, []uint32{1000}) {
		t.Fatal("owner rule")
	}
	id := ContainerIdentity(idmap.IDs{UID: 988, GID: 988}, idmap.Mapping{Remapped: true, UIDBase: 100000, UIDSize: 65536, GIDBase: 100000, GIDSize: 65536})
	for _, owner := range []uint32{988, 100000, 100988} {
		if _, err := New(Config{StagingDir: t.TempDir(), Container: id, Owners: []uint32{owner}}); err == nil {
			t.Errorf("owner %d accepted", owner)
		}
	}
	if _, err := New(Config{StagingDir: t.TempDir(), Container: id, Owners: []uint32{1000}}); err != nil {
		t.Fatal(err)
	}
}

// Review L1: pseudo filesystems by magic number.
func TestPseudoFilesystems(t *testing.T) {
	for _, magic := range []int64{0x9fa0, 0x62656572, 0x63677270, 0x1cd1, 0xcafe4a11, 0x6e736673} {
		if !pseudoFilesystem(magic) {
			t.Errorf("0x%x not refused", magic)
		}
	}
	for _, magic := range []int64{0xef53 /* ext4 */, 0x58465342 /* xfs */, 0x01021994 /* tmpfs */, 0x9123683e /* btrfs */, 0x2fc12fc1 /* zfs */} {
		if pseudoFilesystem(magic) {
			t.Errorf("0x%x refused", magic)
		}
	}
}

// Review L4: D34's filesystem identity beyond st_dev: the superblock
// (btrfs subvolumes share it), the backing device and the ZFS pool.
func TestSameFilesystem(t *testing.T) {
	info := `22 1 0:21 / /sys rw,nosuid shared:7 - sysfs sysfs rw
29 1 259:2 / / rw,relatime shared:1 - ext4 /dev/nvme0n1p2 rw
40 29 0:45 /@servers /var/lib/halvo/servers rw shared:20 - btrfs /dev/sdb rw,subvol=/@servers
41 29 0:45 /@mounts /srv/halvo/mounts rw shared:21 - btrfs /dev/sdb rw,subvol=/@mounts
50 29 0:60 / /srv/tank/data rw - zfs tank/data rw
51 29 0:61 / /srv/tank/servers rw - zfs tank/servers rw
52 29 0:62 / /srv/other rw - zfs other/x rw
60 29 8:33 / /srv/disk rw - xfs /dev/sdc1 rw
61 29 8:33 /sub /srv/disk-bind rw - xfs /dev/sdc1 rw
70 29 0:70 / /tmp rw - tmpfs tmpfs rw
71 29 0:71 / /run rw - tmpfs tmpfs rw
`
	get := func(id uint64) fsMount {
		m, err := findMount(strings.NewReader(info), id)
		if err != nil {
			t.Fatal(id, err)
		}
		return m
	}
	for _, pair := range [][2]uint64{{40, 41}, {50, 51}, {60, 61}, {29, 29}} {
		if !sameFilesystem(get(pair[0]), get(pair[1])) {
			t.Errorf("%v not shared", pair)
		}
	}
	for _, pair := range [][2]uint64{{29, 40}, {50, 52}, {60, 29}, {70, 71}} {
		if sameFilesystem(get(pair[0]), get(pair[1])) {
			t.Errorf("%v shared", pair)
		}
	}
	if _, err := findMount(strings.NewReader(info), 99); err == nil {
		t.Fatal("missing mount found")
	}
	if _, ok := parseMountLine("1 2 3"); ok {
		t.Fatal("short line parsed")
	}
}

// Only the peer group of a mount makes it shared; what it receives from a
// master does not.
//
// Task: TASK-0584 AC-03
func TestMountPeerGroup(t *testing.T) {
	for tags, want := range map[string]string{"": "", "shared:5 ": "5", "master:5 ": "", "shared:7 master:5 ": "7", "master:5 propagate_from:2 ": "", "unbindable ": ""} {
		if m, ok := parseMountLine("71 29 0:71 /halvo /run/halvo rw " + tags + "- tmpfs tmpfs rw"); !ok || m.Shared != want {
			t.Errorf("%q: %v, group %q", tags, ok, m.Shared)
		}
	}
}

// Review L6: Verify reports the binds the container does not see as
// mount_invalid, resolving in /proc/<pid>/root.
func TestVerify(t *testing.T) {
	k := &fakeKernel{fail: map[string]error{"verify:/mnt/b": errors.New("other inode")}}
	s := &Stager{cfg: Config{Roots: []string{"/srv/m"}, StagingDir: "/run/halvo/mounts", Logger: defaultLogger()}, os: k}
	server := ids.New(ids.Server)
	a, b := ids.New(ids.Mount), ids.New(ids.Mount)
	// The binds of a container include the daemon's own, which are no mounts.
	binds := []runtime.Mount{{Source: "/var/lib/halvo/volume", Target: "/home/container"}, {Source: "/run/halvo/mounts/" + server + "/" + a, Target: "/mnt/a"}, {Source: "/run/halvo/mounts/" + server + "/" + b, Target: "/mnt/b"}}
	got := s.Verify(server, 4242, []string{a, b}, binds)
	if len(got) != 1 || got[0].GetMountId() != b || got[0].GetReason() != ReasonInvalid || !slices.Equal(k.verified, []string{"/proc/4242/root"}) {
		t.Fatalf("verify %v %v", got, k.verified)
	}
	if s.Verify(server, 0, []string{a, b}, binds) != nil || s.Verify(server, 1, nil, binds[:1]) != nil || len(k.verified) != 1 {
		t.Fatal("verified without a process or binds")
	}
}

// The user of a rootless Docker is the containers' root, so what it may read or
// write counts as well.
//
// Task: TASK-0585 AC-02
func TestAttackRootlessContainerIdentity(t *testing.T) {
	m, err := idmap.Rootless("0 995 1\n1 300000 65536\n", "0 994 1\n1 300000 65536\n")
	if err != nil {
		t.Fatal(err)
	}
	id := ContainerIdentity(idmap.IDs{UID: 988, GID: 988}, m)
	covers := func(ranges []IDRange, want uint64) bool {
		return slices.ContainsFunc(ranges, func(r IDRange) bool { return want >= r.First && want-r.First < r.Size })
	}
	for _, uid := range []uint64{995, 300000, 300987, 365535} {
		if !covers(id.UIDs, uid) {
			t.Errorf("the containers are UID %d: %+v", uid, id.UIDs)
		}
	}
	if !covers(id.GIDs, 994) || covers(id.UIDs, 0) {
		t.Errorf("%+v", id)
	}
}
