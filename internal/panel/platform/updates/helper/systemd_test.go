//go:build halvo_systemd

package helper_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"

	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// The halvo_systemd suite (SPEC-0012 AC-04, D36, D47(3); TASK-0114 AC-1):
// a privileged Ubuntu 24.04 container with systemd and PostgreSQL, the real
// halvo binaries (test key build), .deb packages built inside it with
// dpkg-deb, the panel as a systemd service with LoadCredential=, and the
// root helper started by halvo-update.path. Skips count as failures: the
// suite never skips.

type sysbox struct {
	t    *testing.T
	ctx  context.Context
	c    testcontainers.Container
	key  *releasetest.Key
	host string // build directory on the host
	arch string
	pkgs map[string][]byte // version -> .deb bytes
	// n counts schema snapshots; first is the file of the first one.
	n     int
	first string
	now   time.Time
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "..")
}

func (b *sysbox) exec(script string) string {
	b.t.Helper()
	out, code := b.try(script)
	if code != 0 {
		b.t.Fatalf("exit %d: %s\n%s", code, script, out)
	}
	return out
}

func (b *sysbox) try(script string) (string, int) {
	b.t.Helper()
	code, r, err := b.c.Exec(b.ctx, []string{"bash", "-ec", script})
	if err != nil {
		b.t.Fatal(err)
	}
	var out bytes.Buffer
	_, _ = io.Copy(&out, r)
	return strings.TrimSpace(stripMux(out.String())), code
}

// stripMux removes Docker's 8-byte stream headers from exec output.
func stripMux(s string) string {
	b := []byte(s)
	var out []byte
	for len(b) >= 8 && (b[0] == 1 || b[0] == 2) && b[1] == 0 && b[2] == 0 && b[3] == 0 {
		n := int(b[4])<<24 | int(b[5])<<16 | int(b[6])<<8 | int(b[7])
		b = b[8:]
		if n > len(b) {
			n = len(b)
		}
		out = append(out, b[:n]...)
		b = b[n:]
	}
	return string(append(out, b...))
}

func (b *sysbox) copyIn(local, remote string, mode int64) {
	b.t.Helper()
	if err := b.c.CopyFileToContainer(b.ctx, local, remote, mode); err != nil {
		b.t.Fatal(err)
	}
}

func (b *sysbox) copyInBytes(data []byte, remote string, mode int64) {
	b.t.Helper()
	if err := b.c.CopyToContainer(b.ctx, data, remote, mode); err != nil {
		b.t.Fatal(err)
	}
}

func (b *sysbox) readFile(remote string) []byte {
	b.t.Helper()
	r, err := b.c.CopyFileFromContainer(b.ctx, remote)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	data, err := io.ReadAll(r)
	if err != nil {
		b.t.Fatal(err)
	}
	return data
}

// build compiles halvo (or another main package) for the container with the
// test release key through an overlay zz_testkeys.go (never written into
// the tree, D32, D46(5)) and the halvo_e2e test origins of the helper.
func (b *sysbox) build(pkg, out, ver string) string {
	b.t.Helper()
	root := moduleRoot(b.t)
	zz := filepath.Join(b.host, "zz_testkeys.go")
	if err := os.WriteFile(zz, []byte("//go:build halvo_testkeys\n\npackage release\n\nfunc init() { useTestBuildKeys(\""+b.key.PublicKey().String()+"\") }\n"), 0o600); err != nil {
		b.t.Fatal(err)
	}
	overlay, _ := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(root, "internal", "shared", "release", "zz_testkeys.go"): zz}})
	ov := filepath.Join(b.host, "overlay.json")
	if err := os.WriteFile(ov, overlay, 0o600); err != nil {
		b.t.Fatal(err)
	}
	dst := filepath.Join(b.host, out)
	args := []string{"build", "-trimpath", "-overlay", ov, "-tags", "halvo_testkeys,halvo_e2e",
		"-ldflags", "-X github.com/halvo/halvo/internal/shared/version.Version=v" + ver, "-o", dst, pkg}
	cmd := exec.CommandContext(b.ctx, "go", args...) //nolint:gosec // the test's own build of this module
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+b.arch, "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		b.t.Fatalf("go build %s: %v\n%s", pkg, err, out)
	}
	info, err := exec.CommandContext(b.ctx, "go", "version", "-m", dst).CombinedOutput() //nolint:gosec // the binary just built
	if err != nil || !strings.Contains(string(info), "-tags=halvo_testkeys,halvo_e2e") {
		b.t.Fatalf("build settings of %s: %v\n%s\nGOFLAGS=%q", dst, err, info, os.Getenv("GOFLAGS"))
	}
	return dst
}

