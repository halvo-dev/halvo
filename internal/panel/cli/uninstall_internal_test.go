package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/shared/secret"
)

type uninstallCase struct {
	stdin, dbURL string
	// credentials are the files of /etc/halvo/credentials by name.
	credentials map[string]string
	root        bool
	// files are the existing paths (nil: a full panel install, panelHost);
	// lock reports the dpkg lock holder (nil: free).
	files map[string]bool
	lock  func() (int, bool)
	// fail maps a command prefix to its error.
	fail map[string]error
	// pkg is dpkg's state of the halvo package (zero: unknown).
	pkg pkgState
}

// panelHost is every path of a panel install with a node on the same host.
func panelHost() map[string]bool {
	files := map[string]bool{}
	for _, p := range purgeOwnPaths {
		files[p] = true
	}
	for _, n := range append(slices.Clone(panelEtcEntries), "credentials", "credentials/master.key", "credentials/database-url", "halvod.env", "halvod-tls") {
		files[filepath.Join(panelEtcDir, n)] = true
	}
	return files
}

func uninstallRun(t *testing.T, c uninstallCase, args ...string) ([]string, []string, string, error) {
	t.Helper()
	var ran, removed []string
	files := c.files
	if files == nil {
		files = panelHost()
	}
	lock := c.lock
	if lock == nil {
		lock = func() (int, bool) { return 0, false }
	}
	deps := uninstallDeps{
		run: func(_ context.Context, name string, args ...string) error {
			call := name + " " + strings.Join(args, " ")
			ran = append(ran, call)
			for prefix, err := range c.fail {
				if strings.HasPrefix(call, prefix) {
					return err
				}
			}
			return nil
		},
		exists: func(p string) bool { return files[p] },
		readDir: func(dir string) ([]string, error) {
			var names []string
			for p := range files {
				if filepath.Dir(p) == dir {
					names = append(names, filepath.Base(p))
				}
			}
			slices.Sort(names)
			return names, nil
		},
		rmdir:        func(p string) error { ran = append(ran, "rmdir "+p); return nil },
		dpkgLock:     lock,
		sleep:        func(context.Context, time.Duration) {},
		lockWait:     time.Minute,
		packageState: func(context.Context) pkgState { return c.pkg },
		isRoot:       func() bool { return c.root },
		remove:       func(p string) error { removed = append(removed, p); return nil },
		readSecret: func(p string) (secret.Secret, error) {
			if v, ok := c.credentials[strings.TrimPrefix(p, panelCredentials+"/")]; ok && strings.HasPrefix(p, panelCredentials+"/") {
				return secret.New(v), nil
			}
			return secret.Secret{}, os.ErrNotExist
		},
	}
	var out bytes.Buffer
	env := map[string]string{config.EnvDatabaseURL: c.dbURL}
	err := runUninstall(context.Background(), args, IO{Stdin: strings.NewReader(c.stdin), Stdout: &out, Stderr: &out,
		Env: func(k string) string { return env[k] }, Clock: clock.System{}}, deps)
	return ran, removed, out.String(), err
}

