//go:build halvo_systemd

package gatewayctl_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/testcontainers/testcontainers-go"

	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The halvo_systemd suites of the gateway units (SPEC-0012 D55, D57;
// TASK-0157 F3, F6 and review R1–R5): the helper image of TASK-0114 (Ubuntu
// 24.04 with systemd and PostgreSQL 18), the real halvo binary, the packaged
// units and maintainer scripts from packaging/ and the root helper started
// by halvo-gateway.path. Skips count as failures.

type box struct {
	t    *testing.T
	ctx  context.Context
	c    testcontainers.Container
	arch string
	host string
}

func root(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "..")
}

func (b *box) exec(script string) string {
	b.t.Helper()
	out, code := b.try(script)
	if code != 0 {
		b.t.Fatalf("exit %d: %s\n%s", code, script, out)
	}
	return out
}

func (b *box) try(script string) (string, int) {
	b.t.Helper()
	code, r, err := b.c.Exec(b.ctx, []string{"bash", "-ec", script})
	if err != nil {
		b.t.Fatal(err)
	}
	var out bytes.Buffer
	_, _ = io.Copy(&out, r)
	return strings.TrimSpace(stripMux(out.Bytes())), code
}

// stripMux removes Docker's 8-byte stream headers from exec output.
func stripMux(b []byte) string {
	var out []byte
	for len(b) >= 8 && (b[0] == 1 || b[0] == 2) && b[1] == 0 && b[2] == 0 && b[3] == 0 {
		n := int(b[4])<<24 | int(b[5])<<16 | int(b[6])<<8 | int(b[7])
		b = b[8:]
		n = min(n, len(b))
		out = append(out, b[:n]...)
		b = b[n:]
	}
	return string(append(out, b...))
}

func (b *box) copyIn(local, remote string, mode int64) {
	b.t.Helper()
	if err := b.c.CopyFileToContainer(b.ctx, local, remote, mode); err != nil {
		b.t.Fatal(err)
	}
}

func (b *box) copyInBytes(data []byte, remote string, mode int64) {
	b.t.Helper()
	if err := b.c.CopyToContainer(b.ctx, data, remote, mode); err != nil {
		b.t.Fatal(err)
	}
}

// waitFor polls the shell condition cond once a second, at most n times.
func (b *box) waitFor(cond string, n int) bool {
	b.t.Helper()
	for range n {
		if _, code := b.try(cond); code == 0 {
			return true
		}
		b.exec("sleep 1")
	}
	return false
}

// script is a maintainer script with common.sh inlined, as tools/release
// builds it.
func script(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root(t), "packaging", "deb", "halvo", name)) //nolint:gosec // the source tree
	if err != nil {
		t.Fatal(err)
	}
	common, err := os.ReadFile(filepath.Join(root(t), "packaging", "deb", "common.sh"))
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Replace(raw, []byte("#@COMMON@"), common, 1)
}

