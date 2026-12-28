//go:build linux && halvo_root

package docker

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// The native stop sends the stop signal of the image, which Docker copies to the
// container. A server that does not end is killed after the stop timeout.
//
// Task: TASK-0556 AC-01
func TestRootNativeStop(t *testing.T) {
	n := newEggNode(t)
	const image = "halvo/test-stopsignal:task-0556"
	dir := t.TempDir()
	dockerfile := "FROM halvo/test-installer:m2\nSTOPSIGNAL SIGQUIT\nENTRYPOINT [\"/bin/ash\", \"-c\", \"exec /bin/ash -c \\\"$STARTUP\\\"\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := buildTagged(t.Context(), n.r.client, dir, image, []string{"Dockerfile"}); err != nil {
		t.Fatal(err)
	}
	n.allow(image)
	for name, tc := range map[string]struct {
		onQuit string
		exit   int
	}{
		"ends":    {"echo saved > saved; exit 7", 7},
		"ignores": {"echo saved > saved", 137},
	} {
		s := shellSpec(image, "trap '"+tc.onQuit+"' QUIT; trap 'echo wrong > saved' TERM INT; echo Halvo test server ready; while true; do sleep 0.2; done", 128)
		s.Stop, s.StopTimeoutSeconds = &daemonv1.StopMethod{Method: &daemonv1.StopMethod_Native{Native: &daemonv1.NativeStop{}}}, 5
		id := s.GetServerId()
		for _, action := range []string{"create", "start", "stop"} {
			began := time.Now()
			if got := n.wait(n.submit(s, cmd(action, id, 1, false)), time.Minute); got.ErrorCode != "" {
				t.Fatalf("%s: %s %+v", name, action, got)
			}
			if took := time.Since(began); action == "stop" && tc.exit == 137 && took < 5*time.Second {
				t.Errorf("%s: killed after %s", name, took)
			}
		}
		if state := n.inspect(id).State; state.Running || state.ExitCode != tc.exit {
			t.Errorf("%s: %+v, want exit code %d", name, state, tc.exit)
		}
		if b, err := os.ReadFile(filepath.Join(n.volumes.Mountpoint(id), "saved")); err != nil || string(b) != "saved\n" {
			t.Errorf("%s: %q, %v", name, b, err)
		}
	}
}
