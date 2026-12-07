//go:build linux || darwin

package quota

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

type memoryStore struct {
	rows    map[string]uint32
	inserts int
}

func (s *memoryStore) Project(_ context.Context, id string) (uint32, bool, error) {
	v, ok := s.rows[id]
	return v, ok, nil
}
func (s *memoryStore) Insert(_ context.Context, id string, p uint32) error {
	if _, ok := s.rows[id]; ok {
		return errors.New("duplicate server")
	}
	for _, v := range s.rows {
		if v == p {
			return errors.New("duplicate project")
		}
	}
	s.rows[id] = p
	s.inserts++
	return nil
}
func (s *memoryStore) DeleteProject(_ context.Context, id string) error {
	delete(s.rows, id)
	return nil
}
func (s *memoryStore) Projects(context.Context) (map[string]uint32, error) {
	out := make(map[string]uint32)
	for k, v := range s.rows {
		out[k] = v
	}
	return out, nil
}

type fakeKernel struct {
	attrs    map[string]attributes
	quotas   map[uint32]kernelQuota
	mounts   map[string]mountState
	writes   int
	afterSet func(uint32)
}

func (k *fakeKernel) attr(f *os.File) (attributes, error) { return k.attrs[f.Name()], nil }
func (k *fakeKernel) assign(f *os.File, id uint32) error {
	k.attrs[f.Name()] = attributes{id, true}
	k.writes++
	return nil
}
func (k *fakeKernel) get(id uint32) (kernelQuota, error) { return k.quotas[id], nil }
func (k *fakeKernel) set(id uint32, limit int64) error {
	q := k.quotas[id]
	q.Limit = limit
	q.Occupied = limit != 0 || q.Used != 0
	k.quotas[id] = q
	k.writes++
	if k.afterSet != nil {
		k.afterSet(id)
	}
	return nil
}
func (k *fakeKernel) mounted(name string) (mountState, error)           { return k.mounts[name], nil }
func (k *fakeKernel) bind(f *os.File) error                             { k.mounts[f.Name()] = mountBound; k.writes++; return nil }
func (k *fakeKernel) remount(f *os.File) error                          { k.mounts[f.Name()] = mountOK; k.writes++; return nil }
func (*fakeKernel) probe(context.Context, Config, uint32, string) error { return nil }
func (k *fakeKernel) unmount(name string) error {
	if k.mounts[name] == mountNone {
		return unix.EINVAL
	}
	k.mounts[name] = mountNone
	k.writes++
	return nil
}

func testManager(t *testing.T) (*Manager, *fakeKernel, *memoryStore, string) {
	t.Helper()
	dir := t.TempDir()
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), dir)
	t.Cleanup(func() { _ = f.Close() })
	s := &memoryStore{rows: make(map[string]uint32)}
	k := &fakeKernel{attrs: map[string]attributes{}, quotas: map[uint32]kernelQuota{}, mounts: map[string]mountState{}}
	m := &Manager{cfg: Config{ServersDir: dir, FirstID: 100, LastID: 110, ProjidPath: filepath.Join(dir, "projid"), Owner: idmap.IDs{UID: os.Getuid(), GID: os.Getgid()}, Store: s}, dir: f, k: k, mode: ModeProjectQuota}
	return m, k, s, ids.New(ids.Server)
}

func TestProjidLimitsAndMalformed(t *testing.T) {
	for _, body := range []string{"bad", "name:0", "name:-1", "name:4294967296", "a:1:2", strings.Repeat("#\n", 10001), strings.Repeat(" ", 2<<20)} {
		if _, err := readProjid(strings.NewReader(body)); err == nil {
			t.Fatal("accepted malformed projid")
		}
	}
	got, err := readProjid(strings.NewReader("# comment\n\nproject:42\nother:4294967295\n"))
	if err != nil || !got[42] || !got[4294967295] {
		t.Fatal(got, err)
	}
	// Exactly 1 MiB is permitted, 1 MiB + 1 is rejected, even without newline.
	if _, err = readProjid(strings.NewReader("#" + strings.Repeat("x", (1<<20)-1))); err != nil {
		t.Fatal(err)
	}
	if _, err = readProjid(strings.NewReader("#" + strings.Repeat("x", 1<<20))); err == nil {
		t.Fatal("oversized accepted")
	}
}

