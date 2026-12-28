package config

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/image"
)

func TestRunDefaultsAndArgv(t *testing.T) {
	c, err := Parse([]string{"run", "--dev", "--listen", "127.0.0.1:8443"})
	if err != nil {
		t.Fatal(err)
	}
	// SPEC-0002 D15: the exact list has no default any more.
	if c.UID != 988 || c.GID != 988 || c.StateDir != "/var/lib/halvod" || c.UpdateDir != "/var/lib/halvod" || c.LogBytes != 30<<20 || c.DiskReserve != 1<<30 || len(c.Images) != 0 {
		t.Fatalf("defaults: %+v", c)
	}
	c, err = Parse([]string{"run", "--dev", "--listen", "[::1]:8443", "--allowed-image", "a:1", "--allowed-image", "b:2"})
	if err != nil || len(c.Images) != 2 {
		t.Fatal(c, err)
	}
	for _, args := range [][]string{{"run"}, {"run", "--dev"}, {"run", "--dev", "--listen", "0.0.0.0:8443"}, {"run", "--dev", "--listen", "127.0.0.1:8443", "--container-uid", "0"}, {"run", "--dev", "--listen", "127.0.0.1:8443", "--container-gid", "0"}, {"run", "--dev", "--listen", "127.0.0.1:8443", "--disk-reserve", "0"}, {"run", "--dev", "--listen", "127.0.0.1:8443", "--log-max-file", "-1"}, {"enroll", "--panel", "http://192.168.1.1", "--token", "secret", "--dev"}, {"enroll", "--panel", "https://panel.test"}, {"enroll", "--panel", "http://127.0.0.1", "--token", "secret"}, {"run", "extra"}} {
		if _, err = Parse(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	c, err = Parse([]string{"enroll", "--panel", "http://127.0.0.1:8080", "--token", "secret", "--dev", "--force"})
	if err != nil || !c.Force || c.Token.Reveal() != "secret" {
		t.Fatal(c, err)
	}
}

// TASK-0186: enroll --fingerprint takes the panel's colon form or bare hex
// and refuses anything that is not a SHA-256; the other commands have no
// such flag.
func TestEnrollFingerprint(t *testing.T) {
	fp := strings.Repeat("AB:", 31) + "AB"
	for _, in := range []string{fp, strings.ToLower(strings.ReplaceAll(fp, ":", ""))} {
		c, err := Parse([]string{"enroll", "--env-file", "", "--panel", "https://panel.test", "--token", "secret", "--fingerprint", in})
		if err != nil || !bytes.Equal(c.Fingerprint, bytes.Repeat([]byte{0xAB}, 32)) {
			t.Fatalf("%q: %x %v", in, c.Fingerprint, err)
		}
	}
	c, err := Parse([]string{"enroll", "--env-file", "", "--panel", "https://panel.test", "--token", "secret"})
	if err != nil || c.Fingerprint != nil {
		t.Fatalf("no pin: %x %v", c.Fingerprint, err)
	}
	for _, bad := range []string{"AB", strings.Repeat("AB", 33), strings.Repeat("XY", 32)} {
		if _, err := Parse([]string{"enroll", "--env-file", "", "--panel", "https://panel.test", "--token", "secret", "--fingerprint", bad}); err == nil || !strings.Contains(err.Error(), "--fingerprint must be a SHA-256 fingerprint") {
			t.Fatalf("accepted %q: %v", bad, err)
		}
	}
	if _, err := Parse([]string{"run", "--dev", "--listen", "127.0.0.1:8443", "--fingerprint", fp}); err == nil {
		t.Fatal("run accepted --fingerprint")
	}
}

// TASK-0013: --docker-root-dir overrides the disk probe path (D21) only in dev
// mode; production always probes the root directory Docker reports.
func TestDockerRootDirIsDevOnly(t *testing.T) {
	c, err := Parse([]string{"run", "--dev", "--listen", "127.0.0.1:8443"})
	if err != nil || c.DockerRootDir != "" {
		t.Fatalf("default: %q %v", c.DockerRootDir, err)
	}
	c, err = Parse([]string{"run", "--dev", "--listen", "127.0.0.1:8443", "--docker-root-dir", "/srv/probe"})
	if err != nil || c.DockerRootDir != "/srv/probe" {
		t.Fatalf("dev override: %q %v", c.DockerRootDir, err)
	}
	for _, args := range [][]string{
		{"run", "--listen", "127.0.0.1:8443", "--tls-cert", "c.pem", "--tls-key", "k.pem", "--docker-root-dir", "/srv/probe"},
		{"run", "--dev", "--listen", "127.0.0.1:8443", "--docker-root-dir", "relative/probe"},
		{"enroll", "--panel", "http://127.0.0.1:8080", "--token", "secret", "--dev", "--docker-root-dir", "/srv/probe"},
	} {
		if _, err = Parse(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	_, err = Parse([]string{"run", "--listen", "127.0.0.1:8443", "--tls-cert", "c.pem", "--tls-key", "k.pem", "--docker-root-dir", "/srv/probe"})
	if err == nil || !strings.Contains(err.Error(), "--docker-root-dir") || !strings.Contains(err.Error(), "--dev") {
		t.Fatalf("error does not name the flag and --dev: %v", err)
	}
}

// SPEC-0002 § CLI: the egg flags, their defaults and their validation.
func TestEggFlags(t *testing.T) {
	base := []string{"run", "--dev", "--listen", "127.0.0.1:8443"}
	c, err := Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	if c.VolumeDir != "/var/lib/halvod/volumes" || c.ServersDir != "/var/lib/halvod/servers" || c.InstallLogDir != "/var/lib/halvod/install-logs" || c.BackupsDir != "/var/lib/halvod/backups" || c.ImageMaxCompressed != 4<<30 ||
		c.BridgeIPv4.String() != "172.29.0.0/16" || c.BridgeIPv6.String() != "fd48:616c:766f::/64" || c.InstallerMemory != 1024<<20 || c.InstallerScratch != 4<<30 || c.UsernsRemapUser != "dockremap" || !slices.Equal(c.ImagePrefixes, image.DefaultPrefixes()) {
		t.Fatalf("defaults: %+v", c)
	}
	c, err = Parse(append(base, "--allowed-image-prefix", "registry.example.com/eggs/", "--allowed-image", "halvo/test-server:m1"))
	if err != nil || len(c.ImagePrefixes) != 1 || c.ImagePrefixes[0] != "registry.example.com/eggs/" || c.Images[0] != "halvo/test-server:m1" {
		t.Fatalf("prefix replaces the defaults: %+v %v", c.ImagePrefixes, err)
	}
	for _, extra := range [][]string{
		{"--allowed-image-prefix", "ghcr.io/pterodactyl/yolks"},
		{"--allowed-image-prefix", "pterodactyl/"},
		{"--allowed-image", "no-tag"},
		{"--volume-dir", "relative"},
		{"--servers-dir", "/var/lib/halvod/volumes/x"},
		{"--image-max-compressed", "0"},
		{"--installer-memory", "1m"},
		{"--installer-scratch", "255MiB"},
		{"--installer-scratch", "68719476737"},
		{"--installer-scratch", "0"},
		{"--installer-scratch", "-1"},
		{"--installer-scratch", ""},
		{"--bridge-ipv4-subnet", "172.29.0.1/16"},
		{"--bridge-ipv4-subnet", "fd00::/64"},
		{"--bridge-ipv6-subnet", "10.0.0.0/8"},
		{"--userns-remap-user", "a:b"},
	} {
		if _, err = Parse(append(append([]string{}, base...), extra...)); err == nil {
			t.Errorf("accepted %v", extra)
		}
	}
}

// D69: the budget of a writable installer is set per node, for `halvod run` and
// what else reads the same configuration, within fixed bounds.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestInstallerScratchFlag(t *testing.T) {
	for value, want := range map[string]uint64{"256MiB": 256 << 20, "8GiB": 8 << 30, "64GiB": 64 << 30, "1073741824": 1 << 30} {
		for _, command := range [][]string{{"run", "--dev", "--listen", "127.0.0.1:8443"}, {"doctor"}} {
			if c, err := Parse(append(command, "--installer-scratch", value)); err != nil || c.InstallerScratch != want {
				t.Errorf("%s %s: %d, %v", command[0], value, c.InstallerScratch, err)
			}
		}
	}
	_, err := Parse([]string{"doctor", "--installer-scratch", "1TiB"})
	if err == nil || err.Error() != "--installer-scratch must be between 256 MiB and 64 GiB" {
		t.Errorf("the error does not name the range: %v", err)
	}
}

// SPEC-0017 D12: auto keeps TLS-ALPN-01 on port 443, so a node that works
// today is not changed; every other port, which halvod refused before,
// gets HTTP-01 on port 80.
// Task: TASK-0583 AC-03
func TestACMEChallenge(t *testing.T) {
	domain := []string{"--tls-acme-domain", "node1.example.com"}
	for _, tc := range []struct {
		args              []string
		challenge, listen string
	}{
		{[]string{"--listen", ":443"}, "tls-alpn-01", ":80"},
		{[]string{"--listen", "[::]:443", "--tls-acme-challenge", "auto"}, "tls-alpn-01", ":80"},
		{[]string{"--listen", ":443", "--tls-acme-challenge", "http-01"}, "http-01", ":80"},
		{nil, "http-01", ":80"},
		{[]string{"--listen", ":9443", "--tls-acme-http-listen", "127.0.0.1:8081"}, "http-01", "127.0.0.1:8081"},
		{[]string{"--tls-acme-http-listen", "[::1]:8081"}, "http-01", "[::1]:8081"},
		// Not used by TLS-ALPN-01, so not in its way either.
		{[]string{"--listen", ":443", "--tls-acme-http-listen", ":443"}, "tls-alpn-01", ":443"},
	} {
		for _, command := range []string{"run", "doctor"} {
			c, err := Parse(append(append([]string{command}, domain...), tc.args...))
			if err != nil || c.TLSACMEDomain != "node1.example.com" || c.TLSACMEDir != DefaultACMEDir || c.TLSACMEChallenge != tc.challenge || c.TLSACMEHTTPListen != tc.listen {
				t.Errorf("%s %v: %q on %q for %q: %v", command, tc.args, c.TLSACMEChallenge, c.TLSACMEHTTPListen, c.TLSACMEDomain, err)
			}
		}
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--tls-acme-challenge", "tls-alpn-01"}, "for port 8443 use --tls-acme-challenge http-01, or --tls-cert and --tls-key"},
		{[]string{"--tls-acme-challenge", "dns-01"}, "must be auto, tls-alpn-01 or http-01"},
		{[]string{"--tls-acme-challenge", ""}, "must be auto, tls-alpn-01 or http-01"},
		{[]string{"--tls-acme-http-listen", ""}, "--tls-acme-http-listen must be"},
		{[]string{"--tls-acme-http-listen", "80"}, "--tls-acme-http-listen must be"},
		{[]string{"--tls-acme-http-listen", ":0"}, "--tls-acme-http-listen must be"},
		{[]string{"--tls-acme-http-listen", ":http"}, "--tls-acme-http-listen must be"},
		{[]string{"--tls-acme-http-listen", "localhost:80"}, "--tls-acme-http-listen must be"},
		{[]string{"--tls-acme-http-listen", "127.0.0.1:8443"}, "needs its own port: 8443"},
		{[]string{"--tls-acme-http-listen", ":2022"}, "needs its own port: 2022"},
	} {
		if _, err := Parse(append(append([]string{"run"}, domain...), tc.args...)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v, want %q", tc.args, err, tc.want)
		}
		// The doctor reports on orders only when halvod run would order.
		if c, err := Parse(append(append([]string{"doctor"}, domain...), tc.args...)); err != nil || c.TLSACMEDomain != "" {
			t.Errorf("doctor %v: domain %q %v", tc.args, c.TLSACMEDomain, err)
		}
	}
	if _, err := Parse([]string{"run", "--tls-cert", "c.pem", "--tls-key", "k.pem", "--tls-acme-challenge", "x"}); err == nil {
		t.Error("an unknown challenge without a domain was accepted")
	}
}

// SPEC-0012 D52: the data-path TLS settings. Certificate files still work;
// an ACME domain excludes the files (its challenges: TestACMEChallenge);
// without either, cleartext needs --dev on loopback.
func TestDataPathTLS(t *testing.T) {
	c, err := Parse([]string{"run", "--listen", ":443", "--tls-acme-domain", "Node1.Example.COM."})
	if err != nil || c.TLSACMEDomain != "node1.example.com" || c.TLSACMEDir != DefaultACMEDir || c.TLSCert != "" {
		t.Fatalf("ACME on 443: %q %q %v", c.TLSACMEDomain, c.TLSACMEDir, err)
	}
	if !slices.Contains(c.OwnDirs(), DefaultACMEDir) {
		t.Fatalf("the ACME cache is no own directory: %v", c.OwnDirs())
	}
	if c, err = Parse([]string{"run", "--listen", "[::]:443", "--tls-acme-domain", "node1.example.com"}); err != nil || c.TLSACMEDomain == "" {
		t.Fatalf("ACME on [::]:443: %v", err)
	}
	if c, err = Parse([]string{"run", "--tls-cert", "/etc/halvo/halvod-tls/halvod.crt", "--tls-key", "/etc/halvo/halvod-tls/halvod.key"}); err != nil || c.TLSCert == "" || c.TLSACMEDomain != "" || c.Listen != ":8443" {
		t.Fatalf("files: %+v %v", c, err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"run", "--listen", ":443", "--tls-acme-domain", "node1.example.com", "--tls-cert", "c.pem", "--tls-key", "k.pem"}, "exclude each other"},
		{[]string{"run", "--listen", ":443", "--tls-acme-domain", "node1.example.com", "--tls-cert", "c.pem"}, "exclude each other"},
		{[]string{"run", "--listen", ":443", "--tls-acme-domain", "192.0.2.10"}, "DNS name"},
		{[]string{"run", "--listen", ":443", "--tls-acme-domain", "300.1.1.1"}, "DNS name"},
		{[]string{"run", "--listen", ":443", "--tls-acme-domain", "::1"}, "DNS name"},
		{[]string{"run", "--listen", ":443", "--tls-acme-domain", "-node.example.com"}, "DNS name"},
		{[]string{"run", "--listen", ":443", "--tls-acme-domain", "*.example.com"}, "DNS name"},
		{[]string{"run", "--listen", ":443", "--tls-acme-domain", "localhost"}, "DNS name"},
		{[]string{"run", "--listen", ":443", "--tls-acme-domain", "node1.example.com:443"}, "DNS name"},
		{[]string{"run"}, "certificate and key required"},
		{[]string{"run", "--tls-cert", "c.pem"}, "certificate and key required"},
		{[]string{"run", "--listen", "0.0.0.0:8443", "--dev"}, "cleartext needs --dev and a loopback listener"},
	} {
		if _, err := Parse(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v, want %q", tc.args, err, tc.want)
		}
	}
	// Cleartext stays possible only with --dev on loopback.
	if c, err = Parse([]string{"run", "--dev", "--listen", "127.0.0.1:8443"}); err != nil || c.TLSCert != "" || c.TLSACMEDomain != "" {
		t.Fatalf("dev loopback: %v", err)
	}
}
