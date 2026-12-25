package docker

import (
	"errors"
	"slices"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/moby/moby/api/types/mount"
)

type fakeIdentity struct {
	machineErr error
	asked      []string
}

func (f *fakeIdentity) Accounts() (string, string) {
	return "/var/lib/halvo/etc/passwd", "/var/lib/halvo/etc/group"
}
func (f *fakeIdentity) MachineID(id string) (string, error) {
	f.asked = append(f.asked, id)
	return "/var/lib/halvo/machine-id/" + id, f.machineErr
}

// SPEC-0014 D8, D9: TZ is the configured zone (UTC without one); passwd,
// group and the server's own machine ID are read-only binds, the host's
// /etc/machine-id is never a source.
func TestIdentityMountsAndTimezone(t *testing.T) {
	s := dockerSpec()
	identity := &fakeIdentity{}
	r := &Runtime{config: Config{UID: 988, GID: 988, Policy: testPolicy(s.GetImage()), LogMaxSize: "10m", LogMaxFile: 3, Timezone: "Europe/Berlin", Identity: identity}}
	options, err := r.createOptions(s, runtime.Launch{Command: "command", Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, Volume: "/var/lib/halvo/servers/" + s.GetServerId(), HeapMiB: 32}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(options.Config.Env, "TZ=Europe/Berlin") || slices.Contains(options.Config.Env, "TZ=UTC") {
		t.Fatalf("env %q", options.Config.Env)
	}
	passwdPath, groupPath := identity.Accounts()
	want := map[string]string{"/etc/passwd": passwdPath, "/etc/group": groupPath, "/etc/machine-id": "/var/lib/halvo/machine-id/" + s.GetServerId()}
	found := 0
	for _, m := range options.HostConfig.Mounts {
		if m.Source == "/etc/machine-id" {
			t.Fatal("host machine ID mounted")
		}
		source, ok := want[m.Target]
		if !ok {
			continue
		}
		found++
		if m.Source != source || !m.ReadOnly || m.Type != mount.TypeBind || m.BindOptions == nil || !m.BindOptions.NonRecursive {
			t.Fatalf("%s: %+v", m.Target, m)
		}
	}
	if found != 3 || len(identity.asked) != 1 || identity.asked[0] != s.GetServerId() {
		t.Fatalf("identity mounts %d %v", found, identity.asked)
	}
	// A machine ID that cannot be written fails the create, never a
	// container with the image's (or the host's) ID.
	identity.machineErr = errors.New("disk full")
	if _, err = r.createOptions(s, runtime.Launch{Command: "command", Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, HeapMiB: 32}, nil); runtime.Code(err) != "runtime_failed" {
		t.Fatal(err)
	}
	r.config.Identity, r.config.Timezone = nil, ""
	options, err = r.createOptions(s, runtime.Launch{Command: "command", Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, HeapMiB: 32}, nil)
	if err != nil || !slices.Contains(options.Config.Env, "TZ=UTC") || len(options.HostConfig.Mounts) != 0 {
		t.Fatal(options.Config.Env, options.HostConfig.Mounts, err)
	}
}
