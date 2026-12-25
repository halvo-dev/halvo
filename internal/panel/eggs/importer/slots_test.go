package importer

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

// S-07: at most two YAML parses run at a time. A third import waits for a
// slot until its context ends, a JSON import never waits, and a slot is free
// again after every outcome.
//
// Task: TASK-0569 AC-01
func TestYAMLSlots(t *testing.T) {
	const yamlEgg, jsonEgg = "meta: {version: PLCN_v3}\nname: x\n", `{"meta":{"version":"PLCN_v3"},"name":"x"}`
	for range 3 * maxYAMLParses { // more often than there are slots
		if _, err := Import([]byte(yamlEgg), Options{}); err != nil {
			t.Fatal(err)
		}
		if _, err := Import([]byte(yamlEgg+"a: ["), Options{}); err == nil {
			t.Fatal("broken YAML accepted")
		}
		func() {
			defer func() { _ = recover() }()
			_ = inYAMLSlot(context.Background(), func() error { panic("parser") })
		}()
	}
	if len(yamlSlots) != 0 {
		t.Fatalf("%d slots are not released", len(yamlSlots))
	}

	synctest.Test(t, func(t *testing.T) {
		shared := yamlSlots
		yamlSlots = make(chan struct{}, maxYAMLParses) // of this bubble
		defer func() { yamlSlots = shared }()
		release := make(chan struct{})
		running := 0
		for range 2 {
			go func() {
				_ = inYAMLSlot(context.Background(), func() error { running++; <-release; return nil })
			}()
			synctest.Wait()
		}
		if running != 2 {
			t.Fatalf("%d parses run, want 2", running)
		}
		if _, err := Import([]byte(jsonEgg), Options{}); err != nil {
			t.Errorf("JSON import: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		var canceled, waited error
		done := 0
		go func() { _, canceled = ImportContext(ctx, []byte(yamlEgg), Options{}); done++ }()
		synctest.Wait()
		if done != 0 {
			t.Fatal("a third YAML import did not wait")
		}
		cancel()
		synctest.Wait()
		if done != 1 || !errors.Is(canceled, context.Canceled) {
			t.Errorf("canceled wait: %v", canceled)
		}
		go func() { _, waited = ImportContext(context.Background(), []byte(yamlEgg), Options{}); done++ }()
		synctest.Wait()
		if done != 1 {
			t.Fatal("the next YAML import did not wait")
		}
		close(release)
		synctest.Wait()
		if done != 2 || waited != nil || len(yamlSlots) != 0 {
			t.Errorf("after the release: %v, %d slots taken", waited, len(yamlSlots))
		}
	})
}
