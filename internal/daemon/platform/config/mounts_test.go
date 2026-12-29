package config

import (
	"slices"
	"testing"
)

// SPEC-0011 D16, D33: --mount-root is repeatable, defaults to none, and a
// root that is, contains or lies beneath a system or Halvo directory is
// refused at start (run and doctor).
func TestMountRoots(t *testing.T) {
	base := []string{"run", "--dev", "--listen", "127.0.0.1:8443"}
	c, err := Parse(base)
	if err != nil || len(c.MountRoots) != 0 {
		t.Fatalf("default: %v %v", c.MountRoots, err)
	}
	c, err = Parse(append(slices.Clone(base), "--mount-root", "/srv/halvo/mounts", "--mount-root", "/data/shared"))
	if err != nil || !slices.Equal(c.MountRoots, []string{"/srv/halvo/mounts", "/data/shared"}) {
		t.Fatalf("roots: %v %v", c.MountRoots, err)
	}
	if c, err = Parse([]string{"doctor", "--mount-root", "/srv/halvo/mounts"}); err != nil || len(c.MountRoots) != 1 {
		t.Fatalf("doctor: %v %v", c.MountRoots, err)
	}
	tls := func(root string) []string {
		return []string{"run", "--listen", "127.0.0.1:8443", "--tls-cert", "/certs/node.pem", "--tls-key", "/certs/node.key", "--mount-root", root}
	}
	if _, err := Parse(tls("/srv/halvo/mounts")); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"", "/", "relative", "/srv/", "/etc", "/etc/halvo", "/var/lib/halvod", "/var/lib/halvod/servers/x", "/var/lib/halvod/acme", "/var/lib/halvo", "/var/lib/halvo/panel", "/var/lib", "/var/lib/docker", "/usr/local", "/proc", "/run", "/srv/halvo/../../etc", "/certs"} {
		if _, err := Parse(tls(root)); err == nil {
			t.Errorf("accepted --mount-root %q", root)
		}
	}
	if _, err := Parse(append(slices.Clone(base), "--mount-root", "/srv/backups", "--backups-dir", "/srv/backups/halvo")); err == nil {
		t.Fatal("a root containing --backups-dir accepted")
	}
	if _, err := Parse(append(slices.Clone(base), "--mount-root", "/srv/servers/x", "--servers-dir", "/srv/servers")); err == nil {
		t.Fatal("a root beneath --servers-dir accepted")
	}
}

func TestOwnDirs(t *testing.T) {
	c := Config{StateDir: "/var/lib/halvod", ServersDir: "/srv/servers", BackupsDir: "/srv/backups", VolumeDir: "/var/lib/halvod/volumes", InstallLogDir: "/var/log/halvo", MountStagingDir: "/run/halvo/mounts", TLSCert: "/etc/halvo/tls/cert.pem", TLSKey: "/opt/keys/key.pem"}
	if got := c.OwnDirs(); !slices.Equal(got, []string{"/var/lib/halvod", "/srv/servers", "/srv/backups", "/var/lib/halvod/volumes", "/var/log/halvo", "/run/halvo/mounts", "/var/lib/halvo", "/etc/halvo/tls", "/opt/keys"}) {
		t.Fatal(got)
	}
}

// Review L2, L5: --mount-owner-uid (nonzero, not the container UID) and
// --mount-staging-dir (default /run/halvo/mounts, never inside a root).
func TestMountOwnerAndStagingFlags(t *testing.T) {
	base := []string{"run", "--dev", "--listen", "127.0.0.1:8443"}
	c, err := Parse(base)
	if err != nil || c.MountStagingDir != "/run/halvo/mounts" || len(c.MountOwners) != 0 {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	c, err = Parse(append(slices.Clone(base), "--mount-owner-uid", "1000", "--mount-owner-uid", "1001", "--mount-staging-dir", "/srv/staging"))
	if err != nil || !slices.Equal(c.MountOwners, []uint32{1000, 1001}) || c.MountStagingDir != "/srv/staging" {
		t.Fatalf("flags: %+v %v", c, err)
	}
	for _, args := range [][]string{
		{"--mount-owner-uid", "0"}, {"--mount-owner-uid", "988"}, {"--mount-owner-uid", "x"}, {"--mount-owner-uid", "4294967295"},
		{"--mount-staging-dir", "relative"}, {"--mount-staging-dir", "/srv/s/"},
		{"--mount-staging-dir", "/srv/m/staging", "--mount-root", "/srv/m"},
	} {
		if _, err := Parse(append(slices.Clone(base), args...)); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

// SPEC-0017 D6: mounts among the files of a server are the operator's own
// decision, off by default; the environment form sets it too.
//
// Task: TASK-0558 AC-02
func TestDataMountTargets(t *testing.T) {
	if c, err := ParseEnv(devRun, Env{}); err != nil || c.DataMountTargets {
		t.Fatalf("default: %v %v", c.DataMountTargets, err)
	}
	if c, err := ParseEnv(append(slices.Clone(devRun), "--allow-data-mount-targets"), Env{}); err != nil || !c.DataMountTargets {
		t.Fatalf("flag: %v %v", c.DataMountTargets, err)
	}
	for value, want := range map[string]bool{"true": true, "false": false} {
		if c, err := ParseEnv(devRun, envOf(map[string]string{"HALVOD_ALLOW_DATA_MOUNT_TARGETS": value})); err != nil || c.DataMountTargets != want {
			t.Fatalf("environment %s: %v %v", value, c.DataMountTargets, err)
		}
	}
}
