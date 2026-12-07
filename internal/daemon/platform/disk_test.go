//go:build linux || darwin

package platform

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TASK-0013: an unusable disk probe stops the daemon at startup with a clear
// error instead of failing every later create and start with runtime_failed.
func TestDiskProbeFailsFastWhenDockerRootIsMissing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "var", "lib", "docker")
	_, path, err := DiskProbe(missing, "")
	if err == nil {
		t.Fatalf("accepted a missing Docker root %q", path)
	}
	for _, want := range []string{missing, "free space", "--docker-root-dir"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not contain %q", err, want)
		}
	}
}

func TestDiskProbeUsesDockerRoot(t *testing.T) {
	root := t.TempDir()
	probe, path, err := DiskProbe(root, "")
	if err != nil || path != root {
		t.Fatalf("path %q, err %v", path, err)
	}
	if free, err := probe(context.Background()); err != nil || free == 0 {
		t.Fatalf("free %d, err %v", free, err)
	}
}

// The dev-only override replaces only the probed path, never the reserve.
func TestDiskProbeOverrideReplacesOnlyThePath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	override := t.TempDir()
	probe, path, err := DiskProbe(missing, override)
	if err != nil || path != override {
		t.Fatalf("path %q, err %v", path, err)
	}
	want, err := FreeSpace(override)
	if err != nil {
		t.Fatal(err)
	}
	got, err := probe(context.Background())
	// Free space can move between two calls; it must come from the override's filesystem.
	if err != nil || got == 0 || absDiff(got, want) > 1<<30 {
		t.Fatalf("probe %d, statfs %d, err %v", got, want, err)
	}
	if _, _, err = DiskProbe(missing, filepath.Join(override, "missing")); err == nil {
		t.Fatal("accepted a missing override")
	}
}

func absDiff(a, b uint64) uint64 {
	if a > b {
		return a - b
	}
	return b - a
}
