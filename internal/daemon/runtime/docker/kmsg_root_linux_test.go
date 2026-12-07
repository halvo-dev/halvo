//go:build linux && halvo_root

package docker

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// TASK-0227: the kernel log names every memcg OOM kill, also those Docker's
// OOMKilled misses (8 of 100 on halvo-ci). A container whose shell grows
// one string past its 64 MiB limit is OOM-killed; the runtime finds the
// record, and Find reports OOMKilled whatever Docker's flag says.
// AC: SPEC-0004 AC-19
func TestKernelLogFindsTheOOMKill(t *testing.T) {
	r, err := New(t.Context(), Config{UID: 988, GID: 988, LogMaxSize: "10m", LogMaxFile: 3})
	if err != nil {
		t.Fatal("Docker is required:", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	images := filepath.Join("..", "..", "..", "..", "test", "images")
	if err = buildTagged(ctx, r.client, filepath.Join(images, "halvo-test-installer"), "halvo/test-installer:m2", []string{"Dockerfile", "halvo-fill"}); err != nil {
		t.Fatal(err)
	}
	const name = "halvo-kmsg-oom-test"
	removeContainer(t, r.client, name) // a leftover of an earlier run; a failed removal is reported (TASK-0236)
	t.Cleanup(func() { removeContainer(t, r.client, name) })
	res, err := r.client.ContainerCreate(ctx, client.ContainerCreateOptions{Name: name,
		Config:     &container.Config{Image: "halvo/test-installer:m2", Entrypoint: []string{"sh", "-c", `x=0123456789abcdef; while :; do x="$x$x"; done`}},
		HostConfig: &container.HostConfig{Resources: container.Resources{Memory: 64 << 20, MemorySwap: 64 << 20}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.client.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		t.Fatal(err)
	}
	wait := r.client.ContainerWait(ctx, res.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case w := <-wait.Result:
		if w.StatusCode != 137 {
			t.Fatal("exit", w.StatusCode)
		}
	case err := <-wait.Error:
		t.Fatal(err)
	}
	insp, err := r.client.ContainerInspect(ctx, res.ID, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	started, err := time.Parse(time.RFC3339Nano, insp.Container.State.StartedAt)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Docker's OOMKilled: %v", insp.Container.State.OOMKilled)
	if got := kernelOOM(res.ID, started); got != oomFound {
		t.Fatal("no kernel OOM record for", res.ID)
	}
	// Started after the kill: the record belongs to an earlier run.
	if got := kernelOOM(res.ID, time.Now().Add(time.Minute)); got != oomUnknown {
		t.Fatal("a record before the start matched")
	}
}
