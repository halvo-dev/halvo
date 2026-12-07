package runtime

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

// AC: SPEC-0001 AC-28
func TestParallelAdmissionAndRestartRecount(t *testing.T) {
	const k = 4
	headroom := uint64(110 << 20)
	reserve := uint64(1 << 30)
	free := func(context.Context) (uint64, error) { return reserve + k*headroom, nil }
	a := NewAdmission(free, reserve, 30<<20)
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := a.Acquire(t.Context(), fmt.Sprint(i)); err == nil {
				admitted.Add(1)
			}
		}()
	}
	wg.Wait()
	if admitted.Load() != k {
		t.Fatal("over/under-admitted", admitted.Load())
	}
	containers := make([]Container, 0, k)
	for id := range a.held {
		containers = append(containers, Container{ServerID: id})
	}
	a = NewAdmission(free, reserve, 30<<20)
	a.Recount(containers)
	if _, err := a.Acquire(t.Context(), "extra"); err == nil {
		t.Fatal("restart forgot reservations")
	}
	if fresh, err := a.Acquire(t.Context(), containers[0].ServerID); err != nil || fresh {
		t.Fatal("existing reservation counted twice", fresh, err)
	}
	a.Release(containers[0].ServerID)
	if _, err := a.Acquire(t.Context(), "extra"); err != nil {
		t.Fatal(err)
	}
}

// AC-25: parallel admissions against a budget that fits k admit exactly k;
// holds count together with container headroom.
// AC: SPEC-0002 AC-25
func TestHoldsExactlyK(t *testing.T) {
	const free, reserve, size = 10 << 30, 1 << 30, 2 << 30 // fits 4 holds of 2 GiB
	a := NewAdmission(func(context.Context) (uint64, error) { return free, nil }, reserve, 0)
	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted := 0
	for i := 0; i < 16; i++ {
		wg.Go(func() {
			if a.Hold(context.Background(), fmt.Sprint("volume:", i), size) == nil {
				mu.Lock()
				admitted++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if admitted != 4 {
		t.Fatalf("admitted %d, want 4", admitted)
	}
	a.Unhold("volume:0")
	for i := 1; i < 16; i++ {
		a.Unhold(fmt.Sprint("volume:", i))
	}
	if err := a.Hold(context.Background(), "x", free); Code(err) != "disk_reserve_exceeded" {
		t.Fatal(err)
	}
	// Container headroom and holds share the budget.
	if err := a.Hold(context.Background(), "big", free-reserve-a.Headroom); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Acquire(context.Background(), "srv"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Acquire(context.Background(), "srv2"); Code(err) != "disk_reserve_exceeded" {
		t.Fatal(err)
	}
}
