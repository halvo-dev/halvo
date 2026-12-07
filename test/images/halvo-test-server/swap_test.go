package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSwapLoopCycleRestoresDataAndStops(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "world")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "world.dat"), []byte("world"), 0600); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected observation failure")
	err := swapCycle(dir, func() error {
		target, e := os.Readlink(dir)
		if e != nil || target != "/etc" {
			t.Fatal(target, e)
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	anchor, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = anchor.Close() }()
	b, err := anchor.ReadFile("world.dat")
	if err != nil || string(b) != "world" {
		t.Fatal("original data lost", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	swapLoop(ctx, make(chan struct{}), dir)
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		t.Fatal("cancellation left symlink", err)
	}
	if _, err := os.Lstat(dir + ".halvo-swap"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("parking directory leaked", err)
	}
}