// AC: SPEC-0004 AC-06
func TestDetectRejectsInvalidProbeConfigurationBeforeFilesystemAccess(t *testing.T) {
	for name, mutate := range map[string]func(*Config){
		"missing store": func(c *Config) { c.Store = nil },
		"root writer":   func(c *Config) { c.Owner.UID = 0 },
		"root group":    func(c *Config) { c.Owner.GID = 0 },
		"negative UID":  func(c *Config) { c.Owner.UID = -1 },
		"negative GID":  func(c *Config) { c.Owner.GID = -1 },
		"empty range":   func(c *Config) { c.FirstID, c.LastID = 100, 100 },
		"negative reserve": func(c *Config) {
			c.MinFreeBytes = -1
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{
				ServersDir: filepath.Join(t.TempDir(), "does-not-exist"),
				FirstID:    100,
				LastID:     110,
				Owner:      idmap.IDs{UID: 988, GID: 988},
				Store:      &memoryStore{rows: make(map[string]uint32)},
			}
			mutate(&cfg)
			manager, _, err := Detect(t.Context(), cfg)
			if !errors.Is(err, ErrInvalidConfig) || manager != nil {
				t.Fatalf("probe configuration reached filesystem: manager=%v, error=%v", manager, err)
			}
		})
	}
}

