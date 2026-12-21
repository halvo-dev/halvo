package docker

import (
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/moby/moby/api/types/mount"
)

// SPEC-0011 D31: staged mounts are non-recursive rprivate binds of the
// staging point, read-only in Docker when read_only; a target outside
// /mnt/ or a malformed source is refused before any Docker call.
func TestCreateOptionsMounts(t *testing.T) {
	s := dockerSpec()
	r := &Runtime{config: Config{UID: 988, GID: 988, Policy: testPolicy(s.GetImage()), LogMaxSize: "10m", LogMaxFile: 3}}
	l := runtime.Launch{Argv: []string{"/halvo-test-server"}, HeapMiB: 32, Volume: "/var/lib/halvo/servers/" + s.GetServerId(), Mounts: []runtime.Mount{
		{Source: "/var/lib/halvo/mounts/srv/mnt_a", Target: "/mnt/maps", ReadOnly: true},
		{Source: "/var/lib/halvo/mounts/srv/mnt_b", Target: "/mnt/data"},
	}}
	options, err := r.createOptions(s, l, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := options.HostConfig.Mounts
	if len(got) != 3 || got[0].Target != "/home/container" {
		t.Fatalf("mounts %+v", got)
	}
	for i, want := range []mount.Mount{
		{Type: mount.TypeBind, Source: "/var/lib/halvo/mounts/srv/mnt_a", Target: "/mnt/maps", ReadOnly: true},
		{Type: mount.TypeBind, Source: "/var/lib/halvo/mounts/srv/mnt_b", Target: "/mnt/data"},
	} {
		m := got[i+1]
		if m.Type != want.Type || m.Source != want.Source || m.Target != want.Target || m.ReadOnly != want.ReadOnly || m.BindOptions == nil || !m.BindOptions.NonRecursive || m.BindOptions.Propagation != mount.PropagationRPrivate {
			t.Fatalf("mount %d: %+v %+v", i, m, m.BindOptions)
		}
	}
	for _, bad := range []runtime.Mount{
		{Source: "/var/lib/halvo/mounts/srv/mnt_a", Target: "/home/container/x"},
		{Source: "/var/lib/halvo/mounts/srv/mnt_a", Target: "/mnt"},
		{Source: "/var/lib/halvo/mounts/srv/mnt_a", Target: "/mnt/../etc"},
		{Source: "relative", Target: "/mnt/x"},
		{Source: "/var/lib/halvo/../../etc", Target: "/mnt/x"},
	} {
		l.Mounts = []runtime.Mount{bad}
		if _, err := r.createOptions(s, l, nil); runtime.Code(err) != "validation_failed" {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}
