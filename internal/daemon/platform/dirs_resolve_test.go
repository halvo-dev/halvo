package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// linkBase is a directory without symlinks in its path that only its owner
// can write to.
func linkBase(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(base, 0o700); err != nil { //nolint:gosec // a directory needs its execute bit
		t.Fatal(err)
	}
	return base
}

func mkdir(t *testing.T, mode os.FileMode, path ...string) string {
	t.Helper()
	p := filepath.Join(path...)
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func symlink(t *testing.T, target string, path ...string) string {
	t.Helper()
	p := filepath.Join(path...)
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	return p
}

// runConfig is the parsed configuration of halvod run below base.
func runConfig(t *testing.T, base string, args ...string) config.Config {
	t.Helper()
	c, err := config.Parse(append([]string{"run", "--dev", "--listen", "127.0.0.1:0", "--state-dir", filepath.Join(base, "state"), "--servers-dir", filepath.Join(base, "servers"),
		"--backups-dir", filepath.Join(base, "backups"), "--install-log-dir", filepath.Join(base, "logs"), "--update-dir", filepath.Join(base, "update"), "--volume-dir", filepath.Join(base, "volumes")}, args...))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// SPEC-0017 D13: every directory setting may lead through symlinks, also in
// the middle of the path, relative ones and chains; the daemon gets the real
// path, with the part that does not exist yet.
// Task: TASK-0583 AC-04
func TestResolveDirs(t *testing.T) {
	base := linkBase(t)
	data := mkdir(t, 0o700, base, "disk", "halvo")
	for _, name := range []string{"servers", "backups", "logs", "update"} {
		mkdir(t, 0o700, data, name)
	}
	symlink(t, filepath.Join(data, "servers"), base, "servers")
	symlink(t, "disk/../disk/./halvo/backups/", base, "backups")
	symlink(t, "hop", base, "logs")
	symlink(t, filepath.Join(data, "logs"), base, "hop")
	symlink(t, filepath.Join(data, "update"), base, "update")
	symlink(t, data, base, "middle")
	c := runConfig(t, base, "--state-dir", filepath.Join(base, "middle", "state"))
	got, dirs, err := ResolveDirs(c)
	if err != nil {
		t.Fatal(err)
	}
	defer dirs.Close()
	for name, p := range map[string][2]string{
		"state": {got.StateDir, filepath.Join(data, "state")}, "servers": {got.ServersDir, filepath.Join(data, "servers")},
		"backups": {got.BackupsDir, filepath.Join(data, "backups")}, "logs": {got.InstallLogDir, filepath.Join(data, "logs")},
		"update": {got.UpdateDir, filepath.Join(data, "update")}, "volumes": {got.VolumeDir, filepath.Join(base, "volumes")},
	} {
		if p[0] != p[1] {
			t.Errorf("%s: %s, want %s", name, p[0], p[1])
		}
	}
	// Nobody can rename what the daemon's user owns in a sticky directory.
	mkdir(t, os.ModeSticky|0o777, base, "disk")
	if _, again, err := ResolveDirs(c); err != nil {
		t.Errorf("target below a sticky directory: %v", err)
	} else {
		again.Close()
	}
	if len(dirs.Links) != 5 || dirs.Links[1].String() != "--servers-dir "+filepath.Join(base, "servers")+" → "+filepath.Join(data, "servers") {
		t.Errorf("links: %v", dirs.Links)
	}
	if err = requireDirs(got, dirs); err != nil {
		t.Error(err)
	}
	if _, err = os.Lstat(filepath.Join(data, "state")); !os.IsNotExist(err) {
		t.Errorf("the missing directory was created: %v", err)
	}
	// Without a symlink nothing changes.
	plain := runConfig(t, data)
	if got, dirs, err = ResolveDirs(plain); err != nil || len(dirs.Links) != 0 || got.ServersDir != plain.ServersDir || got.StateDir != plain.StateDir {
		t.Fatalf("no symlinks: %+v %v", dirs, err)
	}
	dirs.Close()
}

// SPEC-0017 D13: the links the start refuses, each naming the path. halvod
// run, enroll and the doctor use the same rules.
// Task: TASK-0583 AC-04, negative case 2
func TestRefusedDirLinks(t *testing.T) {
	const server = "srv_01jzzzzzzzzzzzzzzzzzzzzzzz"
	for _, tc := range []struct {
		name string
		// setup prepares base and returns more arguments; want is what the
		// error says, BASE standing for base.
		setup func(t *testing.T, base string) []string
		want  string
	}{
		{"dangling", func(t *testing.T, base string) []string {
			symlink(t, filepath.Join(base, "gone"), base, "servers")
			return nil
		}, "--servers-dir BASE/servers: the symlink BASE/servers leads to BASE/gone, which does not exist"},
		{"nine links", func(t *testing.T, base string) []string {
			mkdir(t, 0o700, base, "real")
			symlink(t, "real", base, "l9")
			for i := 8; i > 1; i-- {
				symlink(t, fmt.Sprintf("l%d", i+1), base, fmt.Sprintf("l%d", i))
			}
			symlink(t, "l2", base, "servers")
			return nil
		}, "more than 8 symlinks (the last one is BASE/l9)"},
		{"loop", func(t *testing.T, base string) []string {
			symlink(t, "servers", base, "servers")
			return nil
		}, "more than 8 symlinks"},
		{"group-writable parent", func(t *testing.T, base string) []string {
			mkdir(t, 0o700, base, "real")
			symlink(t, filepath.Join(base, "real"), mkdir(t, 0o770, base, "open"), "servers")
			return []string{"--servers-dir", filepath.Join(base, "open", "servers")}
		}, "the symlink BASE/open/servers is in a directory that other users can write to (BASE/open, mode 0770; chmod go-w BASE/open"},
		{"target below a group-writable directory", func(t *testing.T, base string) []string {
			mkdir(t, 0o700, base, "open", "disk", "servers")
			mkdir(t, 0o770, base, "open")
			symlink(t, "open/disk/servers", base, "servers")
			return nil
		}, "the symlink BASE/servers leads to BASE/open/disk/servers, but other users could exchange BASE/open/disk, because they can write to BASE/open (mode 0770); run chmod go-w BASE/open"},
		{"missing directory in a sticky target", func(t *testing.T, base string) []string {
			mkdir(t, os.ModeSticky|0o777, base, "tmp")
			symlink(t, "tmp", base, "disk")
			return []string{"--install-log-dir", filepath.Join(base, "disk", "logs")}
		}, "--install-log-dir BASE/disk/logs: the symlink BASE/disk leads to BASE/tmp/logs, but other users could exchange BASE/tmp/logs"},
		{"sticky world-writable parent in the middle of the chain", func(t *testing.T, base string) []string {
			mkdir(t, 0o700, base, "real")
			symlink(t, filepath.Join(base, "real"), mkdir(t, os.ModeSticky|0o777, base, "open"), "hop")
			symlink(t, "open/hop", base, "backups")
			return nil
		}, "--backups-dir BASE/backups: the symlink BASE/open/hop is in a directory that other users can write to (BASE/open, mode 1777"},
		{"a file", func(t *testing.T, base string) []string {
			if err := os.WriteFile(filepath.Join(base, "file"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			symlink(t, "file", base, "logs")
			return nil
		}, "--install-log-dir BASE/logs: BASE/file is not a directory"},
		{"/dev", func(t *testing.T, base string) []string {
			symlink(t, "/dev", base, "servers")
			return nil
		}, "leads through /dev"},
		{"the state in a server", func(t *testing.T, base string) []string {
			mkdir(t, 0o700, base, "servers", server, "data")
			symlink(t, filepath.Join(base, "servers", server, "data"), base, "state")
			return nil
		}, "BASE/servers/" + server + "/data would be inside --servers-dir"},
		{"the update directory in a server", func(t *testing.T, base string) []string {
			symlink(t, mkdir(t, 0o700, base, "servers", server, "data"), base, "update")
			return nil
		}, "would be inside --servers-dir"},
		{"servers around the state", func(t *testing.T, base string) []string {
			mkdir(t, 0o700, base, "disk", "state")
			symlink(t, "disk", base, "servers")
			return []string{"--state-dir", filepath.Join(base, "disk", "state")}
		}, "BASE/disk/state would be inside --servers-dir"},
		{"servers on the state", func(t *testing.T, base string) []string {
			mkdir(t, 0o700, base, "state")
			symlink(t, "state", base, "servers")
			return nil
		}, "--servers-dir needs a directory of its own, not BASE/state"},
		{"servers in the backups", func(t *testing.T, base string) []string {
			mkdir(t, 0o700, base, "backups", "servers")
			symlink(t, "backups/servers", base, "servers")
			return nil
		}, "--servers-dir must be separate from --backups-dir"},
		{"the backups in a mount root", func(t *testing.T, base string) []string {
			mkdir(t, 0o700, base, "mounts", "backups")
			symlink(t, "mounts/backups", base, "backups")
			return []string{"--mount-root", filepath.Join(base, "mounts")}
		}, "--mount-root BASE/mounts is or overlaps a refused directory (BASE/mounts/backups)"},
		{"the state around a mount root", func(t *testing.T, base string) []string {
			mkdir(t, 0o700, base, "data", "mounts")
			symlink(t, "data", base, "state")
			return []string{"--mount-root", filepath.Join(base, "data", "mounts")}
		}, "--state-dir BASE/state → BASE/data; --mount-root BASE/data/mounts is or overlaps a refused directory (BASE/data); choose a dedicated directory"},
		{"the backups in the staging mounts", func(t *testing.T, base string) []string {
			mkdir(t, 0o700, base, "staging", server)
			symlink(t, "staging/"+server, base, "backups")
			return []string{"--mount-staging-dir", filepath.Join(base, "staging")}
		}, "BASE/staging/" + server + " would be inside --mount-staging-dir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := linkBase(t)
			c := runConfig(t, base, tc.setup(t, base)...)
			want := strings.ReplaceAll(tc.want, "BASE", base)
			got, dirs, err := ResolveDirs(c)
			if err == nil || !strings.HasPrefix(err.Error(), "halvod: unsafe directories: ") || !strings.Contains(err.Error(), want) || dirs != nil {
				t.Fatalf("ResolveDirs: %v, want %q", err, want)
			}
			if got.ServersDir != c.ServersDir || got.StateDir != c.StateDir {
				t.Fatalf("a refused configuration was changed: %s", got.ServersDir)
			}
			if err := Run(t.Context(), c); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("halvod run: %v", err)
			}
			if check := directoryCheck(c); check.Status != doctor.Failed || !strings.Contains(check.Detail, want) || check.Fix == "" {
				t.Fatalf("doctor: %+v", check)
			}
		})
	}
}

// SPEC-0017 D13: a link of another user is refused, and so is root's link in
// a directory of another user, who could replace it.
// Task: TASK-0583 AC-04
func TestDirLinkOwner(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Log("run as root, the links below belong to root: TestRefusedDirLinksAsRoot covers the owners")
		return
	}
	base := linkBase(t)
	mkdir(t, 0o700, base, "real")
	link := symlink(t, "real", base, "servers")
	if _, err := RequireStateDir(link); err != nil {
		t.Fatalf("the daemon user's own link: %v", err)
	}
	saved := euid
	t.Cleanup(func() { euid = saved })
	euid = func() int { return 4242 }
	if _, err := RequireStateDir(link); err == nil || !strings.Contains(err.Error(), "the symlink "+link+" is owned by another user") {
		t.Fatalf("a foreign link: %v", err)
	}
}

// SPEC-0017 D13: a link that changes while halvod runs has no effect until
// the next start, and a directory exchanged during the start is noticed.
// Task: TASK-0583 AC-04
func TestDirsArePinned(t *testing.T) {
	base := linkBase(t)
	old, other := mkdir(t, 0o700, base, "old"), mkdir(t, 0o700, base, "new")
	link := symlink(t, old, base, "servers")
	c, dirs, err := ResolveDirs(runConfig(t, base))
	if err != nil {
		t.Fatal(err)
	}
	defer dirs.Close()
	if err = os.Remove(link); err != nil {
		t.Fatal(err)
	}
	symlink(t, other, base, "servers")
	if err = dirs.Unchanged(); err != nil || c.ServersDir != old {
		t.Fatalf("after the link changed: %s %v", c.ServersDir, err)
	}
	if err = requireDirs(c, dirs); err != nil {
		t.Fatal(err)
	}
	next, nextDirs, err := ResolveDirs(runConfig(t, base))
	if err != nil || next.ServersDir != other {
		t.Fatalf("the next start: %s %v", next.ServersDir, err)
	}
	nextDirs.Close()
	// The checked directory itself is exchanged. Its own mode still counts:
	// the check reads the open directory, not the path.
	if err = os.Rename(old, filepath.Join(base, "moved")); err != nil {
		t.Fatal(err)
	}
	mkdir(t, 0o777, old)
	if err = requireDirs(c, dirs); err != nil {
		t.Fatalf("the check followed the path to another directory: %v", err)
	}
	if err = dirs.Unchanged(); err == nil || !strings.Contains(err.Error(), old+" was replaced during the start") {
		t.Fatalf("an exchanged directory: %v", err)
	}
}

// SPEC-0017 D13: the real directory has to pass the checks a directory
// without a symlink has to pass, quota directory included, and halvod doctor
// shows both paths.
// Task: TASK-0583 AC-04
func TestDoctorShowsBothPaths(t *testing.T) {
	saved, savedUnit := openDoctorRuntime, unitSettings
	t.Cleanup(func() { openDoctorRuntime, unitSettings = saved, savedUnit })
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return &fakeDoctorRuntime{}, nil }
	unitSettings = func() map[string]string { return nil }
	base := linkBase(t)
	real := mkdir(t, 0o755, base, "disk", "servers")
	link := symlink(t, real, base, "servers")
	args := []string{"--state-dir", filepath.Join(base, "state"), "--servers-dir", link, "--backups-dir", filepath.Join(base, "backups")}
	checks := doctorChecks(t, args...)
	if ch := checks["directories"]; ch.Status != doctor.OK || !strings.Contains(ch.Detail, "--servers-dir "+link+" → "+real) {
		t.Fatalf("directories: %+v", ch)
	}
	if ch := checks["quota_directories"]; ch.Status != doctor.Failed || !strings.Contains(ch.Detail, fmt.Sprintf("quota directory %q: found mode 0755", real)) {
		t.Fatalf("quota_directories: %+v", ch)
	}
	// The updater's quick doctor names a link that would stop the start.
	if err := os.Chmod(base, 0o770); err != nil { //nolint:gosec // test: other users could replace the link
		t.Fatal(err)
	}
	if ch := doctorChecks(t, append(args, "--quick")...)["directories"]; ch.Status != doctor.Failed || !strings.Contains(ch.Detail, link) {
		t.Fatalf("quick doctor: %+v", ch)
	}
}