// newBox starts the container, builds halvo and installs the packaged
// panel units and maintainer scripts, then does install.sh's database part.
func newBox(t *testing.T) *box {
	t.Helper()
	ctx := context.Background()
	req := testcontainers.GenericContainerRequest{Started: true, ContainerRequest: testcontainers.ContainerRequest{
		FromDockerfile: testcontainers.FromDockerfile{Context: filepath.Join(root(t), "internal", "panel", "platform", "updates", "helper", "testdata", "systemd"), KeepImage: true},
		Privileged:     true,
		Tmpfs:          map[string]string{"/run": "rw", "/run/lock": "rw"},
	}}
	c, err := testcontainers.GenericContainer(ctx, req)
	if err != nil {
		t.Fatalf("the halvo_systemd container does not start (skips count as failures): %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	b := &box{t: t, ctx: ctx, c: c, host: t.TempDir()}
	if !b.waitFor(`s=$(systemctl is-system-running 2>/dev/null || true); [ "$s" = running ] || [ "$s" = degraded ]`, 60) {
		t.Fatal("systemd did not come up")
	}
	// LoadCredential= mounts from a child namespace (see the update suite).
	b.exec("mount --make-rshared /")
	b.arch = b.exec("dpkg --print-architecture")
	b.exec("systemctl is-active postgresql.service")
	bin := filepath.Join(b.host, "halvo")
	build := exec.CommandContext(ctx, "go", "build", "-trimpath", "-o", bin, "./cmd/halvo") //nolint:gosec // the test's own build of this module
	build.Dir = root(t)
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+b.arch, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	b.copyIn(bin, "/usr/bin/halvo", 0o755)
	for _, u := range []string{"halvo.service", "halvo-update.path", "halvo-update.service", "halvo-update-recover.service",
		"halvo-gateway.path", "halvo-gateway.service", "halvo-backup-gateway@.service", "halvo-backup-gateway-proxy@.service"} {
		b.copyIn(filepath.Join(root(t), "packaging", "systemd", u), "/usr/lib/systemd/system/"+u, 0o644)
	}
	for _, f := range []string{"halvo.env", "update.env"} {
		b.copyIn(filepath.Join(root(t), "packaging", "etc", f), "/usr/share/halvo/"+f, 0o644)
	}
	b.copyInBytes(script(t, "postinst"), "/root/postinst", 0o755)
	b.copyInBytes(script(t, "prerm"), "/root/prerm", 0o755)
	// The package's postinst on a fresh install, then install.sh's part:
	// two logins (D43), their credentials and the migrated database.
	b.exec(`chmod 0755 /etc
/root/postinst configure
setpriv --reuid=postgres --regid=postgres --init-groups -- psql -q <<'SQL'
CREATE ROLE halvo_owner LOGIN PASSWORD 'ownerpw' CREATEROLE;
CREATE ROLE halvo LOGIN PASSWORD 'runtimepw';
CREATE DATABASE halvo OWNER halvo_owner;
SQL
printf 'postgres://halvo:runtimepw@127.0.0.1:5432/halvo?sslmode=disable' > /etc/halvo/credentials/database-url
printf 'postgres://halvo_owner:ownerpw@127.0.0.1:5432/halvo?sslmode=disable' > /etc/halvo/credentials/database-owner-url
chmod 0600 /etc/halvo/credentials/*
# F2: a root shell needs no CREDENTIALS_DIRECTORY.
out=$(/usr/bin/halvo migrate 2>&1) || { echo "migrate: $out"; exit 1; }`)
	return b
}

func (b *box) sql(q string) string {
	b.t.Helper()
	return b.exec(`psql -qAt 'postgres://halvo_owner:ownerpw@127.0.0.1:5432/halvo?sslmode=disable' -c "` + q + `"`)
}

// queue writes one request as the panel user and returns its name.
func (b *box) queue(target, unit, verb string) string {
	b.t.Helper()
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		b.t.Fatal(err)
	}
	name := hex.EncodeToString(raw)
	b.exec(`setpriv --reuid=halvo --regid=halvo --init-groups -- sh -c 'printf "{\"target_id\":\"` + target + `\",\"unit\":\"` + unit + `\",\"verb\":\"` + verb + `\"}" > /var/lib/halvo/gateway-spool/tmp/` + name + `.json && mv /var/lib/halvo/gateway-spool/tmp/` + name + `.json /var/lib/halvo/gateway-spool/requests/'`)
	return name
}

// request queues one request and waits for its result.
func (b *box) request(target, unit, verb string) string {
	b.t.Helper()
	name := b.queue(target, unit, verb)
	for range 60 {
		if out, code := b.try("cat /run/halvo-gateway/results/" + name + " 2>/dev/null"); code == 0 && out != "" {
			return out
		}
		b.exec("sleep 1")
	}
	b.t.Fatalf("no result for %s %s %s:\n%s", target, unit, verb, b.exec("journalctl -u halvo-gateway.service -u halvo-gateway.path --no-pager | tail -40"))
	return ""
}

// The packaged gateway units with probes in place of rest-server and the
// proxy (the probes check the sandbox); review R1, R3 and R4.
func TestSystemdGatewayUnits(t *testing.T) {
	b := newBox(t)
	disk, s3, local, nested := ids.New(ids.BackupTarget), ids.New(ids.BackupTarget), ids.New(ids.BackupTarget), ids.New(ids.BackupTarget)
	if out := b.exec("stat -c '%U:%G %a %n' /srv/halvo-backups /var/lib/halvo/backup-targets /var/lib/halvo/gateway-spool/quarantine; systemctl is-active halvo-gateway.path"); out != "root:root 755 /srv/halvo-backups\nroot:root 755 /var/lib/halvo/backup-targets\nroot:root 700 /var/lib/halvo/gateway-spool/quarantine\nactive" {
		t.Fatalf("postinst layout: %s", out)
	}
	// Re-check N1: postinst never chowns or chmods through a name the panel
	// user can replace. Starting from the older layout with a halvo-owned
	// spool root, (a) a planted symlink makes postinst refuse, and (b) a
	// panel-user process swapping requests/ for a symlink while postinst
	// runs never reaches the root-owned sentinel.
	if out := b.exec("stat -c '%U:%G %a' /var/lib/halvo/gateway-spool"); out != "root:root 755" {
		t.Fatalf("spool root: %s", out)
	}
	sentinel := "install -d -m 0700 -o root -g root /root/sentinel && printf secret > /root/sentinel/file && chmod 0600 /root/sentinel/file"
	oldLayout := "chown halvo:halvo /var/lib/halvo/gateway-spool && chmod 0750 /var/lib/halvo/gateway-spool"
	b.exec(sentinel + "\n" + oldLayout + `
setpriv --reuid=halvo --regid=halvo --init-groups -- sh -c 'cd /var/lib/halvo/gateway-spool && mv requests requests.real && ln -s /root/sentinel requests'`)
	if out, code := b.try("/root/postinst configure 1.0.0 2>&1"); code == 0 || !strings.Contains(out, "refusing the symbolic link /var/lib/halvo/gateway-spool/requests") {
		t.Fatalf("postinst accepted a planted symlink: %d %s", code, out)
	}
	if out := b.exec("stat -c '%U:%G %a' /root/sentinel /root/sentinel/file"); out != "root:root 700\nroot:root 600" {
		t.Fatalf("sentinel changed: %s", out)
	}
	b.exec(`rm /var/lib/halvo/gateway-spool/requests && mv /var/lib/halvo/gateway-spool/requests.real /var/lib/halvo/gateway-spool/requests
` + oldLayout + `
setpriv --reuid=halvo --regid=halvo --init-groups -- sh -c 'cd /var/lib/halvo/gateway-spool
while :; do mv requests r.x 2>/dev/null && ln -s /root/sentinel requests 2>/dev/null; rm -f requests 2>/dev/null; mv r.x requests 2>/dev/null; done' >/dev/null 2>&1 &
echo $! > /root/swapper.pid
sleep 1`)
	for range 5 {
		_, _ = b.try("/root/postinst configure 1.0.0 >/dev/null 2>&1")
		b.exec(oldLayout + " || true")
	}
	_, _ = b.try("/root/postinst configure 1.0.0 >/dev/null 2>&1")
	b.exec(`kill $(cat /root/swapper.pid); sleep 1
cd /var/lib/halvo/gateway-spool
if [ -L requests ]; then rm requests; fi
if [ ! -e requests ] && [ -d r.x ]; then mv r.x requests; fi`)
	if out := b.exec("stat -c '%U:%G %a' /root/sentinel /root/sentinel/file"); out != "root:root 700\nroot:root 600" {
		t.Fatalf("a concurrent swap redirected postinst: %s", out)
	}
	if out := b.exec("/root/postinst configure 1.0.0 && stat -c '%U:%G %a %n' /var/lib/halvo/gateway-spool /var/lib/halvo/gateway-spool/requests /var/lib/halvo/gateway-spool/tmp /var/lib/halvo/gateway-spool/quarantine"); out != "root:root 755 /var/lib/halvo/gateway-spool\nhalvo:halvo 750 /var/lib/halvo/gateway-spool/requests\nhalvo:halvo 700 /var/lib/halvo/gateway-spool/tmp\nroot:root 700 /var/lib/halvo/gateway-spool/quarantine" {
		t.Fatalf("spool after the repair: %s", out)
	}

	b.exec(`install -d -m 0750 -o root -g halvo /etc/halvo/backup-gateways/` + s3 + `
install -d -m 0750 -o halvo -g halvo /var/lib/halvo/backup-gateways/` + disk + ` /var/lib/halvo/backup-gateways/` + s3 + ` /srv/other
# A directory below the base the panel user owns: nothing below it may be a root.
install -d -m 0755 -o halvo -g halvo /srv/halvo-backups/halvo-owned
psql -q 'postgres://halvo_owner:ownerpw@127.0.0.1:5432/halvo?sslmode=disable' <<SQL
INSERT INTO backups.targets (id, name, kind, root, gateway_url, created_at) VALUES ('` + disk + `', 'disk', 'gateway_disk', '/srv/halvo-backups/disk', 'https://gateway.invalid', now());
INSERT INTO backups.targets (id, name, kind, root, gateway_url, created_at) VALUES ('` + nested + `', 'nested', 'gateway_disk', '/srv/halvo-backups/halvo-owned/root', 'https://gateway.invalid', now());
INSERT INTO backups.targets (id, name, kind, root, created_at) VALUES ('` + local + `', 'local', 'node_local', NULL, now());
INSERT INTO backups.targets (id, name, kind, s3, s3_credentials, gateway_url, created_at) VALUES ('` + s3 + `', 's3', 'gateway_s3', '{}', '\x00', 'https://gateway.invalid', now());
SQL
mkdir -p /etc/systemd/system/halvo-backup-gateway@.service.d /etc/systemd/system/halvo-backup-gateway-proxy@.service.d
cat > /etc/systemd/system/halvo-backup-gateway@.service.d/probe.conf <<'UNIT'
[Service]
ExecStart=
ExecStart=/bin/sh -c 'touch /srv/halvo-backups/disk/upstream-%i && touch /run/halvo-backup-gateway/%i/socket-dir-ok && ! touch /var/lib/halvo/backup-gateways/%i/escape 2>/dev/null && ! touch /srv/other/escape 2>/dev/null && ! touch /etc/halvo/escape 2>/dev/null && touch /srv/halvo-backups/disk/strict-%i; exec sleep infinity'
UNIT
cat > /etc/systemd/system/halvo-backup-gateway-proxy@.service.d/probe.conf <<'UNIT'
[Service]
ExecStart=
ExecStart=/bin/sh -c 'test -r /etc/halvo/backup-gateways/%i && touch /var/lib/halvo/backup-gateway-state/proxy-%i && ! touch /srv/halvo-backups/disk/proxy-escape 2>/dev/null; exec sleep infinity'
UNIT
systemctl daemon-reload`)

	// D57: the root does not exist; the helper creates it (halvo 0700),
	// writes the drop-in and starts the upstream, whose sandbox writes the
	// root and its runtime directory and nothing else.
	if _, code := b.try("test -e /srv/halvo-backups/disk"); code == 0 {
		t.Fatal("the root exists before the first start")
	}
	if res := b.request(disk, "upstream", "start"); res != "ok" {
		t.Fatalf("disk upstream: %s\n%s", res, b.exec("journalctl -u halvo-gateway.service --no-pager | tail -40"))
	}
	unit := "halvo-backup-gateway@" + disk + ".service"
	if out := b.exec("stat -c '%U:%G %a' /srv/halvo-backups/disk"); out != "halvo:halvo 700" {
		t.Fatalf("created root: %s", out)
	}
	if !b.waitFor("test -e /srv/halvo-backups/disk/strict-"+disk, 30) {
		t.Fatalf("upstream sandbox:\n%s", b.exec("systemctl status "+unit+" --no-pager || true; journalctl -u "+unit+" --no-pager | tail -20"))
	}
	if out := b.exec("systemctl is-active " + unit + "; stat -c '%U' /srv/halvo-backups/disk/upstream-" + disk + " /run/halvo-backup-gateway/" + disk + "/socket-dir-ok; stat -c '%U %a' /run/halvo-backup-gateway; test ! -e /srv/other/escape && echo no-escape; cat /run/systemd/system/" + unit + ".d/50-halvo-root.conf"); !strings.Contains(out, "active\nhalvo\nhalvo\nroot 755\nno-escape") || !strings.HasSuffix(out, "ReadWritePaths=/srv/halvo-backups/disk") {
		t.Fatalf("upstream sandbox:\n%s", out)
	}
	// R1: the panel user can neither rename the granted root nor plant a
	// link in a base, so no other directory can take the checked name.
	for _, attempt := range []string{"mv /srv/halvo-backups/disk /srv/halvo-backups/moved", "ln -s /srv/other /srv/halvo-backups/link", "mkdir /var/lib/halvo/backup-targets/x"} {
		if out, code := b.try(`setpriv --reuid=halvo --regid=halvo --init-groups -- ` + attempt + ` 2>&1`); code == 0 {
			t.Fatalf("the panel user changed a base (%s): %s", attempt, out)
		}
	}
	// R1: the per-target configuration directory is the panel's; a symlink
	// there must not open anything for the upstream.
	b.exec(`setpriv --reuid=halvo --regid=halvo --init-groups -- sh -c 'mv /var/lib/halvo/backup-gateways/` + disk + ` /var/lib/halvo/backup-gateways/old && ln -s /srv/other /var/lib/halvo/backup-gateways/` + disk + `'
rm -f /srv/halvo-backups/disk/strict-` + disk)
	if res := b.request(disk, "upstream", "restart"); res != "ok" {
		t.Fatalf("restart: %s", res)
	}
	if !b.waitFor("test -e /srv/halvo-backups/disk/strict-"+disk, 30) {
		t.Fatal("the upstream did not restart")
	}
	if out := b.exec("ls -A /srv/other | wc -l"); out != "0" {
		t.Fatalf("the upstream wrote through the symlinked configuration directory: %s", out)
	}
	// R1: a root below a directory the panel user owns is refused.
	if res := b.request(nested, "upstream", "start"); res != "refused" {
		t.Fatalf("nested root: %s", res)
	}
	// Reload on a running upstream (SIGHUP) and an S3 proxy.
	if res := b.request(disk, "upstream", "reload"); res != "ok" {
		t.Fatalf("reload: %s", res)
	}
	if res := b.request(s3, "proxy", "start"); res != "ok" {
		t.Fatalf("s3 proxy: %s\n%s", res, b.exec("journalctl -u halvo-gateway.service --no-pager | tail -20"))
	}
	if !b.waitFor("test -e /var/lib/halvo/backup-gateway-state/proxy-"+s3, 30) {
		t.Fatal("the proxy did not start")
	}
	if out := b.exec("systemctl is-active halvo-backup-gateway-proxy@" + s3 + ".service; test ! -e /srv/halvo-backups/disk/proxy-escape && echo no-escape"); out != "active\nno-escape" {
		t.Fatalf("proxy sandbox: %s", out)
	}
	// A burst beyond systemd's default start limit.
	for range 8 {
		if res := b.request(s3, "proxy", "reload"); res != "ok" {
			t.Fatalf("burst: %s\n%s", res, b.exec("journalctl -u halvo-gateway.service -u halvo-gateway.path --no-pager | tail -20"))
		}
	}
	// Refusals: node_local, an unknown target, a root outside the bases.
	for _, target := range []string{local, ids.New(ids.BackupTarget)} {
		if res := b.request(target, "upstream", "start"); res != "refused" {
			t.Fatalf("%s: %s", target, res)
		}
	}
	b.sql("UPDATE backups.targets SET root = '/srv/other' WHERE id = '" + disk + "'")
	if res := b.request(disk, "upstream", "restart"); res != "refused" {
		t.Fatalf("root outside the bases: %s", res)
	}

	// R3: a flood of 5000 requests (valid, invalid, garbage), a symlink, a
	// stray file and a non-empty directory: the spool empties, the path
	// unit keeps watching, the result store stays bounded and the poison is
	// quarantined without being read. The swaps of N1 above can leave a
	// directory of their own there, so only what the flood adds counts.
	held, err := strconv.Atoi(b.exec("ls /var/lib/halvo/gateway-spool/quarantine | wc -l"))
	if err != nil {
		t.Fatal(err)
	}
	b.exec(`printf precious > /root/victim
setpriv --reuid=halvo --regid=halvo --init-groups -- sh -c '
cd /var/lib/halvo/gateway-spool/tmp
i=0
while [ $i -lt 5000 ]; do
  n=$(printf "%032x" $i)
  case $((i % 3)) in
  0) printf "{\"target_id\":\"` + s3 + `\",\"unit\":\"proxy\",\"verb\":\"reload\"}" > $n.json ;;
  1) printf "{\"target_id\":\"` + local + `\",\"unit\":\"proxy\",\"verb\":\"start\"}" > $n.json ;;
  *) printf x > $n.json ;;
  esac
  mv $n.json /var/lib/halvo/gateway-spool/requests/
  i=$((i + 1))
done
mkdir -p /var/lib/halvo/gateway-spool/requests/poison/deep
printf x > /var/lib/halvo/gateway-spool/requests/poison/deep/file
ln -s /root/victim /var/lib/halvo/gateway-spool/requests/` + strings.Repeat("b", 32) + `.json
printf x > /var/lib/halvo/gateway-spool/requests/stray'`)
	if !b.waitFor(`[ -z "$(ls -A /var/lib/halvo/gateway-spool/requests)" ]`, 240) {
		t.Fatalf("the spool did not empty: %s\n%s", b.exec("ls -A /var/lib/halvo/gateway-spool/requests | wc -l; systemctl is-active halvo-gateway.path || true"),
			b.exec("journalctl -u halvo-gateway.service -u halvo-gateway.path --no-pager | tail -20"))
	}
	b.exec("sleep 3")
	out := b.exec("systemctl is-active halvo-gateway.path; cat /root/victim; echo; ls /var/lib/halvo/gateway-spool/quarantine | wc -l; ls /run/halvo-gateway/results | wc -l")
	lines := strings.Split(out, "\n")
	if len(lines) != 4 || lines[0] != "active" || lines[1] != "precious" || lines[2] != strconv.Itoa(held+1) {
		t.Fatalf("after the flood: %q, quarantined before it: %d", out, held)
	}
	if n, err := strconv.Atoi(lines[3]); err != nil || n == 0 || n > 4096 {
		t.Fatalf("%s results kept", lines[3])
	}
	if out := b.exec("journalctl -u halvo-gateway.service --no-pager"); strings.Contains(out, "runtimepw") || strings.Contains(out, "ownerpw") || !strings.Contains(out, "gateway request dropped") || !strings.Contains(out, "quarantined") {
		t.Fatalf("helper journal:\n%s", out)
	}

	// R4: prerm with a helper paused just before its unit operation: no
	// gateway instance runs once remove finishes, and the queued start
	// never happens.
	b.exec(`mkdir -p /etc/systemd/system/halvo-gateway.service.d
printf '[Service]\nExecStartPre=/bin/sleep 600\n' > /etc/systemd/system/halvo-gateway.service.d/pause.conf
systemctl daemon-reload
systemctl stop halvo-backup-gateway-proxy@` + s3 + `.service`)
	b.queue(s3, "proxy", "start")
	if !b.waitFor(`[ "$(systemctl show -p ActiveState --value halvo-gateway.service)" = activating ]`, 30) {
		t.Fatal("the helper did not start")
	}
	b.exec("/root/prerm remove")
	if out := b.exec("systemctl list-units --no-legend --state=active,activating,reloading 'halvo-backup-gateway*' 'halvo-gateway*' | wc -l; systemctl show -p ActiveState --value halvo-gateway.service"); out != "0\ninactive" && out != "0\nfailed" {
		t.Fatalf("after prerm: %s\n%s", out, b.exec("systemctl list-units --no-legend 'halvo-*' || true"))
	}
	b.exec("sleep 3")
	if out := b.exec("systemctl is-active halvo-backup-gateway-proxy@" + s3 + ".service || true"); out != "inactive" {
		t.Fatalf("a gateway came back after prerm: %s", out)
	}
}

// pinned returns the verified restic, rest-server and rclone for the
// container's platform, fetched once into the module's cache.
func (b *box) pinned() string {
	b.t.Helper()
	dir := filepath.Join(root(b.t), ".cache", "binaries", "linux-"+b.arch)
	for _, name := range []string{"restic", "rest-server", "rclone"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			continue
		}
		if err := binaries.Fetch(b.ctx, name, "linux/"+b.arch, dir); err != nil {
			b.t.Fatalf("fetch %s: %v", name, err)
		}
	}
	return dir
}