const unitPanel = `[Unit]
Description=Halvo panel (test)
After=network.target postgresql.service
[Service]
User=halvo
Environment=HALVO_PUBLIC_URL=http://127.0.0.1:8080
Environment=HALVO_LOG_DIR=/var/log/halvo
# The packaged unit's credentials (D42, packaging/systemd/halvo.service):
# real LoadCredential=, so the panel reads them in systemd's mode for a
# non-root unit (root 0440 with an ACL; TASK-0135 review H1).
LoadCredential=master.key:/etc/halvo/credentials/master.key
LoadCredential=database-url:/etc/halvo/credentials/database-url
Environment=HALVO_MASTER_KEY_FILE=%d/master.key
ExecStart=/usr/bin/halvo serve --dev --listen 127.0.0.1:8080
Restart=no
[Install]
WantedBy=multi-user.target
`

const unitUpdatePath = `[Unit]
Description=Halvo update request (test)
[Path]
# PathChanged= triggers once per written request; PathExists= would rerun
# the oneshot helper until the panel removed the finished request and hit
# the start limit (forward note for TASK-0113's units).
PathChanged=/var/lib/halvo/update-requests/request.json
Unit=halvo-update.service
[Install]
WantedBy=multi-user.target
`

const unitUpdateService = `[Unit]
Description=Halvo update helper (test)
[Service]
Type=oneshot
ExecStart=/usr/bin/halvo update apply
`

// pkg builds halvo_<ver>_<arch>.deb inside the container with dpkg-deb.
// variant "" is the plain binary; "failmigrate" wraps it so migrate changes
// a row and fails; "failhealth" makes serve exit; "failhealth-corrupt" also
// replaces the cached package of the installed version from its postinst.
func (b *sysbox) pkg(ver, variant string) {
	b.t.Helper()
	bin := b.build("./cmd/halvo", "halvo-"+ver, ver)
	tree := "/build/halvo_" + ver
	b.exec("rm -rf " + tree + " && mkdir -p " + tree + "/DEBIAN " + tree + "/usr/bin " + tree + "/usr/lib/halvo " + tree + "/lib/systemd/system")
	b.copyIn(bin, tree+"/usr/lib/halvo/halvo", 0o755)
	b.copyInBytes([]byte(unitPanel), tree+"/lib/systemd/system/halvo.service", 0o644)
	b.copyInBytes([]byte(unitUpdatePath), tree+"/lib/systemd/system/halvo-update.path", 0o644)
	b.copyInBytes([]byte(unitUpdateService), tree+"/lib/systemd/system/halvo-update.service", 0o644)
	wrapper := "#!/bin/sh\nexec /usr/lib/halvo/halvo \"$@\"\n"
	postinst := "#!/bin/sh\nsystemctl daemon-reload || true\n"
	failServe := "#!/bin/sh\n[ \"$1\" = serve ] && exit 1\nexec /usr/lib/halvo/halvo \"$@\"\n"
	corrupt := "for f in /var/lib/halvo-update/private/cache/*.deb; do printf corrupt > \"$f\"; done\n"
	switch variant {
	case "failmigrate":
		// Changes a row, prints the owner URL (it must not reach a log,
		// review F8) and fails.
		wrapper = "#!/bin/sh\nif [ \"$1\" = migrate ]; then\n  /usr/lib/halvo/halvo \"$@\" || exit 1\n" +
			"  psql \"$(cat \"$CREDENTIALS_DIRECTORY/database-owner-url\")\" -qc \"UPDATE auth.users SET email = 'mutated@example.test'\" >/dev/null\n" +
			"  echo \"cannot use $(cat \"$CREDENTIALS_DIRECTORY/database-owner-url\")\"\n  exit 1\nfi\n" +
			"exec /usr/lib/halvo/halvo \"$@\"\n"
	case "failhealth-schema":
		// A release whose migration applies (a new table and goose version)
		// and whose panel then fails: the previous binary refuses the newer
		// schema, so the rollback must restore (D38(10), review F10).
		wrapper = "#!/bin/sh\nif [ \"$1\" = migrate ]; then\n  /usr/lib/halvo/halvo \"$@\" || exit 1\n" +
			"  psql \"$(cat \"$CREDENTIALS_DIRECTORY/database-owner-url\")\" -qc \"CREATE TABLE public.update_probe (id int); INSERT INTO platform_goose_version (version_id, is_applied) VALUES (99999, true)\" >/dev/null || exit 1\n  exit 0\nfi\n" +
			"[ \"$1\" = serve ] && exit 1\nexec /usr/lib/halvo/halvo \"$@\"\n"
	case "failwatch-schema":
		// TASK-0317: a release that changes the schema version (here: the
		// newest migration marked unapplied, which the binary accepts and
		// the helper sees as a changed schema), answers health and then
		// fails during the stability watch once /run/halvo-test-crash exists.
		wrapper = "#!/bin/sh\nif [ \"$1\" = migrate ]; then\n  /usr/lib/halvo/halvo \"$@\" || exit 1\n" +
			"  psql \"$(cat \"$CREDENTIALS_DIRECTORY/database-owner-url\")\" -qc \"UPDATE platform_goose_version SET is_applied = false WHERE version_id = (SELECT max(version_id) FROM platform_goose_version WHERE is_applied)\" >/dev/null || exit 1\n  exit 0\nfi\n" +
			"[ \"$1\" = serve ] && [ -e /run/halvo-test-crash ] && exit 1\nexec /usr/lib/halvo/halvo \"$@\"\n"
	case "slowinstall":
		postinst += "sleep 600\n"
	case "failhealth-corrupt":
		wrapper = failServe
		postinst += corrupt
	case "failhealth-corrupt-offline":
		wrapper = failServe
		postinst += corrupt + "systemctl stop release-server.service\n"
	}
	b.copyInBytes([]byte(wrapper), tree+"/usr/bin/halvo", 0o755)
	b.copyInBytes([]byte(postinst), tree+"/DEBIAN/postinst", 0o755)
	b.copyInBytes([]byte(fmt.Sprintf("Package: halvo\nVersion: %s\nArchitecture: %s\nMaintainer: Halvo test <test@example.test>\nDescription: Halvo panel test package\n", ver, b.arch)), tree+"/DEBIAN/control", 0o644)
	deb := "/build/halvo_" + ver + "_" + b.arch + ".deb"
	b.exec("find " + tree + " -type d -exec chmod 0755 {} + && dpkg-deb --root-owner-group --build " + tree + " " + deb + " >/dev/null")
	b.pkgs[ver] = b.readFile(deb)
}