// SPEC-0017 D13: a restriction added to halvod.service can forbid the real
// directory although the configured path was allowed. The doctor asks
// systemd and says what to do.
// Task: TASK-0583 AC-04
func TestUnitForbidsTheTarget(t *testing.T) {
	const dir = "/mnt/data/halvo/servers"
	for _, tc := range []struct {
		dir, show, setting string
		hidden             bool
	}{
		{dir, "ProtectSystem=no\nProtectHome=no\nPrivateTmp=no\nReadWritePaths=\nReadOnlyPaths=\nInaccessiblePaths=\nTemporaryFileSystem=\nBindPaths=\n", "", false}, // the installed unit
		{dir, "", "", false},
		{dir, "ProtectSystem=strict\nReadWritePaths=/var/lib/halvod\n", "ProtectSystem=strict", false},
		{dir, "ProtectSystem=strict\nReadWritePaths=/var/lib/halvod -/mnt/data\n", "", false},
		{dir, "ProtectSystem=strict\nReadWritePaths=/mnt/data/halvo/serv\n", "ProtectSystem=strict", false},
		{dir, "ProtectSystem=full\n", "", false},
		{"/usr/halvo", "ProtectSystem=yes\n", "ProtectSystem=yes", false},
		{"/etc/halvo/x", "ProtectSystem=full\n", "ProtectSystem=full", false},
		{dir, "ReadOnlyPaths=/mnt\n", "ReadOnlyPaths=", false},
		{dir, "ReadOnlyPaths=/mnt\nReadWritePaths=/mnt/data\n", "", false},
		{dir, "ReadOnlyPaths=/mnt/data/halvo\nReadWritePaths=/mnt/data\n", "ReadOnlyPaths=", false},
		{dir, "ReadOnlyPaths=/mnt/data\nReadWritePaths=/mnt/data\n", "", false},
		{dir, "InaccessiblePaths=-/mnt/data\nReadWritePaths=" + dir + "\n", "InaccessiblePaths=", true},
		{dir, "TemporaryFileSystem=/mnt:ro\n", "TemporaryFileSystem=", true},
		{dir, "TemporaryFileSystem=/mnt:ro\nBindPaths=/mnt/data:/mnt/data:rbind\n", "", false},
		{"/home/halvo", "ProtectHome=yes\nReadWritePaths=/home/halvo\n", "ProtectHome=yes", true},
		{"/home/halvo", "ProtectHome=read-only\n", "ProtectHome=read-only", false},
		{"/home/halvo", "ProtectHome=read-only\nReadWritePaths=/home/halvo\n", "", false},
		{"/var/tmp/halvo", "PrivateTmp=yes\n", "PrivateTmp=yes", true},
		{"/srv/tmp", "PrivateTmp=yes\nProtectHome=yes\n", "", false},
	} {
		if setting, hidden := unitForbids(parseUnitSettings(tc.show), tc.dir); setting != tc.setting || hidden != tc.hidden {
			t.Errorf("%s with %q: %q %v, want %q %v", tc.dir, tc.show, setting, hidden, tc.setting, tc.hidden)
		}
	}

	saved := unitSettings
	t.Cleanup(func() { unitSettings = saved })
	unitSettings = func() map[string]string {
		return parseUnitSettings("ProtectSystem=strict\nReadWritePaths=/var/lib/halvod\n")
	}
	base := linkBase(t)
	real := mkdir(t, 0o700, base, "disk")
	symlink(t, real, base, "servers")
	check := directoryCheck(runConfig(t, base))
	if check.Status != doctor.Failed || !strings.Contains(check.Detail, " → "+real+", which ProtectSystem=strict in halvod.service forbids") ||
		!strings.Contains(check.Fix, "systemctl edit halvod.service") || !strings.Contains(check.Fix, "ReadWritePaths="+real) {
		t.Fatalf("%+v", check)
	}
	// Only a symlink needs the question: other setups are not judged anew.
	if check = directoryCheck(runConfig(t, real)); check.Status != doctor.OK || check.Detail != "" {
		t.Fatalf("without a symlink: %+v", check)
	}
}

