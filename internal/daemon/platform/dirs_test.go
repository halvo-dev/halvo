package platform

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/halvo/halvo/internal/daemon/accounts"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/store"
)

// checkDirs is the directory check without open descriptors.
func checkDirs(dirs [][2]string) []dirProblem { return (&Dirs{}).check(dirs) }

// modeOwner is the permission bits and owner of path.
func modeOwner(t *testing.T, path string) (os.FileMode, uint32) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no stat_t")
	}
	return info.Mode().Perm(), st.Uid
}

// SPEC-0012 D53: halvod never changes the mode or owner of a directory it
// did not create. An existing 0755 state root (the panel's /var/lib/halvo
// on an all-in-one host) and servers directory keep 0755 through the start's
// directory steps (check, node accounts, store, servers, install logs and
// backups), while missing directories are created 0700. Run as root (the
// VM's halvo_root run) the directories are root-owned.
func TestStartKeepsExistingDirectories(t *testing.T) {
	base := t.TempDir()
	state, servers := filepath.Join(base, "state"), filepath.Join(base, "servers")
	for _, d := range []string{state, servers} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o755); err != nil { //nolint:gosec // test: the panel's 0755 root
			t.Fatal(err)
		}
	}
	c, err := config.Parse([]string{"run", "--dev", "--listen", "127.0.0.1:0", "--state-dir", state, "--servers-dir", servers,
		"--backups-dir", filepath.Join(state, "backups"), "--install-log-dir", filepath.Join(state, "install-logs"), "--volume-dir", filepath.Join(base, "volumes")})
	if err != nil {
		t.Fatal(err)
	}
	_, stateOwner := modeOwner(t, state)
	c, dirs, err := ResolveDirs(c)
	if err != nil {
		t.Fatal(err)
	}
	defer dirs.Close()
	if err = requireDirs(c, dirs); err != nil {
		t.Fatal(err)
	}
	if _, err = accounts.Write(c.StateDir, uint32(c.UID), uint32(c.GID)); err != nil { //nolint:gosec // config bounds the IDs
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), c.StateDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err = ensureDirs(c.ServersDir, c.InstallLogDir); err != nil {
		t.Fatal(err)
	}
	if err = ensureDir(c.BackupsDir); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{state, servers} {
		if mode, owner := modeOwner(t, d); mode != 0o755 || owner != stateOwner {
			t.Fatalf("%s: mode %04o owner %d, want 0755 owner %d", d, mode, owner, stateOwner)
		}
	}
	for _, d := range []string{c.InstallLogDir, c.BackupsDir} {
		if mode, _ := modeOwner(t, d); mode != 0o700 {
			t.Fatalf("%s created with mode %04o, want 0700", d, mode)
		}
	}
	if _, err = os.Stat(c.VolumeDir); !os.IsNotExist(err) {
		t.Fatalf("the deprecated volume directory was created: %v", err)
	}
	// A second start changes nothing either.
	if err = requireDirs(c, dirs); err != nil {
		t.Fatal(err)
	}
}

// SPEC-0012 D53: a group-writable state or servers directory, or the
// group-writable parent a missing one would be created in, is refused by
// halvod run and halvod enroll with the path in the error, and left as it is.
func TestStartRefusesGroupWritableDirectories(t *testing.T) {
	base := t.TempDir()
	group := filepath.Join(base, "group")
	if err := os.Mkdir(group, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(group, 0o775); err != nil { //nolint:gosec // test: an unsafe directory
		t.Fatal(err)
	}
	ok := filepath.Join(base, "ok")
	if err := os.Mkdir(ok, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"state":          {"--state-dir", group, "--servers-dir", filepath.Join(ok, "servers")},
		"servers":        {"--state-dir", ok, "--servers-dir", group},
		"missing state":  {"--state-dir", filepath.Join(group, "halvod"), "--servers-dir", filepath.Join(ok, "servers")},
		"missing server": {"--state-dir", ok, "--servers-dir", filepath.Join(group, "servers")},
	} {
		c, err := config.Parse(append([]string{"run", "--dev", "--listen", "127.0.0.1:0", "--backups-dir", filepath.Join(ok, "backups")}, args...))
		if err != nil {
			t.Fatal(err)
		}
		err = Run(t.Context(), c)
		if err == nil || !strings.Contains(err.Error(), group+" is group-writable") {
			t.Fatalf("%s: Run: %v", name, err)
		}
	}
	_, err := RequireStateDir(group)
	if err == nil || !strings.Contains(err.Error(), "--state-dir "+group+" is group-writable (mode 0775)") {
		t.Fatalf("enroll check: %v", err)
	}
	if _, err = RequireStateDir(ok); err != nil {
		t.Fatal(err)
	}
	if mode, _ := modeOwner(t, group); mode != 0o775 {
		t.Fatalf("a refused directory was changed to %04o", mode)
	}
	for _, d := range []string{filepath.Join(group, "halvod"), filepath.Join(group, "servers")} {
		if _, err = os.Stat(d); !os.IsNotExist(err) {
			t.Fatalf("%s created in a refused parent: %v", d, err)
		}
	}
}
