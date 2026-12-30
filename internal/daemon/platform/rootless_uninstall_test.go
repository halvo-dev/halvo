//go:build !halvo_e2e

package platform

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// halvod uninstall --purge removes the mounts for a rootless Docker before it
// deletes, and asks that Docker for the networks.
//
// Task: TASK-0585 AC-01
func TestUninstallPurgeRootless(t *testing.T) {
	c, base := purgeHost(t)
	saved := rootlessBindDir
	t.Cleanup(func() { rootlessBindDir = saved })
	real, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	rootlessBindDir = filepath.Join(real, "rootless")
	if err := os.Mkdir(rootlessBindDir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(c.StateDir, dockerRootlessMarker)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mount := filepath.Join(rootlessBindDir, "srv", "servers", "a", bindName)
	c.DockerMode, c.DockerHost = config.DockerRootless, "unix:///run/user/995/docker.sock"
	for _, stuck := range []bool{true, false} {
		sys := &scriptSystem{out: map[string]string{"docker --host " + c.DockerHost + " network ls": "halvo\n"}}
		mounts := &fakeMounts{points: []string{mount}}
		if stuck {
			mounts.fail = map[string]error{mount: errors.New("busy")}
		}
		var out bytes.Buffer
		o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: sys, Containers: &noContainers{}, PanelInstalled: noPanel, DpkgLock: freeLock,
			EnvFile: filepath.Join(base, "halvod.env"), TLSDir: filepath.Join(base, "tls"), InstallLog: filepath.Join(base, "log")}
		mounts.attach(&o)
		code := Uninstall(t.Context(), o)
		if stuck {
			if code == 0 || sys.has("rm -rf") {
				t.Errorf("deleted with a mount left: %d, %q", code, sys.calls)
			}
			continue
		}
		if code != 0 || len(mounts.points) != 0 || !sys.has("rm -rf --one-file-system -- "+rootlessBindDir) || !sys.has("rm -rf --one-file-system -- "+marker) || !sys.has("docker --host "+c.DockerHost+" network rm -- halvo") {
			t.Errorf("%d, %v, %q: %s", code, mounts.points, sys.calls, out.String())
		}
	}
}
