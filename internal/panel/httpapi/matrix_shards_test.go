package httpapi_test

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
)

// Shard counts (TASK-0182): the number of independent worlds a matrix test
// splits its removal passes over. Each world is a panel on its own database
// with its own fixtures, so shards share no state. A row is latency-bound
// (HTTP plus a handful of PostgreSQL round trips), so the shards run
// concurrently regardless of go test -parallel. Measured on the 10-core Mac
// at load 12 to 25: 16 shards 159 to 164 s, 27 shards 84 to 85 s, 41 shards
// 84 to 92 s, 81 shards (one per pass) 263 s, each over the 81 removal
// passes the matrix had then; 27 deals its passes three or four to a world.
const (
	permissionMatrixShards = 27
	adminRoleMatrixShards  = 4
)

// matrixWorlds bounds how many shard worlds of the package exist at once,
// over all matrix tests (TASK-0227). Each world holds a panel and up to 20
// PostgreSQL backends of about 10 MiB each; all 31 at once peaked on the
// 8 GiB halvo-ci machine at 1.06 GiB for the race test binary plus 3.3 GiB
// for its PostgreSQL container (308 processes), and the kernel OOM killer
// ended the binary. A shard waits for a slot before it builds its world and
// frees it after the world's cleanup; which passes a world runs, and in which
// order, does not change. A world mostly waits for its database, so more
// worlds than cores pay off: with GOMAXPROCS=4 the package took 170 s with 8
// worlds and 151 s with 12, at 0.8 GiB for the test binary (TASK-0628).
const matrixWorlds = 12

// matrixShards returns the shard count: HALVO_MATRIX_SHARDS overrides def
// (1 runs every pass in one world, in the original order).
func matrixShards(t *testing.T, def int) int {
	t.Helper()
	n, err := positiveEnv("HALVO_MATRIX_SHARDS", def)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// positiveEnv returns the positive integer in the environment variable
// name, or def when it is unset.
func positiveEnv(name string, def int) (int, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s=%q: want a positive integer", name, v)
	}
	return n, nil
}

var (
	worldSlotsOnce sync.Once
	worldSlots     chan struct{}
	worldSlotsErr  error
)

// acquireWorld waits until fewer than matrixWorlds shard worlds exist
// (HALVO_MATRIX_WORLDS overrides it) and holds the slot until t's other
// cleanups, the world's among them, have run.
func acquireWorld(t *testing.T) {
	t.Helper()
	worldSlotsOnce.Do(func() {
		var n int
		n, worldSlotsErr = positiveEnv("HALVO_MATRIX_WORLDS", matrixWorlds)
		worldSlots = make(chan struct{}, n)
	})
	if worldSlotsErr != nil {
		t.Fatal(worldSlotsErr)
	}
	worldSlots <- struct{}{}
	t.Cleanup(func() { <-worldSlots })
}

// parallelPanelTest marks a test with a panel of its own (own database, own
// clock) as parallel. It takes a world slot, so that these tests and the
// matrix shards together stay within the memory bound of matrixWorlds.
func parallelPanelTest(t *testing.T) {
	t.Helper()
	t.Parallel()
	acquireWorld(t)
}

// shardPasses deals the removal passes round-robin over n shards: every
// pass lands in exactly one shard, and each shard keeps the passes in
// their original order (the full grant set "" first in shard 0).
func shardPasses(removals []permissions.Permission, n int) [][]permissions.Permission {
	n = max(1, min(n, len(removals)))
	parts := make([][]permissions.Permission, n)
	for i, r := range removals {
		parts[i%n] = append(parts[i%n], r)
	}
	return parts
}

// runShards runs shard once per part of the removal passes (n parts, see
// matrixShards), each as its own subtest, at most matrixWorlds of the
// package at once, and returns when every shard has finished. A shard is a marked group: its passes and rows
// run serially on its own world. The test itself is parallel, so the
// matrix tests overlap each other and the other parallel tests.
func runShards(t *testing.T, removals []permissions.Permission, n int, shard func(t *testing.T, index int, passes []permissions.Permission)) {
	t.Helper()
	t.Parallel()
	var wg sync.WaitGroup
	for i, passes := range shardPasses(removals, matrixShards(t, n)) {
		wg.Go(func() {
			// Concurrent t.Run calls are allowed; they are not limited by
			// -parallel, which would cap the shards at GOMAXPROCS.
			t.Run(fmt.Sprintf("shard%02d", i), func(t *testing.T) {
				acquireWorld(t)
				shard(t, i, passes)
			})
		})
	}
	wg.Wait()
}

// seedAfterFullPass gives a world that does not start with the full grant
// pass "" the state that pass leaves behind for every later pass of the
// serial run (TASK-0182 AC-03), so no shard's rows depend on which pass
// happens to come first in it:
//   - the matrix server is already named "renamed": in the serial run the
//     root admin's updateServerDetails renames it in pass "" (its only
//     rename event), and from then on updateServerSettings renames it to
//     its current name (matrixNoOp). A world starting with a pass that
//     refuses updateServerDetails would otherwise rename it there.
//
// The rows that record the events stay in shard 0, which starts with "".
func (w *world) seedAfterFullPass() {
	if _, err := w.p.Pool.Exec(context.Background(), `UPDATE servers.servers SET name = 'renamed' WHERE id = $1`, w.serverID); err != nil {
		w.p.T.Fatal(err)
	}
}

// merge adds every event other observed to o.
func (o operationEvents) merge(other operationEvents) {
	for op, names := range other {
		if o[op] == nil {
			o[op] = map[genactivity.Name]bool{}
		}
		maps.Copy(o[op], names)
	}
}

// TestShardPassesCoverEveryPassOnce pins the dealing: no pass is lost or
// repeated, and each shard keeps the original order (TASK-0182 AC-02).
func TestShardPassesCoverEveryPassOnce(t *testing.T) {
	t.Parallel()
	removals := append([]permissions.Permission{""}, permissions.All()...)
	for _, n := range []int{1, 3, adminRoleMatrixShards, permissionMatrixShards, len(removals), len(removals) + 5} {
		parts := shardPasses(removals, n)
		if want := min(n, len(removals)); len(parts) != want {
			t.Fatalf("n=%d: %d shards, want %d", n, len(parts), want)
		}
		seen := map[permissions.Permission]int{}
		for _, part := range parts {
			last := -1
			for _, r := range part {
				seen[r]++
				idx := slices.Index(removals, r)
				if idx <= last {
					t.Fatalf("n=%d: shard order broken at %q", n, r)
				}
				last = idx
			}
		}
		for _, r := range removals {
			if seen[r] != 1 {
				t.Fatalf("n=%d: pass %q runs %d times", n, r, seen[r])
			}
		}
		if parts[0][0] != "" {
			t.Fatalf("n=%d: shard 0 does not start with the full grant set", n)
		}
	}
}