// SPEC-0017 D13: uninstall --purge deletes what the links lead to and says
// which links are left; it refuses links halvod would not start with.
// Task: TASK-0583 AC-04
func TestUninstallThroughLinks(t *testing.T) {
	base := linkBase(t)
	real := mkdir(t, 0o700, base, "disk", "servers")
	link := symlink(t, real, base, "servers")
	c, dirs, err := ResolveDirs(runConfig(t, base))
	if err != nil {
		t.Fatal(err)
	}
	dirs.Close()
	targets, err := purgeTargets(c, filepath.Join(base, "env"), filepath.Join(base, "tls"), filepath.Join(base, "log"))
	if err != nil || len(targets) != 1 || targets[0] != real {
		t.Fatalf("purge targets: %v %v", targets, err)
	}
	if left := danglingLinks(dirs.Links); len(left) != 0 {
		t.Fatalf("dangling before the purge: %v", left)
	}
	if err = os.RemoveAll(real); err != nil {
		t.Fatal(err)
	}
	if left := danglingLinks(dirs.Links); len(left) != 1 || left[0] != link {
		t.Fatalf("dangling after the purge: %v", left)
	}

	// The purge was interrupted there: run again, it takes the rest and says
	// what it does not find.
	saved := openUninstallRuntime
	t.Cleanup(func() { openUninstallRuntime = saved })
	openUninstallRuntime = func(context.Context, config.Config) (Containers, func(), error) {
		return nil, nil, errors.New("no Docker in this test")
	}
	backups := mkdir(t, 0o700, base, "backups")
	c = runConfig(t, base)
	c.Purge = true
	again, dirs, err := resolveDirs(c, true)
	if err != nil {
		t.Fatal(err)
	}
	dirs.Close()
	targets, err = purgeTargets(again, filepath.Join(base, "env"), filepath.Join(base, "tls"), filepath.Join(base, "log"))
	if err != nil || len(targets) != 1 || targets[0] != backups || again.ServersDir != real {
		t.Fatalf("purge targets of the second run: %v %v", targets, err)
	}
	uninstall := func() string {
		var out bytes.Buffer
		if code := UninstallDirs(t.Context(), c, strings.NewReader("purge\n"), &out); code != 1 || !strings.Contains(out.String(), "Nothing was changed") {
			t.Fatalf("exit %d: %s", code, &out)
		}
		return out.String()
	}
	if out := uninstall(); strings.Contains(out, "unsafe directories") || !strings.Contains(out, "--servers-dir "+link+" → "+real+" does not exist, so its data counts as already deleted") ||
		!strings.Contains(out, "kept: the symlink "+link) {
		t.Fatalf("second purge: %s", out)
	}
	// A symlink another user could have made is still refused.
	if err = os.Chmod(base, 0o770); err != nil { //nolint:gosec // test: other users could replace the link
		t.Fatal(err)
	}
	if out := uninstall(); !strings.Contains(out, "refused: halvod: unsafe directories: ") || !strings.Contains(out, link) {
		t.Fatalf("purge through an unsafe link: %s", out)
	}
}

