//go:build linux && halvo_root

package cgroup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// steps is a context that ends after a number of looks at it, which stands for
// a time limit.
type steps struct {
	context.Context
	left int
}

func (s *steps) Err() error {
	if s.left == 0 {
		return context.DeadlineExceeded
	}
	s.left--
	return nil
}

// shape describes cgroups below the one of a container. There is one process
// in each of the busy ones; those in handing hand a controller on. In a full
// one the host takes no other cgroup. A call has 200 steps unless steps is set:
// enough to get to the end of a branch, not to finish.
type shape struct {
	below, threaded, handing, busy []string
	full                           bool
	steps                          int
}

// make makes the cgroups and moves the process pid into the first busy one.
func (s shape) make(t *testing.T, path string, pid int) (pids []string) {
	t.Helper()
	write := func(name, file, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(path, name, file), []byte(value), 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range s.below {
		if err := os.Mkdir(filepath.Join(path, name), 0o755); err != nil { //nolint:gosec // a cgroup
			t.Fatal(err)
		}
	}
	for _, name := range s.threaded {
		write(name, "cgroup.type", "threaded")
	}
	pids = append(pids, strconv.Itoa(pid))
	if len(s.busy) > 0 {
		write(s.busy[0], "cgroup.procs", pids[0])
	}
	for _, name := range s.handing {
		write(name, "cgroup.subtree_control", "+pids")
	}
	for _, name := range s.below {
		for _, file := range []string{"", "cgroup.procs"} {
			if err := os.Chown(filepath.Join(path, name, file), 1000, 1000); err != nil {
				t.Fatal(err)
			}
		}
	}
	if s.full {
		write("..", "cgroup.max.descendants", strconv.Itoa(len(s.below)+1))
	}
	for _, name := range s.busy {
		pids = append(pids, pidOf(processIn(t, filepath.Join(path, name))))
	}
	return pids
}

// chain is a cgroup with n-1 more nested in it.
func chain(name string, n int) (names []string) {
	for i := range n {
		names = append(names, name+strings.Repeat("/"+name, i))
	}
	return names
}

// work counts what Seal has to undo below path: cgroups, and cgroups that hand
// controllers on.
func work(t *testing.T, path string) (n int) {
	t.Helper()
	err := filepath.WalkDir(path, func(name string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		b, err := os.ReadFile(filepath.Join(name, "cgroup.subtree_control")) //nolint:gosec // a cgroup
		if strings.TrimSpace(string(b)) != "" {
			n++
		}
		if name != path {
			n++
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func rootOwns(t *testing.T, path string) {
	t.Helper()
	for _, name := range []string{"", "cgroup.procs"} {
		var st syscall.Stat_t
		if err := syscall.Stat(filepath.Join(path, name), &st); err != nil || st.Uid != 0 || st.Gid != 0 {
			t.Errorf("%s/%s belongs to %d:%d, %v", path, name, st.Uid, st.Gid, err)
		}
	}
}

// A call that runs out of time after it got to the end of a branch has done a
// part of the work, and the calls after it finish.
// Task: TASK-0649 AC-02
func TestRootSealInSeveralCalls(t *testing.T) {
	var flat, pairs, chains, handing, bottoms []string
	for i := range 400 {
		flat = append(flat, fmt.Sprintf("s%d", i))
	}
	for i := range 150 {
		pairs = append(pairs, chain(fmt.Sprintf("p%d", i), 2)...)
	}
	for i := range 12 {
		c := chain(fmt.Sprintf("c%d", i), 20)
		chains = append(chains, c...)
		handing = append(handing, c[:len(c)-1]...)
		bottoms = append(bottoms, c[len(c)-1])
	}
	deep := chain("d", 80)
	last := deep[len(deep)-1:]
	above := []string{"../..", "..", "."}
	for name, s := range map[string]shape{
		"side by side":            {below: flat},
		"side by side, handed on": {below: flat, handing: above, busy: flat[:1]},
		"pairs":                   {below: pairs},
		"nested":                  {below: deep, busy: last},
		"nested, handed on":       {below: deep, handing: append(slices.Clone(above), deep[:len(deep)-1]...), busy: last},
		"nested, threaded":        {below: deep, threaded: deep, handing: append(slices.Clone(above), deep...), busy: deep[70:]},
		"many nested":             {below: chains, busy: bottoms},
		"many nested, handed on":  {below: chains, handing: append(slices.Clone(above), handing...), busy: bottoms},
		"many nested and pairs":   {below: slices.Concat(chains, pairs[:120]), handing: append(slices.Clone(above), handing...), busy: bottoms},
		"full, handed on":         {below: chains, handing: append(slices.Clone(above), handing...), busy: bottoms, full: true},
		// Nothing is empty, so the first round has to empty one to make room.
		"full, threaded": {
			below: []string{"m", "m/a", "m/b", "n", "n/a"}, threaded: []string{"m/a", "m/b", "n/a"},
			handing: append(slices.Clone(above), "m", "n"), busy: []string{"m/a", "m/b", "n/a"}, full: true, steps: 20,
		},
	} {
		t.Run(name, func(t *testing.T) {
			path, cmd := newContainer(t)
			pids := s.make(t, path, cmd.Process.Pid)
			left, calls := work(t, path), 0
			s.steps = cmp.Or(s.steps, 200)
			begin := time.Now()
			for {
				calls++
				err := Seal(&steps{t.Context(), s.steps}, cmd.Process.Pid, testID)
				now := work(t, path)
				if err == nil && now == 0 {
					break
				}
				if !errors.Is(err, ErrOccupied) || now >= left {
					t.Fatalf("call %d: %v, %d left, before %d", calls, err, now, left)
				}
				left = now
				// What a call has been in belongs to root, like the first one.
				if s.below[0] == deep[0] {
					rootOwns(t, filepath.Join(path, deep[0]))
				}
			}
			t.Logf("%d calls, %v", calls, time.Since(begin))
			if calls < 2 {
				t.Error("the test needs several calls")
			}
			isSealed(t, cmd.Process.Pid, true)
			// The cgroup that Seal makes itself has a depth of 1.
			depth, err := os.ReadFile(filepath.Join(path, "cgroup.max.depth")) //nolint:gosec // a cgroup
			if slices.Contains(s.handing, ".") && (err != nil || string(depth) != "1\n") {
				t.Errorf("cgroup.max.depth %q, %v", depth, err)
			}
			processes(t, path, pids...)
		})
	}
}
