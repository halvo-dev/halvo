package platform

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/resources"
)

// SPEC-0014 AC-05, D2, D37, D49: NodeRuntimeReport carries the orphans of
// the last refresh, io_weight_supported from the probe and TASK-0163's
// remote-settings fields; a changed orphan set is signaled once and
// written for the doctor, which reports it; an empty set clears it.
// AC: SPEC-0014 AC-05
func TestNodeRuntimeOrphansAndIOWeight(t *testing.T) {
	stateDir := t.TempDir()
	var list []*daemonv1.OrphanContainer
	var listErr error
	calls := 0
	n := newNodeRuntime(config.Config{StateDir: stateDir, NoRemoteSettings: true}, resources.IOWeightProbe{Supported: true, Mode: resources.IOWeightBFQ, Device: "7:0"}, func(context.Context) ([]*daemonv1.OrphanContainer, error) {
		calls++
		return list, listErr
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	list = []*daemonv1.OrphanContainer{{ContainerId: "c1", Name: "halvo-x\x1b[2J", ServerId: "srv_x"}}
	r := n.report(context.Background())
	if calls != 1 || len(r.GetOrphans()) != 1 || !r.GetIoWeightSupported() || !r.GetRemoteSettingsDisabled() || len(r.GetLockedFields()) == 0 {
		t.Fatalf("first report %v (calls %d)", r, calls)
	}
	select {
	case <-n.changed:
	default:
		t.Fatal("first refresh not signaled")
	}
	n.refresh(context.Background())
	select {
	case <-n.changed:
		t.Fatal("an unchanged set was signaled")
	default:
	}
	checks := lifecycleChecks(config.Config{StateDir: stateDir, ServersDir: t.TempDir()})
	byID := map[string]doctor.Check{}
	for _, c := range checks {
		byID[c.ID] = c
	}
	if c := byID["orphan_containers"]; c.Status != doctor.Warning || !strings.Contains(c.Detail, "srv_x") || strings.ContainsRune(c.Detail, '\x1b') {
		t.Fatalf("doctor orphans %+v", c)
	}
	// TASK-0558 AC-02: the panel learns what the operator allows.
	if r.GetDataMountTargetsAllowed() {
		t.Fatal("the node allows data mount targets without its flag")
	}
	if a := newNodeRuntime(config.Config{StateDir: stateDir, DataMountTargets: true}, resources.IOWeightProbe{}, nil, nil).report(context.Background()); !a.GetDataMountTargetsAllowed() {
		t.Fatal("the flag is not reported")
	}
	// A failed listing keeps the last set; an empty set clears the file.
	listErr = errors.New("docker down")
	n.refresh(context.Background())
	if r = n.report(context.Background()); len(r.GetOrphans()) != 1 {
		t.Fatal("a failed listing dropped the orphans")
	}
	list, listErr = nil, nil
	n.refresh(context.Background())
	if r = n.report(context.Background()); len(r.GetOrphans()) != 0 {
		t.Fatal("orphans kept")
	}
	select {
	case <-n.changed:
	default:
		t.Fatal("cleared set not signaled")
	}
	if _, err := os.Stat(filepath.Join(stateDir, orphansStatus)); !os.IsNotExist(err) {
		t.Fatal("status file kept", err)
	}
	checks = lifecycleChecks(config.Config{StateDir: stateDir, ServersDir: t.TempDir()})
	for _, c := range checks {
		if c.ID == "orphan_containers" && c.Status != doctor.OK {
			t.Fatalf("doctor after clearing %+v", c)
		}
	}
}

// D23, D49: the doctor says "IO weight not supported on this node" with the
// probe's reason, and ok with the mode when supported.
func TestDoctorIOWeight(t *testing.T) {
	saved := sysRoot
	t.Cleanup(func() { sysRoot = saved })
	sysRoot = t.TempDir() // no block devices
	for _, c := range lifecycleChecks(config.Config{StateDir: t.TempDir(), ServersDir: t.TempDir()}) {
		if c.ID == "io_weight" && (c.Status != doctor.Warning || !strings.HasPrefix(c.Detail, "IO weight not supported on this node") || c.Fix == "") {
			t.Fatalf("unsupported %+v", c)
		}
	}
	if n := (&nodeRuntime{ioWeight: probeIOWeight(t.TempDir())}); n.ioWeight.Supported {
		t.Fatal("a directory without a sysfs entry is supported")
	}
}