// SPEC-0017 D13: what a link to the install logs, the update directory or the
// ACME cache leads to passes the checks of the other directories. Configured
// without a link such a directory never stopped the start, so there it is a
// warning. The quick doctor of an update finds what would stop the start.
// Task: TASK-0583 AC-04
func TestLinkedDirectoriesAreChecked(t *testing.T) {
	for name, set := range map[string]func(*config.Config, string){
		"--install-log-dir": func(c *config.Config, dir string) { c.InstallLogDir = dir },
		"--update-dir":      func(c *config.Config, dir string) { c.UpdateDir = dir },
		"the ACME cache":    func(c *config.Config, dir string) { c.TLSACMEDir = dir },
	} {
		t.Run(name, func(t *testing.T) {
			base := linkBase(t)
			real := mkdir(t, 0o777, base, "real")
			c := runConfig(t, base)
			want := name + " " + real + " is world-writable (mode 0777)"

			set(&c, symlink(t, "real", base, "link"))
			resolved, dirs, err := ResolveDirs(c)
			if err != nil {
				t.Fatal(err)
			}
			defer dirs.Close()
			if err = requireDirs(resolved, dirs); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("behind a link: %v", err)
			}
			if check := directoryCheck(c); check.Status != doctor.Failed || !strings.Contains(check.Detail, want) {
				t.Errorf("doctor, behind a link: %+v", check)
			}

			set(&c, real)
			resolved, plain, err := ResolveDirs(c)
			if err != nil {
				t.Fatal(err)
			}
			defer plain.Close()
			if err = requireDirs(resolved, plain); err != nil {
				t.Errorf("without a link: %v", err)
			}
			if check := directoryCheck(c); check.Status != doctor.Warning || !strings.Contains(check.Detail, want) {
				t.Errorf("doctor, without a link: %+v", check)
			}
		})
	}
	base := linkBase(t)
	symlink(t, mkdir(t, 0o777, base, "real"), base, "logs")
	args := []string{"--state-dir", filepath.Join(base, "state"), "--servers-dir", filepath.Join(base, "servers"), "--install-log-dir", filepath.Join(base, "logs"), "--quick"}
	if ch := doctorChecks(t, args...)["directories"]; ch.Status != doctor.Failed || !strings.Contains(ch.Detail, "is world-writable") {
		t.Errorf("quick doctor: %+v", ch)
	}
}