// Review R5 (TASK-0157 F6, SPEC-0012 D57): the packaged panel in its
// shipped sandbox and the packaged gateway units with the pinned
// rest-server and the real proxy provision a gateway_disk target whose root
// does not exist: create through the API, the target test (restic init by
// the panel below the root, credential login through the proxy, probe
// removal), then restic backup, forget and prune and the recovery file
// rotation below the root in exactly halvo.service's sandbox. The
// node-side backup of a server is the E2E backups suite's (it needs a node
// and a server).
func TestSystemdPackagedPanelDiskTarget(t *testing.T) {
	b := newBox(t)
	dir := b.pinned()
	for _, name := range []string{"restic", "rest-server", "rclone"} {
		b.copyIn(filepath.Join(dir, name), "/usr/lib/halvo/bin/"+name, 0o755)
	}
	ip := b.exec("hostname -I | awk '{print $1}'")
	const password = "correct horse battery staple 42"
	b.exec(`install -d -m 0755 -o halvo -g halvo /srv/halvo-elsewhere
install -d -m 0750 -o root -g halvo /etc/halvo/tls
cd /etc/halvo/tls
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 2 -subj /CN=panel -addext subjectAltName=IP:127.0.0.1 -keyout key.pem -out cert.pem 2>/dev/null
chown root:halvo key.pem cert.pem && chmod 0640 key.pem cert.pem
cat > /etc/halvo/halvo.env <<'ENV'
HALVO_LISTEN=127.0.0.1:9443
HALVO_PUBLIC_URL=https://127.0.0.1:9443
HALVO_TLS_CERT_FILE=/etc/halvo/tls/cert.pem
HALVO_TLS_KEY_FILE=/etc/halvo/tls/key.pem
HALVO_SELF_UPDATE=disabled
ENV
chown root:halvo /etc/halvo/halvo.env && chmod 0640 /etc/halvo/halvo.env
printf '%s\n' '` + password + `' | /usr/bin/halvo user create --username admin --email admin@example.test --root-admin >/dev/null
systemctl start halvo.service`)
	if !b.waitFor("curl -sfk https://127.0.0.1:9443/health/live >/dev/null", 60) {
		t.Fatalf("the panel did not start:\n%s", b.exec("journalctl -u halvo.service --no-pager | tail -30"))
	}
	api := func(method, path, body string) string {
		t.Helper()
		data := ""
		if body != "" {
			b.copyInBytes([]byte(body), "/root/body", 0o600)
			data = "--data-binary @/root/body "
		}
		return b.exec(`curl -sk -b /root/jar -c /root/jar -X ` + method + ` -H 'Content-Type: application/json' -w '\n%{http_code}' ` + data + `https://127.0.0.1:9443` + path)
	}
	if out := api("POST", "/api/client/auth/login", `{"identifier":"admin","password":"`+password+`"}`); !strings.HasSuffix(out, "\n200") {
		t.Fatalf("login: %s", out)
	}
	if out := api("POST", "/api/client/auth/sudo", `{"method":"password","password":"`+password+`"}`); !strings.HasSuffix(out, "\n200") {
		t.Fatalf("sudo: %s", out)
	}
	// The gateway's TLS identity (the operator's) and the target.
	b.exec(`install -d -m 0700 /root/gw && cd /root/gw
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 2 -subj /CN=gateway -addext subjectAltName=IP:` + ip + ` -keyout key.pem -out cert.pem 2>/dev/null`)
	ca := b.exec("cat /root/gw/cert.pem") + "\n"
	caJSON := strings.ReplaceAll(ca, "\n", `\n`)
	out := api("POST", "/api/application/backup-targets", `{"name":"disk","kind":"gateway_disk","root":"/srv/halvo-backups/disk","gateway_url":"https://`+ip+`:8443","gateway_ca_pem":"`+caJSON+`","allow_private_network":true,"min_free_bytes":0}`)
	if !strings.HasSuffix(out, "\n201") {
		t.Fatalf("create target: %s\n%s", out, b.exec("journalctl -u halvo.service --no-pager | tail -20"))
	}
	id := regexp.MustCompile(`"id":"(bkt_[0-9a-z]+)"`).FindStringSubmatch(out)
	if id == nil {
		t.Fatalf("no target id: %s", out)
	}
	target := id[1]
	// The operator's proxy configuration (docs/operator/backups.md).
	b.exec(`d=/etc/halvo/backup-gateways/` + target + `
install -d -m 0750 -o root -g halvo $d
install -m 0640 -o root -g halvo /root/gw/cert.pem $d/cert.pem
install -m 0640 -o root -g halvo /root/gw/key.pem $d/key.pem
cat > $d/proxy.json <<JSON
{"target_id":"` + target + `","listen":":8443","tls_cert":"$d/cert.pem","tls_key":"$d/key.pem","network":"unix",
 "upstream":"/run/halvo-backup-gateway/` + target + `/upstream.sock",
 "budgets_file":"/var/lib/halvo/backup-gateways/` + target + `/budgets.json",
 "htpasswd_file":"/var/lib/halvo/backup-gateways/` + target + `/htpasswd",
 "state_file":"/var/lib/halvo/backup-gateway-state/` + target + `.json"}
JSON
chown root:halvo $d/proxy.json && chmod 0640 $d/proxy.json`)
	var result string
	for range 6 {
		result = api("POST", "/api/application/backup-targets/"+target+"/test", "")
		if strings.Contains(result, `"ok":true`) {
			break
		}
		b.exec("sleep 5")
	}
	if !strings.Contains(result, `"ok":true`) {
		t.Fatalf("target test: %s\n%s\n%s", result, b.exec("journalctl -u halvo.service -u halvo-gateway.service --no-pager | tail -40"),
			b.exec("journalctl -u 'halvo-backup-gateway*' --no-pager | tail -30"))
	}
	if out := b.exec("stat -c '%U:%G %a' /srv/halvo-backups/disk; systemctl is-active halvo-backup-gateway@" + target + ".service halvo-backup-gateway-proxy@" + target + ".service; test -S /run/halvo-backup-gateway/" + target + "/upstream.sock && echo socket; ls -A /srv/halvo-backups/disk | grep -c '^rep_' || true"); out != "halvo:halvo 700\nactive\nactive\nsocket\n0" {
		t.Fatalf("after the target test: %s", out)
	}
	if out := b.exec("journalctl -u halvo.service --no-pager"); strings.Contains(out, "read-only file system") || strings.Contains(out, "permission denied") {
		t.Fatalf("the panel hit its sandbox:\n%s", out)
	}
	// The panel's other disk operations below the root (recovery files,
	// restic backup, forget and prune, repository removal) in exactly
	// halvo.service's sandbox: the shipped unit with only ExecStart and
	// Type replaced.
	b.copyInBytes([]byte(`#!/bin/sh
set -eu
R=/srv/halvo-backups/disk
export RESTIC_PASSWORD=probe-password HOME=/nonexistent
B="/usr/lib/halvo/bin/restic --no-cache -r $R/rep_probe"
$B init >/dev/null
echo one > /tmp/file && $B backup /tmp/file >/dev/null
echo two > /tmp/file && $B backup /tmp/file >/dev/null
$B forget --keep-last 1 --prune >/dev/null
test "$($B snapshots --json | grep -o '"short_id"' | wc -l)" = 1
mkdir -p $R/.halvo-recovery
printf old > $R/.halvo-recovery/.tmp && mv $R/.halvo-recovery/.tmp $R/.halvo-recovery/rep_probe.0000.json
printf new > $R/.halvo-recovery/.tmp && mv $R/.halvo-recovery/.tmp $R/.halvo-recovery/rep_probe.1111.json
rm $R/.halvo-recovery/rep_probe.0000.json
rm -rf $R/rep_probe
! touch /srv/halvo-elsewhere/escape 2>/dev/null
echo sandbox-ok
`), "/usr/local/bin/sandbox-probe", 0o755)
	b.exec(`sed -e 's#^ExecStart=.*#ExecStart=/usr/local/bin/sandbox-probe#' -e 's#^Type=.*#Type=oneshot#' -e '/^Restart/d' -e 's#^Description=.*#Description=halvo.service sandbox probe#' /usr/lib/systemd/system/halvo.service > /etc/systemd/system/halvo-sandbox-probe.service
systemctl daemon-reload`)
	if out, code := b.try("systemctl start halvo-sandbox-probe.service && journalctl -u halvo-sandbox-probe.service --no-pager | grep -c sandbox-ok"); code != 0 || out != "1" {
		t.Fatalf("panel sandbox operations: %s\n%s", out, b.exec("journalctl -u halvo-sandbox-probe.service --no-pager | tail -20"))
	}
	if out := b.exec("ls -A /srv/halvo-backups/disk/.halvo-recovery; test ! -e /srv/halvo-elsewhere/escape && echo no-escape"); out != "rep_probe.1111.json\nno-escape" {
		t.Fatalf("after the sandbox probe: %s", out)
	}
}