// publish signs a manifest per built package and the stable index (valid
// 7 days, issued now) into the container's release directory.
func (b *sysbox) publish() {
	b.t.Helper()
	ms := map[string][]byte{}
	latest := ""
	for ver, deb := range b.pkgs {
		m := releasetest.Manifest(ver, "stable", deb)
		m.Artifacts[0].Name = "halvo_" + ver + "_" + b.arch + ".deb"
		m.Artifacts[0].Arch = b.arch
		m.Artifacts[0].URL = m.Artifacts[0].Name
		data := releasetest.Marshal(m)
		ms[ver] = data
		dir := "/srv/release/releases/" + ver
		b.exec("mkdir -p " + dir)
		b.copyInBytes(data, dir+"/manifest.json", 0o644)
		b.copyInBytes(b.key.Sign(data), dir+"/manifest.json.sigs", 0o644)
		b.copyInBytes(deb, dir+"/"+m.Artifacts[0].Name, 0o644)
		if v, _ := release.ParseVersion(ver); latest == "" || v.Compare(mustVersion(latest)) > 0 {
			latest = ver
		}
	}
	b.now = b.now.Add(time.Minute)
	idx := releasetest.Marshal(releasetest.Index("stable", latest, b.now, 7*24*time.Hour, ms))
	b.exec("mkdir -p /srv/release/channels")
	b.copyInBytes(idx, "/srv/release/channels/stable.json", 0o644)
	b.copyInBytes(b.key.Sign(idx), "/srv/release/channels/stable.json.sigs", 0o644)
}

func mustVersion(s string) release.Version {
	v, err := release.ParseVersion(s)
	if err != nil {
		panic(err)
	}
	return v
}

// request writes request.json as the panel (the halvo user) does and waits
// until the helper journaled a final state for it.
func (b *sysbox) request(ver string) updates.StateRun {
	b.t.Helper()
	run := ids.New(ids.UpdateRun)
	data, _ := json.Marshal(updates.Request{RunID: run, Version: ver, Channel: "stable"})
	b.copyInBytes(data, "/tmp/request.json", 0o644)
	b.exec("rm -f /var/lib/halvo/update-requests/request.json && setpriv --reuid=halvo --regid=halvo --init-groups -- sh -c " +
		"'install -m 0640 /tmp/request.json /var/lib/halvo/update-requests/.request.json.tmp && ln /var/lib/halvo/update-requests/.request.json.tmp /var/lib/halvo/update-requests/request.json && rm /var/lib/halvo/update-requests/.request.json.tmp'")
	return b.wait(run)
}

// wait waits until the helper journaled a final state for run.
func (b *sysbox) wait(run string) updates.StateRun {
	b.t.Helper()
	deadline := time.Now().Add(6 * time.Minute)
	for time.Now().Before(deadline) {
		if out, code := b.try("cat /var/lib/halvo-update/public/state.json 2>/dev/null"); code == 0 && out != "" {
			if st, err := updates.ParsePublicState([]byte(out)); err == nil && st.Run != nil && st.Run.RunID == run && updates.Finished(st.Run.State) {
				// The panel removes a finished request (D39).
				b.exec("rm -f /var/lib/halvo/update-requests/request.json")
				return *st.Run
			}
		}
		b.exec("sleep 2")
	}
	b.t.Fatalf("run %s did not finish:\n%s", run, b.exec("journalctl -u halvo-update.service --no-pager | tail -50; cat /var/lib/halvo-update/public/state.json || true"))
	return updates.StateRun{}
}