// SPEC-0012 D23 (D-SYS-09), review F6: uninstall stops and removes the
// package but keeps /var/lib/halvo, the database and backups; --purge needs
// the typed confirmation, names the database before removing anything
// (from the environment or the installer's credentials in
// /etc/halvo/credentials, SPEC-0014 D5/D52), drops only a local one
// with the logins of its URLs, and never a system database.
func TestUninstallKeepsDataUnlessPurged(t *testing.T) {
	local := "postgres://halvo@127.0.0.1:5432/halvo"
	confirm := PurgeConfirmation + "\n"
	if ran, _, _, err := uninstallRun(t, uninstallCase{dbURL: local}); err == nil || len(ran) != 0 {
		t.Fatalf("not root: %v %v", err, ran)
	}
	ran, removed, out, err := uninstallRun(t, uninstallCase{root: true, dbURL: local})
	if err != nil || len(removed) != 0 || strings.Join(ran, "|") != "systemctl disable --now -- halvo.service|dpkg --remove -- halvo" || !strings.Contains(out, "Kept") {
		t.Fatalf("uninstall: %v %v %v %s", err, ran, removed, out)
	}
	ran, removed, _, err = uninstallRun(t, uninstallCase{root: true, dbURL: local, stdin: "yes\n"}, "--purge")
	if err == nil || len(ran) != 0 || len(removed) != 0 {
		t.Fatalf("purge without the typed confirmation: %v %v %v", err, ran, removed)
	}
	ran, removed, out, err = uninstallRun(t, uninstallCase{root: true, dbURL: local, stdin: confirm}, "--purge")
	all := strings.Join(ran, "|")
	if err != nil || strings.Join(removed, "|") != "/var/lib/halvo|/var/lib/halvo-update|/var/log/halvo|/var/log/halvo-install.log|/etc/halvo/halvo.env|/etc/halvo/update.env|/etc/halvo/backup-gateways|/etc/halvo/credentials" ||
		!strings.Contains(all, "dpkg --purge -- halvo") || !strings.Contains(all, "dropdb --if-exists -- halvo") ||
		!strings.Contains(all, "dropuser --if-exists -- halvo") || !strings.Contains(out, `database "halvo" are deleted`) {
		t.Fatalf("purge: %v %v %v %s", err, ran, removed, out)
	}
	// Without the URL in the environment, the credentials name the
	// database and both logins (key/value DSN for the owner).
	creds := map[string]string{config.CredentialDatabaseURL: "postgres://panel_rt@localhost/panel_db\n",
		config.CredentialOwnerURL: "host=/var/run/postgresql user=panel_own dbname=panel_db\n"}
	ran, _, _, err = uninstallRun(t, uninstallCase{root: true, credentials: creds, stdin: confirm}, "--purge")
	all = strings.Join(ran, "|")
	if err != nil || !strings.Contains(all, "dropdb --if-exists -- panel_db") || !strings.Contains(all, "dropuser --if-exists -- panel_rt") || !strings.Contains(all, "dropuser --if-exists -- panel_own") {
		t.Fatalf("purge from the credentials: %v %v", err, ran)
	}
	// Unknown database or a system database: nothing is removed.
	for name, c := range map[string]uninstallCase{
		"no URL":   {root: true, stdin: confirm},
		"postgres": {root: true, dbURL: "postgres://halvo@127.0.0.1/postgres", stdin: confirm},
		"template": {root: true, dbURL: "postgres://halvo@127.0.0.1/template1", stdin: confirm},
	} {
		ran, removed, _, err := uninstallRun(t, c, "--purge")
		if err == nil || len(ran) != 0 || len(removed) != 0 {
			t.Fatalf("%s: %v %v %v", name, err, ran, removed)
		}
	}
	// A remote database is never dropped, and the output says so.
	ran, _, out, _ = uninstallRun(t, uninstallCase{root: true, dbURL: "postgres://halvo@db.example.com/halvo", stdin: confirm}, "--purge")
	if strings.Contains(strings.Join(ran, "|"), "dropdb") || !strings.Contains(out, "was not touched") {
		t.Fatalf("remote database: %v %s", ran, out)
	}
}

