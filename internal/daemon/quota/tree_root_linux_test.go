//go:build linux && halvo_root

package quota

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

func TestKernelWholeTreeRepair25000(t *testing.T) {
	for _, kind := range []string{"xfs", "ext4"} {
		t.Run(kind, func(t *testing.T) {
			mount := filesystem(t, kind)
			c := rootConfig(t, mount)
			c.UsernsRemap = false
			m := detectMode(t, c, ModeProjectQuotaWithoutUserns)
			id := ids.New(ids.Server)
			if err := m.Provision(t.Context(), id, 128<<20); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(m.Dir(id))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			for i := range 25000 {
				f, e := root.Create("entry-" + strconv.Itoa(i))
				if e != nil {
					t.Fatal(e)
				}
				if e = f.Close(); e != nil {
					t.Fatal(e)
				}
			}
			outside := filepath.Join(mount, "outside")
			if err = os.WriteFile(outside, []byte("host"), 0600); err != nil {
				t.Fatal(err)
			}
			if err = root.Symlink(outside, "link"); err != nil {
				t.Fatal(err)
			}
			if err = unix.Mkfifo(filepath.Join(m.Dir(id), "fifo"), 0600); err != nil {
				t.Fatal(err)
			}
			socket, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(m.Dir(id), "socket"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = socket.Close() }()
			// Simulate a tenant moving an owned file out of the server project.
			f, err := root.Open("entry-0")
			if err != nil {
				t.Fatal(err)
			}
			k := m.k.(*linuxKernel)
			if err = k.assign(f, 0); err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
			gate := fs.NewRepairGate()
			if err = m.Repair(t.Context(), id, 128<<20, gate, fs.ScanBudget{MaxEntries: 10000, MaxDuration: time.Minute}); !errors.Is(err, ErrRepairLimit) {
				t.Fatal("partial step must fail closed", err)
			}
			// Rerun after the interrupted step reassigns the complete tree.
			if err = m.Repair(t.Context(), id, 128<<20, gate, fs.ScanBudget{MaxEntries: 26000, MaxDuration: 5 * time.Minute}); err != nil {
				t.Fatal(err)
			}
			project, _, err := c.Store.Project(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			for i := range 25000 {
				f, e := root.Open("entry-" + strconv.Itoa(i))
				if e != nil {
					t.Fatal(e)
				}
				a, e := k.attr(f)
				_ = f.Close()
				if e != nil || a.ID != project {
					t.Fatal(i, a, e)
				}
			}
			outsideRoot, e := os.OpenRoot(mount)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = outsideRoot.Close() }()
			f, err = outsideRoot.Open("outside")
			if err != nil {
				t.Fatal(err)
			}
			a, err := k.attr(f)
			_ = f.Close()
			if err != nil || a.ID != 0 {
				t.Fatal("followed symlink", a, err)
			}
			// A complete tree is assigned again on every no-userns Repair call.
			f, err = root.Open("entry-24999")
			if err != nil {
				t.Fatal(err)
			}
			if err = k.assign(f, 0); err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
			if err = m.Repair(t.Context(), id, 128<<20, gate, fs.ScanBudget{MaxEntries: 26000, MaxDuration: 5 * time.Minute}); err != nil {
				t.Fatal(err)
			}
			f, err = root.Open("entry-24999")
			if err != nil {
				t.Fatal(err)
			}
			a, err = k.attr(f)
			_ = f.Close()
			if err != nil || a.ID != project {
				t.Fatal(a, err)
			}
		})
	}
}
func detectMode(t *testing.T, c Config, want Mode) *Manager {
	t.Helper()
	m, r, err := Detect(t.Context(), c)
	if err != nil || r.Mode != want || r.ProbeError != "" {
		t.Fatal(r, err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func TestXFSQuotaENOSPCVersusPhysicalExhaustion(t *testing.T) {
	mount := filesystem(t, "xfs-small")
	c := rootConfig(t, mount)
	c.MinFreeBytes = 8 << 20
	m := detectRoot(t, c)
	id := ids.New(ids.Server)
	if err := m.Provision(t.Context(), id, 1<<20); err != nil {
		t.Fatal(err)
	}
	k := m.k.(*linuxKernel)
	f, err := os.Create(filepath.Join(m.Dir(id), "fill-project"))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Chown(1000, 1000); err != nil {
		t.Fatal(err)
	}
	err = k.runProbe(t.Context(), c, f, probeArg)
	_ = f.Close()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 4 {
		t.Fatalf("XFS project must yield ENOSPC: %v", err)
	}
	ledger := fs.NewLedger()
	ledger.SetCommitments(c.ServersDir, func(context.Context) (int64, error) { return 0, nil })
	r, err := fs.New(t.Context(), m.Dir(id), fs.Config{QuotaBytes: 1 << 30, Ledger: ledger, HostReserveBytes: 8 << 20, Options: fs.Options{Owner: fs.Owner{UID: 1000, GID: 1000}, MinFreeBytes: 1}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(context.Background()) }()
	err = r.Create(t.Context(), "quota-hit", strings.NewReader("x"), 1, 0)
	if !errors.Is(err, fs.ErrQuotaExceeded) {
		t.Fatalf("quota ENOSPC: %v", err)
	}
	// Exhaust the actual data filesystem outside every project. The same
	// full project must now retain ErrNoSpace, since the host proof is absent.
	hostRoot, err := os.OpenRoot(mount)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hostRoot.Close() }()
	host, err := hostRoot.Create("fill-host")
	if err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 8<<20)
	for {
		_, err = host.Write(chunk)
		if err != nil {
			break
		}
	}
	if !errors.Is(err, unix.ENOSPC) {
		t.Fatal("expected physical ENOSPC", err)
	}
	_ = host.Close()
	err = r.Create(t.Context(), "host-full", strings.NewReader("x"), 1, 0)
	if !errors.Is(err, fs.ErrNoSpace) || errors.Is(err, fs.ErrQuotaExceeded) {
		t.Fatalf("physical ENOSPC misclassified: %v", err)
	}
}

type emptyRecoveryManifest struct{}

func (emptyRecoveryManifest) Reserve(context.Context, string, string, fs.TempKind) error {
	return errors.New("unexpected manifest write")
}
func (emptyRecoveryManifest) Confirm(context.Context, string, string, fs.Identity, fs.Identity, time.Time) error {
	return errors.New("unexpected manifest write")
}
func (emptyRecoveryManifest) Forget(context.Context, string, string) error {
	return errors.New("unexpected manifest write")
}
func (emptyRecoveryManifest) List(context.Context, string) ([]fs.TempRecord, error) { return nil, nil }

func TestRecoveryAreaRequiresMatchingProject(t *testing.T) {
	for _, kind := range []string{"xfs", "ext4"} {
		t.Run(kind, func(t *testing.T) {
			mount := filesystem(t, kind)
			c := rootConfig(t, mount)
			m := detectRoot(t, c)
			id := ids.New(ids.Server)
			if err := m.Provision(t.Context(), id, 32<<20); err != nil {
				t.Fatal(err)
			}
			area := filepath.Join(c.ServersDir, ".recovery-"+id)
			if err := os.Mkdir(area, 0700); err != nil {
				t.Fatal(err)
			}
			cfg := fs.Config{QuotaBytes: 32 << 20, Options: fs.Options{Owner: fs.Owner{UID: 1000, GID: 1000}, MinFreeBytes: 1}, RootID: id, TempManifest: emptyRecoveryManifest{}, RecoveryDir: area}
			if root, err := fs.New(t.Context(), m.Dir(id), cfg); !errors.Is(err, fs.ErrInvalidConfig) {
				if root != nil {
					_ = root.Close(t.Context())
				}
				t.Fatal("unaccounted recovery project accepted", err)
			}
			project, _, err := c.Store.Project(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			recovery, err := fs.New(t.Context(), area, fs.Config{QuotaBytes: 32 << 20, Options: cfg.Options})
			if err != nil {
				t.Fatal(err)
			}
			if err = recovery.SetProjectTree(t.Context(), project); err != nil {
				t.Fatal(err)
			}
			_ = recovery.Close(t.Context())
			root, err := fs.New(t.Context(), m.Dir(id), cfg)
			if err != nil {
				t.Fatal(err)
			}
			_ = root.Close(t.Context())
		})
	}
}