func (b *sysbox) waitHealthy() {
	b.t.Helper()
	for range 60 {
		if _, code := b.try("exec 3<>/dev/tcp/127.0.0.1/8080 && printf 'GET /health/live HTTP/1.0\\r\\n\\r\\n' >&3 && head -1 <&3 | grep -q ' 200 '"); code == 0 {
			return
		}
		b.exec("sleep 1")
	}
	b.t.Fatalf("panel not healthy:\n%s", b.exec("journalctl -u halvo.service --no-pager | tail -40"))
}

func (b *sysbox) installedVersion() string {
	var v struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(b.exec("/usr/bin/halvo version --json")), &v); err != nil {
		b.t.Fatal(err)
	}
	return v.Version
}

// schema is a digest of the database's schema with owners and ACLs
// (pg_dump --schema-only without its random \restrict lines; parentheses
// in CHECK lines are dropped, because a restore re-deparses nested ANDs
// flat) and the rows of two tables nothing writes during the test (review
// F10).
func (b *sysbox) schema() string {
	b.n++
	f := fmt.Sprintf("/tmp/schema-%d.txt", b.n)
	b.exec(`{ setpriv --reuid=postgres --regid=postgres --init-groups -- pg_dump --schema-only halvo | grep -v -e '^\\restrict' -e '^\\unrestrict' -e '^--' | sed -E '/CHECK \(/ s/[()]//g';
setpriv --reuid=postgres --regid=postgres --init-groups -- psql -tA halvo -c "SELECT id, username, email FROM auth.users ORDER BY id" -c "SELECT key, value FROM platform.settings ORDER BY key"; } > ` + f)
	if b.n == 1 {
		b.first = f
	} else if out, code := b.try("diff " + b.first + " " + f); code != 0 {
		b.t.Logf("schema differs from the first state:\n%s", out)
	}
	return b.exec("sha256sum < " + f)
}

func (b *sysbox) email() string {
	return b.exec(`setpriv --reuid=postgres --regid=postgres --init-groups -- psql -tA halvo -c "SELECT email FROM auth.users WHERE username = 'admin'"`)
}

