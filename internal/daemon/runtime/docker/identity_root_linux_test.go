//go:build linux && halvo_root

package docker

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/accounts"
	"github.com/moby/moby/client"
)

// SPEC-0014 AC-12, D8, D9 (S-15/T-C08): a real server container sees the
// daemon's passwd and group and its own machine ID, all read-only, never
// the host's machine ID, and TZ is the configured zone.
// AC: SPEC-0014 AC-12
func TestRootIdentityMountsAndTimezone(t *testing.T) {
	n := newEggNode(t)
	state := t.TempDir()
	files, err := accounts.Write(state, 988, 988)
	if err != nil {
		t.Fatal(err)
	}
	n.r.config.Identity, n.r.config.Timezone = files, "America/Argentina/Buenos_Aires"
	spec := plainSpec(256)
	id := spec.GetServerId()
	if got := n.wait(n.submit(spec, cmd("create", id, 1, false)), 3*time.Minute); got.ErrorCode != "" {
		t.Fatalf("create %+v", got)
	}
	if got := n.wait(n.submit(spec, cmd("start", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("start %+v", got)
	}
	insp, err := n.r.client.ContainerInspect(t.Context(), "halvo-"+id, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pid := insp.Container.State.Pid
	inside := filepath.Join("/proc", strconv.Itoa(pid), "root")
	passwd, group := accounts.Content(988, 988)
	machineID, err := files.MachineID(id)
	if err != nil {
		t.Fatal(err)
	}
	wantID, err := os.ReadFile(machineID) //nolint:gosec // test: the daemon's file
	if err != nil {
		t.Fatal(err)
	}
	for target, want := range map[string][]byte{"/etc/passwd": passwd, "/etc/group": group, "/etc/machine-id": wantID} {
		got, err := os.ReadFile(filepath.Join(inside, target)) //nolint:gosec // test: the container root
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s in the container: %q, want %q (%v)", target, got, want, err)
		}
		wantOptions(t, pid, target, []string{"ro"}, []string{"rw"})
	}
	if host, err := os.ReadFile("/etc/machine-id"); err == nil && bytes.Equal(bytes.TrimSpace(host), bytes.TrimSpace(wantID)) {
		t.Fatal("the host's machine ID reached the container")
	}
	if !accounts.ValidMachineID(wantID) {
		t.Fatalf("machine ID %q", wantID)
	}
	environ, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
	if err != nil {
		t.Fatal(err)
	}
	vars := bytes.Split(environ, []byte{0})
	if !containsVar(vars, "TZ=America/Argentina/Buenos_Aires") || containsVar(vars, "TZ=UTC") {
		t.Fatalf("environment %q", environ)
	}
	// The container user resolves by name (getent through the mounted files).
	if b, err := os.ReadFile(filepath.Join(inside, "etc", "passwd")); err != nil || !bytes.Contains(b, []byte("container:x:988:988:container:/home/container:")) { //nolint:gosec // test: the container root
		t.Fatalf("passwd %q %v", b, err)
	}
	// Stable: a second lookup (a recreated container) keeps the ID.
	again, err := files.MachineID(id)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(again); again != machineID || !bytes.Equal(b, wantID) { //nolint:gosec // test: the daemon's file
		t.Fatalf("machine ID changed: %q", b)
	}
}

func containsVar(vars [][]byte, want string) bool {
	for _, v := range vars {
		if string(v) == want {
			return true
		}
	}
	return false
}
