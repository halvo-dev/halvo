package main

import (
	"archive/tar"
	"bytes"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/binaries"
)

// debianImage is the Debian 13 image already pinned for the e2e node
// (test/e2e/node/Dockerfile); the install test reuses it, no new image.
const debianImage = "debian@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2"

// buildTestDebs builds both packages for amd64 from dummy binaries.
func buildTestDebs(t *testing.T) map[string][]byte {
	t.Helper()
	bins := t.TempDir()
	for _, c := range commands {
		writeFile(t, filepath.Join(bins, c), "#!/bin/sh\necho "+c+"\n")
	}
	backup, _ := fakeBackupBinaries(t, []string{"amd64"})
	specs, err := debSpecs(repoRoot, bins, filepath.Join(backup, "linux_amd64"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	epoch := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for _, s := range specs {
		data, err := buildDeb(s, "1.2.0", "amd64", epoch, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		again, err := buildDeb(s, "1.2.0", "amd64", epoch, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, again) {
			t.Fatalf("%s: two builds differ", s.Name)
		}
		out[s.Name] = data
	}
	return out
}

func parseTestDeb(t *testing.T, data []byte) *debPackage {
	t.Helper()
	d, err := readDeb(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func controlField(control []byte, field string) string {
	m := regexp.MustCompile(`(?m)^` + field + `: (.*)$`).FindSubmatch(control)
	if m == nil {
		return ""
	}
	return string(m[1])
}

// AC-03 (.deb contents), D6, D31: the packages hold exactly the binaries,
// the backup executables, the units, the env templates and the license, with
// root ownership and fixed modes; the control files name the dependencies.
// AC: SPEC-0012 AC-03
func TestDebContents(t *testing.T) {
	t.Parallel()
	debs := buildTestDebs(t)
	want := map[string]map[string]int64{
		"halvo": {
			"/usr/bin/halvo": 0o755, "/usr/lib/halvo/bin/restic": 0o755, "/usr/lib/halvo/bin/rest-server": 0o755, "/usr/lib/halvo/bin/rclone": 0o755,
			"/usr/lib/systemd/system/halvo.service": 0o644, "/usr/lib/systemd/system/halvo-update.path": 0o644,
			"/usr/lib/systemd/system/halvo-update.service": 0o644, "/usr/lib/systemd/system/halvo-update-recover.service": 0o644,
			"/usr/lib/systemd/system/halvo-backup-gateway@.service": 0o644, "/usr/lib/systemd/system/halvo-backup-gateway-proxy@.service": 0o644,
			"/usr/lib/systemd/system/halvo-gateway.path": 0o644, "/usr/lib/systemd/system/halvo-gateway.service": 0o644,
			"/usr/share/halvo/halvo.env": 0o644, "/usr/share/halvo/update.env": 0o644,
			"/usr/share/doc/halvo/copyright": 0o644, "/usr/share/doc/halvo/rclone.NOTICE.0": 0o644, "/usr/share/doc/halvo/rest-server.NOTICE.0": 0o644,
			"/usr/share/doc/halvo/restic-license.txt": 0o644,
		},
		"halvod": {
			"/usr/bin/halvod": 0o755, "/usr/lib/halvo/restic": 0o755, "/usr/lib/systemd/system/halvod.service": 0o644,
			"/usr/share/halvod/halvod.env": 0o644, "/usr/share/doc/halvod/copyright": 0o644,
			"/usr/share/doc/halvod/restic-license.txt": 0o644,
		},
	}
	for name, files := range want {
		d := parseTestDeb(t, debs[name])
		if !slices.Equal(d.Members, []string{"debian-binary", "control.tar.gz", "data.tar.zst"}) {
			t.Fatalf("%s members %v", name, d.Members)
		}
		var got []string
		for p, e := range d.Data {
			if e.Type != tar.TypeReg {
				continue
			}
			got = append(got, p)
			if e.UID != 0 || e.GID != 0 {
				t.Errorf("%s %s owner %d:%d", name, p, e.UID, e.GID)
			}
			if m, ok := files[p]; ok && e.Mode&0o7777 != m {
				t.Errorf("%s %s mode %o, want %o", name, p, e.Mode, m)
			}
		}
		slices.Sort(got)
		var wantPaths []string
		for p := range files {
			wantPaths = append(wantPaths, p)
		}
		slices.Sort(wantPaths)
		if !slices.Equal(got, wantPaths) {
			t.Errorf("%s files\n got %v\nwant %v", name, got, wantPaths)
		}
		c := d.Control["control"]
		if controlField(c, "Package") != name || controlField(c, "Version") != "1.2.0" || controlField(c, "Architecture") != "amd64" {
			t.Errorf("%s control:\n%s", name, c)
		}
		for _, s := range []string{"postinst", "prerm", "postrm"} {
			if !bytes.HasPrefix(d.Control[s], []byte("#!/bin/sh\n")) || bytes.Contains(d.Control[s], []byte("#@COMMON@")) {
				t.Errorf("%s %s is not a complete script", name, s)
			}
		}
		if _, ok := d.Control["conffiles"]; ok {
			t.Errorf("%s has conffiles: operator configuration is created by postinst, never shipped", name)
		}
	}
	panel := controlField(parseTestDeb(t, debs["halvo"]).Control["control"], "Depends")
	daemon := controlField(parseTestDeb(t, debs["halvod"]).Control["control"], "Depends")
	if !strings.Contains(panel, "postgresql-client-18 | postgresql-client (>= 18)") || !strings.Contains(daemon, "nftables") {
		t.Errorf("Depends: panel %q, daemon %q", panel, daemon)
	}
}

// Both packages contain the binary of restic, whose license requires its text
// next to it.
// Task: TASK-0701 AC-03
func TestDebResticLicense(t *testing.T) {
	t.Parallel()
	debs := buildTestDebs(t)
	for name, binary := range map[string]string{"halvo": "/usr/lib/halvo/bin/restic", "halvod": "/usr/lib/halvo/restic"} {
		d := parseTestDeb(t, debs[name])
		if _, ok := d.Data[binary]; !ok {
			t.Errorf("%s has no %s", name, binary)
		}
		text := string(d.Data["/usr/share/doc/"+name+"/restic-license.txt"].Data)
		for _, want := range []string{"BSD 2-Clause License", "Alexander Neumann", "Redistributions in binary form"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the license text of restic lacks %q", name, want)
			}
		}
	}
}

// The panel's package ships the license text of rest-server, which comes from
// the pinned archive of the project (TASK-0706).
func TestDebRestServerLicense(t *testing.T) {
	t.Parallel()
	d := parseTestDeb(t, buildTestDebs(t)["halvo"])
	if _, ok := d.Data["/usr/lib/halvo/bin/rest-server"]; !ok {
		t.Error("the package has no rest-server")
	}
	if got := string(d.Data["/usr/share/doc/halvo/rest-server.NOTICE.0"].Data); got != "rest-server license\n" {
		t.Errorf("the license text is %q", got)
	}
	pins, err := binaries.Pins()
	if err != nil {
		t.Fatal(err)
	}
	for platform, a := range pins["rest-server"].Assets {
		if len(a.Notices) != 1 || path.Base(a.Notices[0]) != "LICENSE" {
			t.Errorf("%s: the pinned archive gives %q, want its LICENSE", platform, a.Notices)
		}
	}
}

// TASK-0113 AC-7 (SPEC-0011 D38, SPEC-0012 D42, D43): halvod's unit has no
// private mount namespace or read-only system; the panel reads halvo.env and
// its secrets only through LoadCredential= (never the owner database URL);
// the root helper never reads halvo.env; postinst never overwrites
// halvo.env, update.env, halvod.env or the master key, and an upgrade
// restarts nothing (the update helpers restart, D11, D16).
// AC: SPEC-0012 AC-03
func TestUnitsAndMaintainerScripts(t *testing.T) {
	t.Parallel()
	debs := buildTestDebs(t)
	panel, daemon := parseTestDeb(t, debs["halvo"]), parseTestDeb(t, debs["halvod"])
	// Units and scripts without their comments.
	code := func(b []byte) string {
		var keep []string
		for _, l := range strings.Split(string(b), "\n") {
			if t := strings.TrimSpace(l); !strings.HasPrefix(t, "#") || strings.HasPrefix(t, "#!") {
				keep = append(keep, l)
			}
		}
		return strings.Join(keep, "\n")
	}
	unit := func(d *debPackage, name string) string { return code(d.Data["/usr/lib/systemd/system/"+name].Data) }
	directive := func(u, key string) []string {
		var out []string
		for _, l := range strings.Split(u, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), key+"="); ok {
				out = append(out, v)
			}
		}
		return out
	}
	halvod := unit(daemon, "halvod.service")
	for _, k := range []string{"PrivateMounts", "ProtectSystem", "ReadWritePaths", "PrivateTmp", "ProtectHome", "MountFlags"} {
		if v := directive(halvod, k); len(v) > 0 {
			t.Errorf("halvod.service sets %s=%v (SPEC-0011 D38: host mount namespace)", k, v)
		}
	}
	// SPEC-0012 D53: the daemon's state root /var/lib/halvod (0700 root) comes
	// from postinst; StateDirectory= would reset its mode at every start. The
	// halvod package never touches the panel's /var/lib/halvo.
	for _, k := range []string{"StateDirectory", "StateDirectoryMode"} {
		if v := directive(halvod, k); len(v) > 0 {
			t.Errorf("halvod.service sets %s=%v (D53: postinst owns /var/lib/halvod)", k, v)
		}
	}
	if !strings.Contains(code(daemon.Control["postinst"]), "\nhalvo_root_dir /var/lib/halvod 0700\n") {
		t.Error("halvod postinst does not create /var/lib/halvod 0700 root")
	}
	panelRoot := regexp.MustCompile(`/var/lib/halvo([^a-z-]|$)`)
	for _, s := range []string{"postinst", "prerm", "postrm"} {
		if m := panelRoot.FindString(code(daemon.Control[s])); m != "" {
			t.Errorf("halvod %s touches the panel's /var/lib/halvo (D53): %q", s, m)
		}
	}
	if !strings.Contains(string(daemon.Data["/usr/share/halvod/halvod.env"].Data), "# HALVOD_SERVERS_DIR=/var/lib/halvod/servers\n") {
		t.Error("halvod.env does not show the D53 servers default")
	}
	if !slices.Equal(directive(halvod, "EnvironmentFile"), []string{"/etc/halvo/halvod.env"}) || !slices.Equal(directive(halvod, "User"), []string{"root"}) {
		t.Errorf("halvod.service:\n%s", halvod)
	}
	svc := unit(panel, "halvo.service")
	if !slices.Equal(directive(svc, "EnvironmentFile"), []string{"/etc/halvo/halvo.env"}) {
		t.Errorf("halvo.service EnvironmentFile %v", directive(svc, "EnvironmentFile"))
	}
	creds := directive(svc, "LoadCredential")
	// TASK-0114 F7: the master key and the runtime URL, never the owner URL.
	if !slices.Equal(creds, []string{"master.key:/etc/halvo/credentials/master.key", "database-url:/etc/halvo/credentials/database-url"}) {
		t.Errorf("halvo.service LoadCredential %v", creds)
	}
	if strings.Contains(svc, "database-owner-url") || !slices.Contains(directive(svc, "Environment"), "HALVO_MASTER_KEY_FILE=%d/master.key") || !slices.Equal(directive(svc, "User"), []string{"halvo"}) {
		t.Errorf("halvo.service:\n%s", svc)
	}
	helper := unit(panel, "halvo-update.service")
	if strings.Contains(helper, "EnvironmentFile") || !slices.Equal(directive(helper, "ExecStart"), []string{"/usr/bin/halvo update apply"}) || !slices.Equal(directive(helper, "User"), []string{"root"}) {
		t.Errorf("halvo-update.service:\n%s", helper)
	}
	// D50: /var/lib/halvo-update root 0755.
	if !slices.Equal(directive(helper, "StateDirectory"), []string{"halvo-update"}) || !slices.Equal(directive(helper, "StateDirectoryMode"), []string{"0755"}) {
		t.Errorf("halvo-update.service does not provision /var/lib/halvo-update 0755")
	}
	if !slices.Equal(directive(svc, "ProtectSystem"), []string{"strict"}) || !slices.Equal(directive(svc, "ReadWritePaths"), []string{"/var/lib/halvo /var/log/halvo -/srv/halvo-backups /var/lib/halvo/backup-targets"}) {
		t.Errorf("halvo.service hardening: %v %v", directive(svc, "ProtectSystem"), directive(svc, "ReadWritePaths"))
	}
	// TASK-0114 forward note: a boot-time helper run recovers an
	// interrupted update and picks up a request that existed at boot,
	// without ordering itself before the panel it restarts.
	recoverUnit := unit(panel, "halvo-update-recover.service")
	if !slices.Equal(directive(recoverUnit, "ExecStart"), []string{"/usr/bin/halvo update apply"}) || !slices.Equal(directive(recoverUnit, "User"), []string{"root"}) ||
		!slices.Equal(directive(recoverUnit, "Type"), []string{"oneshot"}) || !slices.Equal(directive(recoverUnit, "WantedBy"), []string{"multi-user.target"}) ||
		strings.Contains(recoverUnit, "EnvironmentFile") || strings.Contains(recoverUnit, "Before=") || strings.Contains(recoverUnit, "halvo.service") {
		t.Errorf("halvo-update-recover.service:\n%s", recoverUnit)
	}
	if !slices.Equal(directive(unit(panel, "halvo-update.path"), "Unit"), []string{"halvo-update.service"}) {
		t.Errorf("halvo-update.path does not start the helper")
	}
	gatewayUnits(t, panel, unit, directive, code)
	write := regexp.MustCompile(`>\s*/etc/halvo/(halvo|update|halvod)\.env|cp [^\n]*/etc/halvo/|mv [^\n]*/etc/halvo/`)
	for name, d := range map[string]*debPackage{"halvo": panel, "halvod": daemon} {
		for _, s := range []string{"postinst", "prerm", "postrm"} {
			body := code(d.Control[s])
			if m := write.FindString(body); m != "" {
				t.Errorf("%s %s writes operator configuration directly: %q", name, s, m)
			}
			if regexp.MustCompile(`systemctl[^\n]*\b(restart|try-restart|reload-or-restart|condrestart)\b|deb-systemd-invoke`).MatchString(body) {
				t.Errorf("%s %s restarts a service (the update helpers restart, D11, D16)", name, s)
			}
			if strings.Contains(body, "/var/lib/halvo-update") {
				t.Errorf("%s %s touches the root helper's directory (it creates it itself, D29)", name, s)
			}
		}
	}
	for _, f := range []string{"/etc/halvo/halvo.env 0640 root halvo", "/etc/halvo/update.env 0600 root root"} {
		if !strings.Contains(string(panel.Control["postinst"]), "halvo_once /usr/share/halvo/"+filepath.Base(strings.Fields(f)[0])+" "+f) {
			t.Errorf("halvo postinst does not create %s only once", f)
		}
	}
	if !strings.Contains(string(daemon.Control["postinst"]), "halvo_once /usr/share/halvod/halvod.env /etc/halvo/halvod.env 0600 root root") {
		t.Error("halvod postinst does not create halvod.env only once")
	}
}

// D42, D18: installing the packages in Debian 13 creates the user, the
// directories with their owners and modes, the env files and the master key;
// a re-install (dpkg configure with the old version, the upgrade path) keeps
// an edited halvo.env, update.env, halvod.env and the master key; purge
// keeps configuration and data.
func TestDebInstallKeepsOperatorConfiguration(t *testing.T) {
	t.Parallel()
	debs := buildTestDebs(t)
	dir := t.TempDir()
	for name, data := range debs {
		if err := os.WriteFile(filepath.Join(dir, name+".deb"), data, 0o644); err != nil { //nolint:gosec // test or public release file
			t.Fatal(err)
		}
	}
	script := `set -eu
inst() { dpkg -i --force-depends "$@" >/tmp/dpkg.log 2>&1 || { cat /tmp/dpkg.log; exit 1; }; }
inst /pkg/halvo.deb /pkg/halvod.deb
id -u halvo >/dev/null
stat -c '%a %U:%G %n' /etc/halvo /etc/halvo/credentials /etc/halvo/credentials/master.key /etc/halvo/halvo.env \
  /etc/halvo/update.env /etc/halvo/halvod.env /etc/halvo/backup-gateways /var/lib/halvo /var/lib/halvo/update-requests /var/lib/halvo/gateway-spool /var/lib/halvo/gateway-spool/requests /var/lib/halvo/gateway-spool/tmp /var/lib/halvo/gateway-spool/quarantine /var/lib/halvo/backup-targets /srv/halvo-backups /var/lib/halvo/update-index /var/lib/halvo/panel /var/lib/halvo/acme /var/lib/halvo/tls /var/log/halvo \
  /var/lib/halvod
test "$(wc -c < /etc/halvo/credentials/master.key)" -eq 32
echo 'HALVO_LISTEN=:9443' > /etc/halvo/halvo.env
echo 'HALVO_UPDATE_BASE_URL=https://example.invalid/r' > /etc/halvo/update.env
echo 'HALVOD_ARGS=--release-url https://example.invalid/r' > /etc/halvo/halvod.env
before="$(sha256sum /etc/halvo/credentials/master.key)"
inst /pkg/halvo.deb /pkg/halvod.deb
test "$before" = "$(sha256sum /etc/halvo/credentials/master.key)" && echo master-key-kept
cat /etc/halvo/halvo.env /etc/halvo/update.env /etc/halvo/halvod.env
dpkg --purge halvo halvod >/tmp/dpkg.log 2>&1 || { cat /tmp/dpkg.log; exit 1; }
test -f /etc/halvo/halvo.env && test -f /etc/halvo/credentials/master.key && test -d /var/lib/halvo && test -d /var/lib/halvod && echo purge-kept-data
`
	cmd := exec.CommandContext(t.Context(), "docker", "run", "--rm", "--platform", "linux/amd64", "--network", "none", //nolint:gosec // fixed program, generated arguments
		"-v", dir+":/pkg:ro", debianImage, "sh", "-c", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	for _, want := range []string{
		"755 root:root /etc/halvo\n", "700 root:root /etc/halvo/credentials\n", "600 root:root /etc/halvo/credentials/master.key\n",
		"640 root:halvo /etc/halvo/halvo.env\n", "600 root:root /etc/halvo/update.env\n", "600 root:root /etc/halvo/halvod.env\n",
		"750 root:halvo /etc/halvo/backup-gateways\n", "755 root:root /var/lib/halvo/gateway-spool\n", "750 halvo:halvo /var/lib/halvo/gateway-spool/requests\n",
		"700 halvo:halvo /var/lib/halvo/gateway-spool/tmp\n", "700 root:root /var/lib/halvo/gateway-spool/quarantine\n", "755 root:root /var/lib/halvo/backup-targets\n", "755 root:root /srv/halvo-backups\n",
		"755 root:root /var/lib/halvo\n", "750 halvo:halvo /var/lib/halvo/update-requests\n", "700 halvo:halvo /var/lib/halvo/update-index\n", "700 halvo:halvo /var/lib/halvo/panel\n",
		"700 halvo:halvo /var/lib/halvo/acme\n", "700 halvo:halvo /var/lib/halvo/tls\n",
		"700 halvo:halvo /var/log/halvo\n", "700 root:root /var/lib/halvod\n", "master-key-kept\n",
		"HALVO_LISTEN=:9443\nHALVO_UPDATE_BASE_URL=https://example.invalid/r\nHALVOD_ARGS=--release-url https://example.invalid/r\n",
		"purge-kept-data\n",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("container output lacks %q:\n%s", want, out)
		}
	}
}

// Review F9, F10, F11: with systemd present (a fake systemctl that logs),
// install enables the units, an upgrade keeps the operator's choice, remove
// and install again enables them again; /var/lib/halvo may be a root-owned
// symbolic link to another disk; a failed configuration write fails the
// install instead of passing silently.
func TestDebLifecycleWithSystemd(t *testing.T) {
	t.Parallel()
	debs := buildTestDebs(t)
	dir := t.TempDir()
	for name, data := range debs {
		if err := os.WriteFile(filepath.Join(dir, name+".deb"), data, 0o644); err != nil { //nolint:gosec // test file
			t.Fatal(err)
		}
	}
	script := `set -eu
mkdir -p /run/systemd/system /data/halvo
ln -s /data/halvo /var/lib/halvo
printf '#!/bin/sh\necho "systemctl $*" >> /tmp/systemctl.log\n' > /usr/local/bin/systemctl
chmod 0755 /usr/local/bin/systemctl
inst() { dpkg -i --force-depends "$@" >/tmp/dpkg.log 2>&1 || { cat /tmp/dpkg.log; exit 1; }; }
inst /pkg/halvo.deb /pkg/halvod.deb
echo "--- upgrade"  >> /tmp/systemctl.log
inst /pkg/halvo.deb /pkg/halvod.deb
echo "--- remove" >> /tmp/systemctl.log
dpkg -r halvo halvod >/tmp/dpkg.log 2>&1 || { cat /tmp/dpkg.log; exit 1; }
echo "--- install again" >> /tmp/systemctl.log
inst /pkg/halvo.deb /pkg/halvod.deb
cat /tmp/systemctl.log
test -L /var/lib/halvo && test -d /data/halvo/update-requests && echo symlink-kept
echo "--- failing link"
dpkg -P halvo >/dev/null 2>&1
rm -f /etc/halvo/halvo.env
printf '#!/bin/sh\nexit 1\n' > /usr/local/bin/ln
chmod 0755 /usr/local/bin/ln
if dpkg -i --force-depends /pkg/halvo.deb >/tmp/dpkg.log 2>&1; then
  if [ -e /etc/halvo/halvo.env ]; then echo write-possible; else echo silently-missing; fi
else
  grep -o 'could not create [^ ]*' /tmp/dpkg.log | head -1
fi
`
	cmd := exec.CommandContext(t.Context(), "docker", "run", "--rm", "--platform", "linux/amd64", "--network", "none", //nolint:gosec // test file
		"-v", dir+":/pkg:ro", debianImage, "sh", "-c", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	log := string(out)
	sections := strings.Split(log, "--- ")
	count := func(s, w string) int { return strings.Count(s, w) }
	if len(sections) < 4 {
		t.Fatalf("output:\n%s", log)
	}
	first, upgrade, removed, again := sections[0], sections[1], sections[2], sections[3]
	if count(first, "enable halvo.service halvo-update.path halvo-update-recover.service\n") != 1 || count(first, "enable halvo-gateway.path") != 1 || count(first, "enable halvod.service") != 1 {
		t.Errorf("fresh install does not enable the units:\n%s", first)
	}
	if strings.Contains(upgrade, "enable") || strings.Contains(upgrade, "restart") {
		t.Errorf("upgrade enables or restarts:\n%s", upgrade)
	}
	if !strings.Contains(removed, "disable") {
		t.Errorf("remove does not disable:\n%s", removed)
	}
	// SPEC-0012 D55: remove stops the gateway helper's path unit and every
	// gateway instance.
	// Review R4: path and panel, then the helper, then the instances.
	path, helper, instances := strings.Index(removed, "stop halvo-gateway.path"), strings.Index(removed, "stop halvo-gateway.service"),
		strings.Index(removed, "stop halvo-backup-gateway-proxy@*.service halvo-backup-gateway@*.service")
	if path < 0 || helper < path || instances < helper {
		t.Errorf("remove does not stop path, helper and instances in order:\n%s", removed)
	}
	if !strings.Contains(first, "start halvo-update.path\n") || !strings.Contains(first, "start halvo-gateway.path\n") || strings.Contains(first, "halvo-backup-gateway@") {
		t.Errorf("install does not start only the path units:\n%s", first)
	}
	if count(again, "enable halvo.service halvo-update.path halvo-update-recover.service\n") != 1 || count(again, "enable halvo-gateway.path") != 1 || count(again, "enable halvod.service") != 1 {
		t.Errorf("install after remove does not enable the units again:\n%s", again)
	}
	if !strings.Contains(log, "symlink-kept") {
		t.Errorf("a root-owned /var/lib/halvo symlink was not accepted:\n%s", log)
	}
	if !strings.Contains(sections[len(sections)-1], "could not create /etc/halvo/halvo.env") {
		t.Errorf("a failed configuration write passed silently:\n%s", log)
	}
}

// SPEC-0012 D55 (TASK-0157 F3): the gateway units run as halvo with the
// panel's hardening and ProtectSystem=strict; the proxy alone may bind low
// ports; the root helper starts on a request, reads only the runtime
// database URL credential and never halvo.env; nothing enables an instance.
func gatewayUnits(t *testing.T, panel *debPackage, unit func(*debPackage, string) string, directive func(string, string) []string, code func([]byte) string) {
	t.Helper()
	upstream, proxy := unit(panel, "halvo-backup-gateway@.service"), unit(panel, "halvo-backup-gateway-proxy@.service")
	svc := unit(panel, "halvo.service")
	shared := []string{"NoNewPrivileges", "PrivateTmp", "PrivateDevices", "ProtectHome", "ProtectKernelTunables", "ProtectKernelModules", "ProtectKernelLogs",
		"ProtectControlGroups", "ProtectClock", "ProtectHostname", "RestrictSUIDSGID", "RestrictRealtime", "RestrictNamespaces", "LockPersonality",
		"SystemCallArchitectures", "RestrictAddressFamilies", "UMask"}
	for name, u := range map[string]string{"halvo-backup-gateway@.service": upstream, "halvo-backup-gateway-proxy@.service": proxy} {
		if !slices.Equal(directive(u, "User"), []string{"halvo"}) || !slices.Equal(directive(u, "Group"), []string{"halvo"}) || !slices.Equal(directive(u, "ProtectSystem"), []string{"strict"}) {
			t.Errorf("%s user or ProtectSystem:\n%s", name, u)
		}
		for _, k := range shared {
			if !slices.Equal(directive(u, k), directive(svc, k)) {
				t.Errorf("%s %s=%v, halvo.service has %v", name, k, directive(u, k), directive(svc, k))
			}
		}
		for _, k := range []string{"EnvironmentFile", "LoadCredential", "WantedBy"} {
			if v := directive(u, k); len(v) > 0 {
				t.Errorf("%s sets %s=%v", name, k, v)
			}
		}
		if !slices.Equal(directive(u, "ExecReload"), []string{"/bin/kill -HUP $MAINPID"}) {
			t.Errorf("%s ExecReload %v", name, directive(u, "ExecReload"))
		}
		if strings.Contains(u, "Wants=halvo-backup-gateway") || strings.Contains(u, "Requires=") {
			t.Errorf("%s pulls in another gateway unit (only the helper starts them, D55)", name)
		}
	}
	if !slices.Equal(directive(upstream, "ExecStart"), []string{"/usr/bin/halvo backup-gateway-upstream --config /var/lib/halvo/backup-gateways/%i/upstream.json"}) ||
		!slices.Equal(directive(upstream, "ReadWritePaths"), []string{"-/srv/halvo-backups /var/lib/halvo/backup-targets"}) ||
		!slices.Equal(directive(upstream, "RuntimeDirectory"), []string{"halvo-backup-gateway/%i"}) || !slices.Equal(directive(upstream, "RuntimeDirectoryMode"), []string{"0750"}) ||
		!slices.Equal(directive(upstream, "CapabilityBoundingSet"), []string{""}) || !slices.Equal(directive(upstream, "AmbientCapabilities"), []string{""}) {
		t.Errorf("halvo-backup-gateway@.service:\n%s", upstream)
	}
	if !slices.Equal(directive(proxy, "ExecStart"), []string{"/usr/bin/halvo backup-gateway-proxy --config /etc/halvo/backup-gateways/%i/proxy.json"}) ||
		!slices.Equal(directive(proxy, "ReadWritePaths"), []string{"/var/lib/halvo/backup-gateway-state /var/lib/halvo/gateway-spool"}) ||
		!slices.Equal(directive(proxy, "CapabilityBoundingSet"), []string{"CAP_NET_BIND_SERVICE"}) || !slices.Equal(directive(proxy, "AmbientCapabilities"), []string{"CAP_NET_BIND_SERVICE"}) {
		t.Errorf("halvo-backup-gateway-proxy@.service:\n%s", proxy)
	}
	path := unit(panel, "halvo-gateway.path")
	if !slices.Equal(directive(path, "DirectoryNotEmpty"), []string{"/var/lib/halvo/gateway-spool/requests"}) || !slices.Equal(directive(path, "TriggerLimitIntervalSec"), []string{"0"}) || !slices.Equal(directive(path, "Unit"), []string{"halvo-gateway.service"}) ||
		!slices.Equal(directive(path, "WantedBy"), []string{"multi-user.target"}) {
		t.Errorf("halvo-gateway.path:\n%s", path)
	}
	helper := unit(panel, "halvo-gateway.service")
	if !slices.Equal(directive(helper, "ExecStart"), []string{"/usr/bin/halvo backup-gateway-helper"}) || !slices.Equal(directive(helper, "User"), []string{"root"}) ||
		!slices.Equal(directive(helper, "Type"), []string{"oneshot"}) || strings.Contains(helper, "EnvironmentFile") ||
		!slices.Equal(directive(helper, "LoadCredential"), []string{"database-url:/etc/halvo/credentials/database-url"}) ||
		!slices.Equal(directive(helper, "ProtectSystem"), []string{"strict"}) || !slices.Equal(directive(helper, "ReadWritePaths"), []string{"/run/systemd/system /var/lib/halvo/gateway-spool -/srv/halvo-backups /var/lib/halvo/backup-targets"}) ||
		!slices.Equal(directive(helper, "CapabilityBoundingSet"), []string{"CAP_DAC_OVERRIDE CAP_SYS_ADMIN CAP_CHOWN"}) ||
		!slices.Equal(directive(helper, "NoNewPrivileges"), []string{"yes"}) || !slices.Equal(directive(helper, "RuntimeDirectory"), []string{"halvo-gateway"}) ||
		!slices.Equal(directive(helper, "StartLimitIntervalSec"), []string{"0"}) {
		t.Errorf("halvo-gateway.service:\n%s", helper)
	}
	// The panel itself never calls systemctl for the gateways (no polkit,
	// no new dependency) and stays at NoNewPrivileges.
	if !slices.Equal(directive(svc, "NoNewPrivileges"), []string{"yes"}) || strings.Contains(controlField(panel.Control["control"], "Depends"), "polkit") {
		t.Error("halvo.service lost NoNewPrivileges or the package depends on polkit")
	}
	post := code(panel.Control["postinst"])
	for _, want := range []string{"halvo_dir /var/lib/halvo/gateway-spool/requests 0750 halvo halvo\n", "halvo_dir /var/lib/halvo/gateway-spool/tmp 0700 halvo halvo\n",
		"halvo_dir /var/lib/halvo/gateway-spool/quarantine 0700 root root\n", "halvo_dir /etc/halvo/backup-gateways 0750 root halvo\n", "halvo_dir /var/lib/halvo/backup-targets 0755 root root\n", "halvo_dir /srv/halvo-backups 0755 root root\n"} {
		if !strings.Contains(post, want) {
			t.Errorf("halvo postinst lacks %q", want)
		}
	}
	if regexp.MustCompile(`systemctl[^\n]*halvo-backup-gateway`).MatchString(post) {
		t.Error("halvo postinst touches a gateway instance")
	}
}

// Review R2: an upgrade from a release without halvo-gateway.path (the
// pre-D55 maintainer scripts in testdata/pre-gateway, packaged as 1.1.0)
// to this package enables and starts the path unit once; a masked unit
// (permanently or at runtime) stays masked, also on a reinstall; a later
// upgrade does not enable it again.
func TestDebUpgradeActivatesGatewayPath(t *testing.T) {
	t.Parallel()
	debs := buildTestDebs(t)
	bins := t.TempDir()
	for _, c := range commands {
		writeFile(t, filepath.Join(bins, c), "#!/bin/sh\necho "+c+"\n")
	}
	specs, err := debSpecs(repoRoot, bins, "")
	if err != nil {
		t.Fatal(err)
	}
	old := specs[0]
	if old.Name != "halvo" {
		t.Fatalf("first spec is %s", old.Name)
	}
	old.ScriptDir = filepath.Join(repoRoot, "tools", "release", "testdata", "pre-gateway", "halvo")
	old.Files = slices.DeleteFunc(slices.Clone(old.Files), func(f pkgFile) bool { return strings.Contains(f.Dst, "gateway") })
	oldDeb, err := buildDeb(old, "1.1.0", "amd64", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, data := range map[string][]byte{"old.deb": oldDeb, "new.deb": debs["halvo"]} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil { //nolint:gosec // test file
			t.Fatal(err)
		}
	}
	// The fake systemctl logs and answers is-enabled from a state file.
	script := `set -eu
mkdir -p /run/systemd/system
cat > /usr/local/bin/systemctl <<'SH'
#!/bin/sh
echo "systemctl $*" >> /tmp/systemctl.log
state=$(cat "/tmp/state-$2" 2>/dev/null || echo disabled)
if [ "$1" = is-enabled ]; then echo "$state"; fi
# A masked unit cannot be enabled or started, as with systemd.
case "$1:$state" in enable:masked* | start:masked*) exit 1 ;; esac
exit 0
SH
chmod 0755 /usr/local/bin/systemctl
inst() { dpkg -i --force-depends "$@" >/tmp/dpkg.log 2>&1 || { cat /tmp/dpkg.log; exit 1; }; }
inst /pkg/old.deb
echo "--- upgrade" >> /tmp/systemctl.log
inst /pkg/new.deb
echo "--- again" >> /tmp/systemctl.log
inst /pkg/new.deb
echo "--- masked" >> /tmp/systemctl.log
dpkg --purge halvo >/dev/null 2>&1
rm -f /var/lib/halvo/.halvo-gateway-path
inst /pkg/old.deb
echo masked > /tmp/state-halvo-gateway.path
inst /pkg/new.deb
echo "--- runtime" >> /tmp/systemctl.log
dpkg --purge halvo >/dev/null 2>&1
rm -f /var/lib/halvo/.halvo-gateway-path /tmp/state-halvo-gateway.path
inst /pkg/old.deb
echo masked-runtime > /tmp/state-halvo-gateway.path
inst /pkg/new.deb
echo "--- reinstall" >> /tmp/systemctl.log
dpkg -r halvo >/dev/null 2>&1
inst /pkg/new.deb
cat /tmp/systemctl.log
`
	cmd := exec.CommandContext(t.Context(), "docker", "run", "--rm", "--platform", "linux/amd64", "--network", "none", //nolint:gosec // fixed program, test arguments
		"-v", dir+":/pkg:ro", debianImage, "sh", "-c", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	sections := strings.Split(string(out), "--- ")
	if len(sections) != 6 {
		t.Fatalf("output:\n%s", out)
	}
	first, upgrade, again, masked, runtime, reinstall := sections[0], sections[1], sections[2], sections[3], sections[4], sections[5]
	if strings.Contains(first, "halvo-gateway") {
		t.Errorf("the old package knows the gateway path:\n%s", first)
	}
	if !strings.Contains(upgrade, "systemctl enable halvo-gateway.path") || !strings.Contains(upgrade, "systemctl start halvo-gateway.path") {
		t.Errorf("the upgrade does not activate halvo-gateway.path:\n%s", upgrade)
	}
	if strings.Contains(again, "enable") {
		t.Errorf("a second upgrade enables again:\n%s", again)
	}
	// Re-check N2: a runtime mask is respected too, on the introduction
	// upgrade and on a reinstall after remove; the install still succeeds.
	for name, section := range map[string]string{"masked": masked, "runtime": runtime, "reinstall": reinstall} {
		if strings.Contains(section, "enable halvo-gateway.path") || strings.Contains(section, "start halvo-gateway.path") {
			t.Errorf("%s: a masked halvo-gateway.path was activated:\n%s", name, section)
		}
	}
	if !strings.Contains(reinstall, "enable halvo.service halvo-update.path halvo-update-recover.service\n") {
		t.Errorf("the reinstall does not enable the panel units:\n%s", reinstall)
	}
}