func TestSystemdPanelUpdate(t *testing.T) {
	ctx := context.Background()
	req := testcontainers.GenericContainerRequest{Started: true, ContainerRequest: testcontainers.ContainerRequest{
		FromDockerfile: testcontainers.FromDockerfile{Context: filepath.Join(moduleRoot(t), "internal", "panel", "platform", "updates", "helper", "testdata", "systemd"), KeepImage: true},
		Privileged:     true,
		Tmpfs:          map[string]string{"/run": "rw", "/run/lock": "rw"},
	}}
	c, err := testcontainers.GenericContainer(ctx, req)
	if err != nil {
		t.Fatalf("the halvo_systemd container does not start (skips count as failures, D36): %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	b := &sysbox{t: t, ctx: ctx, c: c, key: releasetest.NewKey(t), host: t.TempDir(), pkgs: map[string][]byte{}, now: time.Now().UTC().Add(-time.Hour)}
	for range 60 {
		if out, _ := b.try("systemctl is-system-running 2>/dev/null || true"); out == "running" || out == "degraded" {
			break
		}
		b.exec("sleep 1")
	}
	// systemd mounts a unit's LoadCredential= directory from a child mount
	// namespace; Docker's private root propagation would hide it, so the
	// container's mounts are made shared as on a host (TASK-0135 review H1).
	b.exec("mount --make-rshared /")
	b.arch = b.exec("dpkg --print-architecture")
	b.exec("systemctl is-active postgresql.service")

	// The local release host.
	fs := b.build("./internal/panel/platform/updates/helper/testdata/fileserver", "fileserver", "0.0.0")
	b.copyIn(fs, "/usr/local/bin/fileserver", 0o755)
	b.exec("mkdir -p /srv/release /build && systemd-run --unit=release-server /usr/local/bin/fileserver -addr 127.0.0.1:8099 -dir /srv/release")

	// The installed state (what TASK-0117's installer leaves): two logins,
	// root-only credentials, update.env, the halvo user and its request dir.
	b.exec(`useradd --system --home-dir /var/lib/halvo --create-home halvo
mkdir -p /etc/halvo/credentials /var/lib/halvo/update-requests /var/log/halvo
# The package's postinst mode (halvo_dir /etc/halvo 0755 root root): the
# exec shell's umask would leave it world-writable, which the D43 checks of
# the credentials and halvo.env refuse (SPEC-0014 D43, TASK-0135).
chmod 0755 /etc/halvo
chown halvo:halvo /var/lib/halvo/update-requests /var/log/halvo && chmod 0750 /var/lib/halvo/update-requests && chmod 0700 /var/log/halvo
setpriv --reuid=postgres --regid=postgres --init-groups -- psql -q <<'SQL'
CREATE ROLE halvo_owner LOGIN PASSWORD 'ownerpw' CREATEROLE;
CREATE ROLE halvo LOGIN PASSWORD 'runtimepw';
CREATE DATABASE halvo OWNER halvo_owner;
SQL
printf 'postgres://halvo:runtimepw@127.0.0.1:5432/halvo?sslmode=disable' > /etc/halvo/credentials/database-url
printf 'postgres://halvo_owner:ownerpw@127.0.0.1:5432/halvo?sslmode=disable' > /etc/halvo/credentials/database-owner-url
head -c 32 /dev/urandom > /etc/halvo/credentials/master.key
chmod 0700 /etc/halvo/credentials && chmod 0600 /etc/halvo/credentials/*
cat > /etc/halvo/update.env <<'ENV'
HALVO_UPDATE_BASE_URL=http://127.0.0.1:8099
HALVO_UPDATE_TEST_ORIGINS=http://127.0.0.1:8099
HALVO_UPDATE_HEALTH_URL=http://127.0.0.1:8080
HALVO_UPDATE_HEALTH_TIMEOUT=25
ENV
chmod 0600 /etc/halvo/update.env`)
	b.pkg("1.0.0", "")
	b.pkg("1.1.0", "")
	b.publish()
	b.exec(`dpkg -i /build/halvo_1.0.0_` + b.arch + `.deb >/dev/null
CREDENTIALS_DIRECTORY=/etc/halvo/credentials HALVO_MASTER_KEY_FILE=%d/master.key /usr/bin/halvo migrate
printf 'admin password 1234567\n' | CREDENTIALS_DIRECTORY=/etc/halvo/credentials /usr/bin/halvo user create --username admin --email admin@example.test --root-admin >/dev/null
systemctl enable --now halvo.service halvo-update.path`)
	b.waitHealthy()
	if v := b.installedVersion(); v != "1.0.0" {
		t.Fatalf("installed %s", v)
	}
	// D32: the test build reports the test key, never an empty slot.
	if out := b.exec("/usr/bin/halvo version --json"); !strings.Contains(out, b.key.KeyIDString()) || !strings.Contains(out, `"test_keys":true`) {
		t.Fatalf("version --json of the test build: %s (key %s)", out, b.key.KeyIDString())
	}

	// AC-04: a symlink at the old /var/lib/halvo/maintenance place, a
	// symlinked request.json and a symlinked request directory never make
	// root create, truncate or follow anything (D39).
	b.exec(`printf precious > /root/victim && chmod 0644 /root/victim
ln -s /root/victim /var/lib/halvo/maintenance
setpriv --reuid=halvo --regid=halvo --init-groups -- ln -s /root/victim /var/lib/halvo/update-requests/request.json`)
	b.exec("sleep 3; systemctl reset-failed halvo-update.service || true")
	if out, _ := b.try("test -e /var/lib/halvo-update/public/maintenance && echo on || echo off; cat /root/victim"); out != "off\nprecious" {
		t.Fatalf("symlinked request: %q", out)
	}
	b.exec(`rm /var/lib/halvo/update-requests/request.json
mv /var/lib/halvo/update-requests /var/lib/halvo/update-requests.real
setpriv --reuid=halvo --regid=halvo --init-groups -- sh -c 'printf "{\"run_id\":\"%s\",\"version\":\"1.1.0\",\"channel\":\"stable\",\"requested_by\":\"\"}" ` + ids.New(ids.UpdateRun) + ` > /var/lib/halvo/update-requests.real/request.json'
ln -s /var/lib/halvo/update-requests.real /var/lib/halvo/update-requests`)
	if out, code := b.try("/usr/bin/halvo update apply 2>&1"); code == 0 || !strings.Contains(out, "request") {
		t.Fatalf("symlinked request directory accepted: %d %s", code, out)
	}
	if out := b.exec("test -e /var/lib/halvo-update/public/maintenance && echo on || echo off; cat /root/victim; echo; readlink /var/lib/halvo/maintenance"); out != "off\nprecious\n/root/victim" {
		t.Fatalf("after the symlinked directory: %q", out)
	}
	b.exec(`rm /var/lib/halvo/update-requests && rm /var/lib/halvo/update-requests.real/request.json && mv /var/lib/halvo/update-requests.real /var/lib/halvo/update-requests
systemctl reset-failed halvo-update.service halvo-update.path || true
systemctl restart halvo-update.path`)

	// A full apply through halvo-update.path (D10, D11).
	run := b.request("1.1.0")
	if run.State != updates.StateSucceeded {
		t.Fatalf("apply: %+v\n%s", run, b.exec("journalctl -u halvo-update.service --no-pager | tail -40"))
	}
	b.waitHealthy()
	if v := b.installedVersion(); v != "1.1.0" {
		t.Fatalf("after the update: %s", v)
	}
	perm := b.exec(`stat -c '%U %a %n' /var/lib/halvo-update /var/lib/halvo-update/private /var/lib/halvo-update/private/staging /var/lib/halvo-update/private/cache /var/lib/halvo-update/private/dumps /var/lib/halvo-update/public /var/lib/halvo-update/private/state.json /var/lib/halvo-update/public/state.json /var/lib/halvo-update/private/dumps/` + "db-1.0.0-" + run.RunID + ".dump")
	for _, want := range []string{"root 755 /var/lib/halvo-update\n", "root 700 /var/lib/halvo-update/private\n", "root 755 /var/lib/halvo-update/public\n", "root 600 /var/lib/halvo-update/private/state.json", "root 644 /var/lib/halvo-update/public/state.json", "root 600 /var/lib/halvo-update/private/dumps/db-1.0.0-"} {
		if !strings.Contains(perm+"\n", want) {
			t.Errorf("permissions: want %q in\n%s", want, perm)
		}
	}
	if out := b.exec("test -e /var/lib/halvo-update/public/maintenance && echo on || echo off; ls /var/lib/halvo-update/private/cache; ls /run | grep -c halvo-update || true"); out != "off\n1.0.0.deb\n1.0.0.manifest.json\n1.0.0.manifest.json.sigs\n1.1.0.deb\n1.1.0.manifest.json\n1.1.0.manifest.json.sigs\n0" {
		t.Fatalf("after the update: %q", out)
	}
	if out := b.exec("journalctl -u halvo-update.service --no-pager"); strings.Contains(out, "ownerpw") || strings.Contains(out, "runtimepw") {
		t.Fatal("a database password reached the helper's journal")
	}
	before, schema := b.email(), b.schema()
	// D50: the panel user reads the public state and the marker, nothing
	// under private/.
	b.exec("touch /var/lib/halvo-update/public/maintenance-probe && rm /var/lib/halvo-update/public/maintenance-probe")
	if out, code := b.try("setpriv --reuid=halvo --regid=halvo --init-groups -- cat /var/lib/halvo-update/public/state.json >/dev/null && echo ok"); code != 0 || out != "ok" {
		t.Fatalf("the panel user cannot read the public state: %s", out)
	}
	for _, p := range []string{"/var/lib/halvo-update/private", "/var/lib/halvo-update/private/state.json", "/var/lib/halvo-update/private/dumps/db-1.0.0-" + run.RunID + ".dump"} {
		if out, code := b.try("setpriv --reuid=halvo --regid=halvo --init-groups -- ls " + p + " 2>&1"); code == 0 {
			t.Fatalf("the panel user reads %s: %s", p, out)
		}
	}

	// Rollback after a failing migration: the database equals the one
	// before (restored as the owner login, review F7), the previous package
	// is back, and the owner URL the wrapper printed reached no log (F8).
	b.pkg("1.1.1", "failmigrate")
	b.publish()
	run = b.request("1.1.1")
	if run.State != updates.StateRolledBack || run.FailedStep != "migrate" {
		t.Fatalf("failing migration: %+v", run)
	}
	b.waitHealthy()
	if v, e, sc := b.installedVersion(), b.email(), b.schema(); v != "1.1.0" || e != before || sc != schema {
		t.Fatalf("after the migration rollback: version %s email %q (want %q), schema equal %v", v, e, before, sc == schema)
	}
	if out := b.exec("journalctl -u halvo-update.service --no-pager; cat /var/lib/halvo-update/public/state.json /var/lib/halvo-update/private/state.json"); strings.Contains(out, "ownerpw") || !strings.Contains(out, "cannot use") {
		t.Fatalf("the owner password reached a log or the state, or the wrapper's line is missing:\n%s", out)
	}

	// Rollback after a failing health check of a release that migrated:
	// the dump is restored (D38(10)), schema and rows equal the earlier ones.
	b.pkg("1.1.2", "failhealth-schema")
	b.publish()
	run = b.request("1.1.2")
	if run.State != updates.StateRolledBack || run.FailedStep != "health" {
		t.Fatalf("failing health: %+v", run)
	}
	b.waitHealthy()
	if v, e, sc := b.installedVersion(), b.email(), b.schema(); v != "1.1.0" || e != before || sc != schema {
		t.Fatalf("after the health rollback: version %s email %q schema equal %v", v, e, sc == schema)
	}

	// Review F1: the helper is killed during the package install; the next
	// start recovers the run (rolled back) before anything else.
	b.pkg("1.1.3", "slowinstall")
	b.publish()
	crashRun := ids.New(ids.UpdateRun)
	data, _ := json.Marshal(updates.Request{RunID: crashRun, Version: "1.1.3", Channel: "stable"})
	b.copyInBytes(data, "/tmp/request.json", 0o644)
	b.exec("setpriv --reuid=halvo --regid=halvo --init-groups -- sh -c 'install -m 0640 /tmp/request.json /var/lib/halvo/update-requests/.request.json.tmp && ln /var/lib/halvo/update-requests/.request.json.tmp /var/lib/halvo/update-requests/request.json && rm /var/lib/halvo/update-requests/.request.json.tmp'")
	for i := 0; ; i++ {
		if out, _ := b.try("grep -o '\"step\":\"install\"' /var/lib/halvo-update/private/state.json && pgrep -f 'sleep 600'"); strings.Contains(out, "install") && strings.Count(out, "\n") >= 1 {
			break
		}
		if i > 120 {
			t.Fatalf("the slow install never started:\n%s", b.exec("cat /var/lib/halvo-update/private/state.json; journalctl -u halvo-update.service --no-pager | tail -20"))
		}
		b.exec("sleep 1")
	}
	b.exec("systemctl kill --signal=KILL halvo-update.service; sleep 1; systemctl reset-failed halvo-update.service || true")
	if st := b.exec("cat /var/lib/halvo-update/public/state.json"); !strings.Contains(st, `"state":"running"`) {
		t.Fatalf("after the kill: %s", st)
	}
	b.exec("systemctl start halvo-update.service || true")
	if run = b.wait(crashRun); run.State != updates.StateRolledBack || run.FailedStep != "install" {
		t.Fatalf("recovered run: %+v", run)
	}
	b.exec("rm -f /var/lib/halvo/update-requests/request.json")
	b.waitHealthy()
	if v, sc := b.installedVersion(), b.schema(); v != "1.1.0" || sc != schema {
		t.Fatalf("after the recovery: version %s schema equal %v", v, sc == schema)
	}

	// Review F5: the new package replaced the cached previous one; the
	// re-verification refuses it and the rollback fetches and verifies it
	// again.
	b.pkg("1.1.4", "failhealth-corrupt")
	b.publish()
	if run = b.request("1.1.4"); run.State != updates.StateRolledBack {
		t.Fatalf("corrupt cache, release host up: %+v", run)
	}
	b.waitHealthy()

	// rollback_failed: the cache is replaced and the release host gone; the
	// marker stays on, the manual steps never name the refused file (F5),
	// and the panel user can read the state and the marker (D50).
	b.pkg("1.1.5", "failhealth-corrupt-offline")
	b.publish()
	failedRun := b.request("1.1.5")
	if failedRun.State != updates.StateRollbackFailed {
		t.Fatalf("corrupt cache, release host down: %+v", failedRun)
	}
	if out, code := b.try("setpriv --reuid=halvo --regid=halvo --init-groups -- test -r /var/lib/halvo-update/public/maintenance && echo on"); code != 0 || out != "on" {
		t.Fatalf("marker after rollback_failed: %q", out)
	}
	steps := b.exec("journalctl -u halvo-update.service --no-pager")
	if !strings.Contains(steps, "did not verify: do not install it") || strings.Contains(steps, "dpkg -i /var/lib/halvo-update/private/cache") {
		t.Fatalf("manual steps:\n%s", steps)
	}

	// Review F6: no new run follows an unresolved rollback_failed.
	blocked := ids.New(ids.UpdateRun)
	data, _ = json.Marshal(updates.Request{RunID: blocked, Version: "1.1.4", Channel: "stable"})
	b.copyInBytes(data, "/tmp/request.json", 0o644)
	b.exec("rm -f /var/lib/halvo/update-requests/request.json; setpriv --reuid=halvo --regid=halvo --init-groups -- sh -c 'install -m 0640 /tmp/request.json /var/lib/halvo/update-requests/.request.json.tmp && ln /var/lib/halvo/update-requests/.request.json.tmp /var/lib/halvo/update-requests/request.json && rm /var/lib/halvo/update-requests/.request.json.tmp'")
	for i := 0; ; i++ {
		if out, _ := b.try("journalctl -u halvo-update.service --no-pager | grep -c 'ended rollback_failed' || true"); out != "0" {
			break
		}
		if i > 60 {
			t.Fatal("the blocked request was not refused")
		}
		b.exec("sleep 1")
	}
	if st := b.exec("cat /var/lib/halvo-update/public/state.json"); !strings.Contains(st, failedRun.RunID) || strings.Contains(st, blocked) {
		t.Fatalf("the blocked request changed the journal: %s", st)
	}
	b.exec("rm -f /var/lib/halvo/update-requests/request.json; systemctl reset-failed halvo-update.service || true")

	// The operator's `halvo update rollback` (the release host is back):
	// the schema did not change, so no restore; rolled back, marker off.
	b.exec("systemctl reset-failed release-server.service 2>/dev/null || true; systemd-run --unit=release-server /usr/local/bin/fileserver -addr 127.0.0.1:8099 -dir /srv/release")
	if out, code := b.try("/usr/bin/halvo update rollback 2>&1"); code != 0 {
		t.Fatalf("halvo update rollback: %d %s", code, out)
	}
	if st := b.exec("cat /var/lib/halvo-update/public/state.json; test -e /var/lib/halvo-update/public/maintenance && echo on || echo off"); !strings.Contains(st, `"state":"rolled_back"`) || !strings.HasSuffix(st, "off") {
		t.Fatalf("after halvo update rollback: %s", st)
	}
	b.waitHealthy()
	if v, sc := b.installedVersion(), b.schema(); v != "1.1.0" || sc != schema {
		t.Fatalf("after halvo update rollback: version %s schema equal %v", v, sc == schema)
	}
	if out := b.exec("cat /root/victim; echo; readlink /var/lib/halvo/maintenance"); out != "precious\n/root/victim" {
		t.Fatalf("victim: %q", out)
	}

	// TASK-0317 AC-01, AC-02: a write made after maintenance mode went off
	// survives a failed stability watch of a release that changed the
	// schema. The run is held (rollback_failed at check): the new version
	// stays, nothing is restored, maintenance mode is on again; `halvo
	// update rollback` without --restore-database refuses, `halvo update
	// resolve` keeps the new version and ends maintenance mode.
	b.pkg("1.1.6", "failwatch-schema")
	b.publish()
	held := ids.New(ids.UpdateRun)
	data, _ = json.Marshal(updates.Request{RunID: held, Version: "1.1.6", Channel: "stable"})
	b.copyInBytes(data, "/tmp/request.json", 0o644)
	b.exec("rm -f /run/halvo-test-crash /var/lib/halvo/update-requests/request.json; setpriv --reuid=halvo --regid=halvo --init-groups -- sh -c 'install -m 0640 /tmp/request.json /var/lib/halvo/update-requests/.request.json.tmp && ln /var/lib/halvo/update-requests/.request.json.tmp /var/lib/halvo/update-requests/request.json && rm /var/lib/halvo/update-requests/.request.json.tmp'")
	for i := 0; ; i++ {
		if out, _ := b.try("grep -c '\"step\":\"check\"' /var/lib/halvo-update/public/state.json; test -e /var/lib/halvo-update/public/maintenance && echo on || echo off"); out == "1\noff" {
			break
		}
		if i > 240 {
			t.Fatalf("the watch never started:\n%s", b.exec("cat /var/lib/halvo-update/public/state.json; journalctl -u halvo-update.service --no-pager | tail -20"))
		}
		b.exec("sleep 0.5")
	}
	b.exec(`setpriv --reuid=postgres --regid=postgres --init-groups -- psql -qtA halvo -c "UPDATE auth.users SET email = 'after-ready@example.test' WHERE username = 'admin'"`)
	b.exec("touch /run/halvo-test-crash; systemctl kill --signal=KILL halvo.service")
	run = b.wait(held)
	if run.State != updates.StateRollbackFailed || run.FailedStep != "check" || !strings.Contains(run.Detail, "not rolled back") {
		t.Fatalf("failed watch after a schema change: %+v", run)
	}
	if v, e := b.installedVersion(), b.email(); v != "1.1.6" || e != "after-ready@example.test" {
		t.Fatalf("after the held watch: version %s email %q (the write after maintenance off must survive)", v, e)
	}
	if out := b.exec("test -e /var/lib/halvo-update/public/maintenance && echo on || echo off; journalctl -u halvo-update.service --no-pager | grep -c 'halvo update rollback --restore-database' || true"); !strings.HasPrefix(out, "on\n") || strings.HasSuffix(out, "\n0") {
		t.Fatalf("after the held watch: marker and steps %q", out)
	}
	if out, code := b.try("/usr/bin/halvo update rollback 2>&1"); code == 0 || !strings.Contains(out, "--restore-database") {
		t.Fatalf("halvo update rollback without --restore-database: %d %s", code, out)
	}
	b.exec("rm -f /run/halvo-test-crash; /usr/bin/halvo update resolve; systemctl restart halvo.service")
	b.waitHealthy()
	if v, e, m := b.installedVersion(), b.email(), b.exec("test -e /var/lib/halvo-update/public/maintenance && echo on || echo off"); v != "1.1.6" || e != "after-ready@example.test" || m != "off" {
		t.Fatalf("after resolve: version %s email %q marker %s", v, e, m)
	}
}