func TestProjidRefusesFIFOWithoutBlocking(t *testing.T) {
	m, _, _, _ := testManager(t)
	if err := unix.Mkfifo(m.cfg.ProjidPath, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.projid(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatal(err)
	}
}

func TestAllocatorWriteAheadAndLowestFree(t *testing.T) {
	m, k, s, id := testManager(t)
	if err := os.WriteFile(m.cfg.ProjidPath, []byte("operator:100\n"), 0600); err != nil {
		t.Fatal(err)
	}
	k.quotas[101] = kernelQuota{Used: 1, Occupied: true}
	k.quotas[102] = kernelQuota{Limit: 1, Occupied: true}
	s.rows["other"] = 103
	m.cfg.Hook = func(step string) error {
		if step != "row" {
			t.Fatal(step)
		}
		if s.rows[id] != 104 || k.writes != 0 {
			t.Fatal("not write ahead")
		}
		return io.ErrUnexpectedEOF
	}
	if _, err := m.allocate(context.Background(), id); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	m.cfg.Hook = nil
	p, err := m.allocate(context.Background(), id)
	if err != nil || p != 104 || s.inserts != 1 {
		t.Fatal(p, err)
	}
	if m.Dir("../escape") != "" {
		t.Fatal("invalid ID became a path")
	}
}

func TestLimitShrinkRestoresOldLimitAndCommitted(t *testing.T) {
	m, k, s, id := testManager(t)
	s.rows[id] = 100
	k.quotas[100] = kernelQuota{Used: 4096, Limit: 16384, Occupied: true}
	ctx := context.Background()
	if err := m.SetLimit(ctx, id, 2048); !errors.Is(err, ErrUsageAboveLimit) || k.quotas[100].Limit != 16384 {
		t.Fatal(err)
	}
	k.afterSet = func(id uint32) {
		if k.quotas[id].Limit == 8192 {
			q := k.quotas[id]
			q.Used = 9000
			k.quotas[id] = q
		}
	}
	if err := m.SetLimit(ctx, id, 8192); !errors.Is(err, ErrUsageAboveLimit) || k.quotas[100].Limit != 16384 {
		t.Fatal(err)
	}
	k.afterSet = nil
	if err := m.SetLimit(ctx, id, 32768); err != nil {
		t.Fatal(err)
	}
	h, err := m.Committed(ctx, map[string]int64{id: 32768, ids.New(ids.Server): Unlimited}, "")
	if err != nil || h != 32768-9000 {
		t.Fatal(h, err)
	}
	if err = m.SetLimit(ctx, id, Unlimited); err != nil || k.quotas[100].Limit != 0 {
		t.Fatal(err)
	}
	if _, _, err = m.Usage(ctx, ids.New(ids.Server)); !errors.Is(err, ErrNoProject) {
		t.Fatal(err)
	}
}

func TestVerifyNeverMutatesAndForeignProjectRefused(t *testing.T) {
	m, k, s, id := testManager(t)
	ctx := context.Background()
	if err := os.Mkdir(m.Dir(id), 0750); err != nil {
		t.Fatal(err)
	}
	// Manager file handles use a sanitized constant name, so the fake keys by it.
	k.attrs["data"] = attributes{777, true}
	status, err := m.Verify(ctx, id, 16384)
	if err != nil || status.OK || !slices.Contains(status.Deviations, "foreign_project") || k.writes != 0 {
		t.Fatal(status, err)
	}
	if err = m.Provision(ctx, id, 16384); !errors.Is(err, ErrForeignProject) {
		t.Fatal(err)
	}
	if err = m.Repair(ctx, id, 16384, fs.NewRepairGate(), fs.ScanBudget{}); !errors.Is(err, ErrForeignProject) {
		t.Fatal(err)
	}
	if len(s.rows) != 0 || k.writes != 0 {
		t.Fatal("foreign state mutated")
	}
}

func FuzzProjid(f *testing.F) {
	f.Add("operator:1000000\n")
	f.Add("bad")
	f.Add("# comment\n")
	f.Add("a:4294967295")
	f.Fuzz(func(t *testing.T, input string) {
		_, err := readProjid(strings.NewReader(input))
		if err != nil && !errors.Is(err, ErrInvalidConfig) {
			t.Fatal(err)
		}
	})
}

// Task: TASK-0330 AC-01
func TestProbeBoundErrorNamesTheTimeout(t *testing.T) {
	if ProbeTimeout != 30*time.Second {
		t.Fatalf("ProbeTimeout = %v, want 30s", ProbeTimeout)
	}
	if got := (Config{}).probeBound(); got != ProbeTimeout {
		t.Fatalf("default bound %v", got)
	}
	if got := (Config{probeTimeout: time.Millisecond}).probeBound(); got != time.Millisecond {
		t.Fatalf("injected bound %v", got)
	}
	killed := errors.New("probe writer exit -1 (): project quotas unsupported")
	expired, cancel := context.WithTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	<-expired.Done()
	err := probeBoundError(t.Context(), expired, 30*time.Second, killed)
	if !errors.Is(err, ErrProbeTimeout) || !strings.Contains(err.Error(), "30s bound") {
		t.Fatalf("expired bound: %v", err)
	}
	// The caller's own cancellation is not a probe timeout.
	parent, stop := context.WithCancel(t.Context())
	stop()
	if err = probeBoundError(parent, expired, 30*time.Second, killed); !errors.Is(err, killed) || errors.Is(err, ErrProbeTimeout) {
		t.Fatalf("canceled caller: %v", err)
	}
	// A live bound keeps the writer's own error, and success stays nil.
	if err = probeBoundError(t.Context(), t.Context(), 30*time.Second, killed); !errors.Is(err, killed) || errors.Is(err, ErrProbeTimeout) {
		t.Fatalf("live bound: %v", err)
	}
	if err = probeBoundError(t.Context(), expired, 30*time.Second, nil); err != nil {
		t.Fatalf("success: %v", err)
	}
	// A writer that exited by itself right at the deadline (exit 3 or 4)
	// keeps its own error; one ended by SIGKILL is the timeout.
	for _, exitErr := range []error{
		exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 3").Run(),
		exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 4").Run(),
	} {
		wrapped := fmt.Errorf("probe writer exit: %w: %w", ErrUnsupported, exitErr)
		if err = probeBoundError(t.Context(), expired, 30*time.Second, wrapped); !errors.Is(err, wrapped) || errors.Is(err, ErrProbeTimeout) {
			t.Fatalf("%v at the deadline: %v", exitErr, err)
		}
	}
	signaled := exec.CommandContext(t.Context(), "/bin/sh", "-c", "kill -9 $$").Run()
	if exited, ok := errors.AsType[*exec.ExitError](signaled); !ok || exited.Exited() {
		t.Fatalf("expected a signaled ExitError: %v", signaled)
	}
	wrapped := fmt.Errorf("probe writer exit -1: %w: %w", ErrUnsupported, signaled)
	if err = probeBoundError(t.Context(), expired, 30*time.Second, wrapped); !errors.Is(err, ErrProbeTimeout) {
		t.Fatalf("killed writer: %v", err)
	}
}