// SPEC-0017 D13: the overlap rules hold for the directories, whatever mount
// shows them. A symlink stands for the bind mount here;
// TestBindMountsDoNotHideAnOverlap makes real ones.
// Task: TASK-0583 AC-04
func TestOverlapThroughAMount(t *testing.T) {
	saved := openMountTable
	t.Cleanup(func() { openMountTable = saved })
	const server = "srv_01jzzzzzzzzzzzzzzzzzzzzzzz"
	base := linkBase(t)
	mkdir(t, 0o700, base, "servers", server, "data")
	mkdir(t, 0o700, base, "elsewhere")
	bind := filepath.Join(base, "bind")
	mounts := func(root string) {
		openMountTable = func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("1 0 8:1 / / rw - ext4 /dev/sda1 rw\n2 1 8:1 " + root + " " + bind + " rw - ext4 /dev/sda1 rw\n")), nil
		}
	}
	c := runConfig(t, base)
	check := func(set func(c *config.Config)) error {
		c := c
		set(&c)
		return (&Dirs{}).checkMounts(c)
	}
	backups := func(c *config.Config) { c.BackupsDir = filepath.Join(bind, "backups") }

	symlink(t, filepath.Join(base, "servers", server), bind)
	mounts(filepath.Join(base, "servers", server))
	for name, set := range map[string]func(c *config.Config){
		"inside --servers-dir": func(c *config.Config) { c.StateDir = filepath.Join(bind, "data") },
		// Not created yet: its parent decides.
		bind + "/backups would be inside --servers-dir": backups,
	} {
		if err := check(set); err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "a mount shows the same directory") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := check(func(c *config.Config) {
		c.ServersDir, c.MountRoots = filepath.Join(base, "other"), []string{bind}
		c.BackupsDir = filepath.Join(base, "servers")
	}); err == nil || !strings.Contains(err.Error(), "--mount-root "+bind+" is or overlaps") {
		t.Errorf("a mount root: %v", err)
	}
	if err := check(func(*config.Config) {}); err != nil {
		t.Errorf("no overlap: %v", err)
	}
	// Two exports of an NFS server can look alike in the mount table.
	if err := os.Remove(bind); err != nil {
		t.Fatal(err)
	}
	symlink(t, filepath.Join(base, "elsewhere"), bind)
	if err := check(backups); err != nil {
		t.Errorf("another directory with the same entry in the table: %v", err)
	}
	// Behind a symlink an unreadable table stops the start; without one
	// nothing has changed for the node, so both cases are only a warning.
	openMountTable = func() (io.ReadCloser, error) { return nil, os.ErrPermission }
	if _, dirs, err := ResolveDirs(c); err != nil || dirs.Overlap == "" {
		t.Errorf("without a symlink: %v", err)
	} else {
		dirs.Close()
	}
	if ch := directoryCheck(c); ch.Status != doctor.Warning || !strings.Contains(ch.Detail, "the mount table cannot be read") {
		t.Errorf("doctor: %+v", ch)
	}
	symlink(t, "elsewhere", base, "logs")
	if _, _, err := ResolveDirs(c); err == nil || !strings.Contains(err.Error(), "the mount table cannot be read") {
		t.Errorf("behind a symlink: %v", err)
	}
}

// WithDirs hands the command the real paths and passes its error on.
// Task: TASK-0583 AC-04
func TestWithDirs(t *testing.T) {
	base := linkBase(t)
	real := mkdir(t, 0o700, base, "disk")
	symlink(t, real, base, "update")
	if err := WithDirs(runConfig(t, base), func(c config.Config) error {
		if c.UpdateDir != real {
			t.Errorf("update directory %s", c.UpdateDir)
		}
		return context.Canceled
	}); err != context.Canceled { //nolint:errorlint // passed on unchanged
		t.Fatal(err)
	}
	symlink(t, "gone", base, "state")
	if err := WithDirs(runConfig(t, base), func(config.Config) error { t.Error("ran"); return nil }); err == nil {
		t.Fatal("a refused link was accepted")
	}
}
