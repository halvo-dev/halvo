package platform

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/mounts"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0011 D38: halvod doctor checks that the doctor process and the
// running halvod (as recorded at its start) share PID 1's mount namespace;
// a private one fails with --mount-root and warns without.
func TestMountNamespaceCheck(t *testing.T) {
	dir := t.TempDir()
	host := func() (bool, error) { return true, nil }
	private := func() (bool, error) { return false, nil }
	broken := func() (bool, error) { return false, errors.New("no /proc") }
	roots := []string{"/srv/halvo/mounts"}
	if c := mountNamespaceCheck(dir, roots, host); c.ID != "mount_namespace" || c.Status != doctor.OK {
		t.Fatalf("host, no record: %+v", c)
	}
	for _, tc := range []struct {
		same   func() (bool, error)
		record string
		roots  []string
		want   string
	}{
		{host, namespaceHost, roots, doctor.OK},
		{private, namespaceHost, roots, doctor.Failed},
		{private, "", nil, doctor.Warning},
		{broken, "", roots, doctor.Failed},
		{broken, "", nil, doctor.OK},
		{host, namespacePrivate, roots, doctor.Failed},
		{host, namespacePrivate, nil, doctor.Warning},
	} {
		_ = os.Remove(filepath.Join(dir, mountNamespaceFile))
		if tc.record != "" {
			if err := persistStateFile(dir, mountNamespaceFile, tc.record); err != nil {
				t.Fatal(err)
			}
		}
		c := mountNamespaceCheck(dir, tc.roots, tc.same)
		if c.Status != tc.want || (c.Status != doctor.OK && (c.Detail == "" || c.Fix == "")) {
			t.Errorf("record %q roots %v: %+v", tc.record, tc.roots, c)
		}
	}
}

// SPEC-0017 D6: only the operator's flag lets a target below the data directory
// of a server pass. The node here has no --mount-root, so the mount that the
// flag lets pass is skipped for that instead.
//
// Task: TASK-0558 AC-02
func TestDataMountTargetsReachTheStager(t *testing.T) {
	for allowed, want := range map[bool]string{false: mounts.ReasonNotAllowed, true: mounts.ReasonInvalid} {
		stager, err := newMounts(t.Context(), config.Config{StateDir: t.TempDir(), MountStagingDir: "/run/halvo/mounts", DataMountTargets: allowed}, 0, &idleRuntime{}, "/var/lib/docker", idmap.Mapping{}, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		mount := &daemonv1.Mount{MountId: ids.New(ids.Mount), SourcePath: "/srv/mounts/maps", TargetPath: "/home/container/maps"}
		binds, skipped := stager.Prepare(ids.New(ids.Server), []*daemonv1.Mount{mount}, map[string]string{mount.GetMountId(): mount.GetTargetPath()}, func(string) bool { return true })
		if len(binds) != 0 || len(skipped) != 1 || skipped[0].GetReason() != want {
			t.Errorf("flag %v: binds %v, skipped %v", allowed, binds, skipped)
		}
	}
}