// TASK-0135 review L2: uninstall reads the credentials through
// envfile.ReadSecret: a 0600 file is read (trailing line break removed),
// one readable by others, a symlink and an oversized file are refused.
func TestUninstallCredentialReader(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ok := write("ok", "postgres://u@localhost/db\n", 0o600)
	s, err := defaultUninstall.readSecret(ok)
	if err != nil || strings.TrimRight(s.Reveal(), "\n") != "postgres://u@localhost/db" {
		t.Fatalf("0600 credential: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(ok, link); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{
		"world-readable": write("open", "x", 0o644),
		"oversized":      write("big", strings.Repeat("x", maxCredentialFile+1), 0o600),
		"symlink":        link,
	} {
		if _, err := defaultUninstall.readSecret(p); err == nil {
			t.Errorf("%s credential read", name)
		}
	}
}

// TASK-0263 findings 1 and 4: on a host that also runs a node, the purge
// deletes only the panel's entries of /etc/halvo (the node's env file, TLS
// directory and registry credential stay and are named), removes
// /etc/halvo only once empty, and drops the migrations' roles by exact name
// after the database and before the logins.
func TestUninstallPurgeKeepsTheNodesFiles(t *testing.T) {
	files := panelHost()
	files["/etc/halvo/credentials/registry-auth"] = true
	ran, removed, out, err := uninstallRun(t, uninstallCase{root: true, dbURL: "postgres://halvo@127.0.0.1/halvo", files: files, stdin: PurgeConfirmation + "\n"}, "--purge")
	if err != nil {
		t.Fatalf("purge: %v %s", err, out)
	}
	for _, p := range removed {
		if strings.Contains(p, "halvod") || strings.HasSuffix(p, "registry-auth") || p == "/etc/halvo" || p == "/etc/halvo/credentials" {
			t.Fatalf("the panel purge removed the node's %s: %q", p, removed)
		}
	}
	if !slices.Contains(removed, "/etc/halvo/credentials/master.key") || !slices.Contains(removed, "/etc/halvo/credentials/database-url") {
		t.Fatalf("the panel's credentials stayed: %q", removed)
	}
	if !strings.Contains(out, "Kept for the Halvo node on this host: /etc/halvo/halvod.env, /etc/halvo/halvod-tls, /etc/halvo/credentials/registry-auth.") {
		t.Fatalf("kept files not named before the prompt: %s", out)
	}
	if ran[len(ran)-1] != "rmdir /etc/halvo" {
		t.Fatalf("calls %q", ran)
	}
	var drops []string
	for _, c := range ran {
		if strings.HasPrefix(c, "runuser") {
			drops = append(drops, c[strings.LastIndex(c, " ")+1:])
		}
	}
	if strings.Join(drops, " ") != "halvo halvo_activity_owner halvo_maintenance halvo" {
		t.Fatalf("drop order %q", drops)
	}
	// A remote database: no role is dropped either.
	ran, _, _, err = uninstallRun(t, uninstallCase{root: true, dbURL: "postgres://halvo@db.example.com/halvo", stdin: PurgeConfirmation + "\n"}, "--purge")
	if err != nil || strings.Contains(strings.Join(ran, "|"), "dropuser") {
		t.Fatalf("remote: %v %q", err, ran)
	}
}

// TASK-0263 finding 2: the credentials go last, so a re-run after a
// partial purge still names the database; a re-run after a complete purge
// exits 0, says nothing is left and only purges the package. A panel path
// without any database URL still refuses (F6).
func TestUninstallPurgeRerun(t *testing.T) {
	_, removed, _, err := uninstallRun(t, uninstallCase{root: true, dbURL: "postgres://halvo@localhost/halvo", stdin: PurgeConfirmation + "\n"}, "--purge")
	if err != nil || removed[len(removed)-1] != "/etc/halvo/credentials" {
		t.Fatalf("credentials not last: %v %q", err, removed)
	}
	ran, removed, out, err := uninstallRun(t, uninstallCase{root: true, files: map[string]bool{}}, "--purge")
	if err != nil || len(removed) != 0 || !strings.Contains(out, "Nothing left to purge") || strings.Contains(out, "Type ") ||
		!slices.Contains(ran, "dpkg --purge -- halvo") || strings.Contains(strings.Join(ran, "|"), "runuser") {
		t.Fatalf("complete: %v %q %q %s", err, ran, removed, out)
	}
	ran, removed, _, err = uninstallRun(t, uninstallCase{root: true, files: map[string]bool{"/var/lib/halvo": true}, stdin: PurgeConfirmation + "\n"}, "--purge")
	if err == nil || len(ran) != 0 || len(removed) != 0 {
		t.Fatalf("panel data without a database: %v %q %q", err, ran, removed)
	}
}

// TASK-0283 (TASK-0271 finding 1): a re-run on a purged host runs neither
// systemctl nor dpkg, so no "Failed to disable unit" or dpkg warning reaches
// the operator; its whole output is the one line, and it exits 0. A package
// left with only its configuration files is purged without systemctl.
func TestUninstallPurgeRerunIsQuiet(t *testing.T) {
	const want = "Nothing left to purge: none of the panel's paths exists and no database is configured (set HALVO_DATABASE_URL if a database is left to drop).\n"
	ran, removed, out, err := uninstallRun(t, uninstallCase{root: true, files: map[string]bool{}, pkg: pkgAbsent}, "--purge")
	if err != nil || out != want || len(removed) != 0 || strings.Join(ran, "|") != "rmdir /etc/halvo" {
		t.Fatalf("purged host: %v %q %q %q", err, ran, removed, out)
	}
	ran, _, out, err = uninstallRun(t, uninstallCase{root: true, files: map[string]bool{}, pkg: pkgConfigFiles}, "--purge")
	if err != nil || out != want || strings.Join(ran, "|") != "dpkg --purge -- halvo|rmdir /etc/halvo" {
		t.Fatalf("config files left: %v %q %q", err, ran, out)
	}
	ran, _, _, err = uninstallRun(t, uninstallCase{root: true, files: map[string]bool{}, pkg: pkgInstalled}, "--purge")
	if err != nil || strings.Join(ran, "|") != "systemctl disable --now -- halvo.service|dpkg --purge -- halvo|rmdir /etc/halvo" {
		t.Fatalf("package still installed: %v %q", err, ran)
	}
	// A partial re-run with the package already gone deletes the rest
	// without the package steps.
	files := map[string]bool{"/var/lib/halvo": true}
	ran, removed, out, err = uninstallRun(t, uninstallCase{root: true, files: files, pkg: pkgAbsent, dbURL: "postgres://halvo@localhost/halvo", stdin: PurgeConfirmation + "\n"}, "--purge")
	if err != nil || slices.ContainsFunc(ran, func(c string) bool { return strings.HasPrefix(c, "systemctl") || strings.HasPrefix(c, "dpkg") }) ||
		!slices.Contains(removed, "/var/lib/halvo") || !strings.Contains(out, "are deleted") {
		t.Fatalf("partial re-run: %v %q %q %s", err, ran, removed, out)
	}
}

func TestParsePackageState(t *testing.T) {
	for in, want := range map[string]pkgState{"ii ": pkgInstalled, "iU ": pkgInstalled, "rc ": pkgConfigFiles, "un ": pkgAbsent, "pn ": pkgAbsent, "": pkgUnknown, "i": pkgUnknown} {
		if got := parsePackageState(in); got != want {
			t.Errorf("parsePackageState(%q) = %d, want %d", in, got, want)
		}
	}
}

// TASK-0263 finding 3: dpkg runs once no other package manager holds the
// lock; a lock that stays for lockWait fails with dpkg_locked and deletes
// nothing.
func TestUninstallWaitsForTheDpkgLock(t *testing.T) {
	checks := 0
	ran, _, out, err := uninstallRun(t, uninstallCase{root: true, dbURL: "postgres://halvo@localhost/halvo",
		lock: func() (int, bool) { checks++; return 74031, checks <= 2 }})
	if err != nil || !strings.Contains(out, "pid 74031") || !slices.Contains(ran, "dpkg --remove -- halvo") {
		t.Fatalf("wait: %v %q %s", err, ran, out)
	}
	ran, removed, _, err := uninstallRun(t, uninstallCase{root: true, dbURL: "postgres://halvo@localhost/halvo", stdin: PurgeConfirmation + "\n",
		lock: func() (int, bool) { return 74031, true }}, "--purge")
	if err == nil || !strings.Contains(err.Error(), "(dpkg_locked)") || len(removed) != 0 || strings.Contains(strings.Join(ran, "|"), "dpkg") {
		t.Fatalf("locked: %v %q %q", err, ran, removed)
	}
	// dpkg that lost the race for the lock runs again once it is free.
	checks = 0
	failed := false
	deps := defaultUninstall
	deps.run = func(_ context.Context, name string, _ ...string) error {
		if name == "dpkg" && !failed {
			failed = true
			return errors.New("dpkg frontend lock was locked")
		}
		return nil
	}
	deps.dpkgLock = func() (int, bool) { checks++; return 9, checks == 2 }
	deps.sleep = func(context.Context, time.Duration) {}
	var buf strings.Builder
	if err := runDpkg(t.Context(), deps, &buf, "--purge", "--", "halvo"); err != nil || checks != 3 {
		t.Fatalf("race: %v, %d checks", err, checks)
	}
}

// TASK-0263: the lock holder comes from /proc/locks by inode; a blocked
// waiter holds nothing.
func TestDpkgLockHolder(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(lock)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Skip("no inode numbers")
	}
	table := filepath.Join(dir, "locks")
	content := fmt.Sprintf("1: -> POSIX  ADVISORY  WRITE 5 00:1f:%d 0 EOF\n2: POSIX  ADVISORY  WRITE 6 00:1f:%d 0 EOF\n", st.Ino, st.Ino)
	if err := os.WriteFile(table, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if pid, held := dpkgLockHolder(table, []string{lock}); !held || pid != 6 {
		t.Fatalf("holder %d %v", pid, held)
	}
	if _, held := dpkgLockHolder(table, []string{filepath.Join(dir, "missing")}); held {
		t.Fatal("no lock file, still held")
	}
}
