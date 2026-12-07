//go:build linux && halvo_root && halvo_restic

package backup

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/binaries/binariestest"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
)

func init() {
	if len(os.Args) > 1 && os.Args[1] == "restic-sandbox" {
		if err := RunSandbox(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(91)
		}
		os.Exit(0)
	}
}

func rootGroup(t *testing.T) (Cgroups, *os.File, string) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("root suite requires root")
	}
	g := rootCgroups(t)
	id := ids.New(ids.BackupAttempt)
	f, e := g.Open(t.Context(), id)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if e := g.Fence(ctx, id); e != nil {
			t.Error(e)
		}
		_ = f.Close()
	})
	return g, f, id
}

// AC: SPEC-0006 AC-46
func TestRootSandboxFDProcfsMountsAndHandshake(t *testing.T) {
	unlock := lockExecutionThread()
	defer unlock()
	_, group, _ := rootGroup(t)
	data := backupRoot(t)
	fd, e := data.DupDataDir(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = fd.Close() }()
	exe := filepath.Join(t.TempDir(), "probe")
	build := exec.CommandContext(t.Context(), "go")
	build.Args = append(build.Args, "build", "-o", exe, "./testdata/probe")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, e := build.CombinedOutput(); e != nil {
		t.Fatalf("probe build: %v: %s", e, output)
	}
	probeAnchor, e := os.OpenRoot(filepath.Dir(exe))
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = probeAnchor.Close() }()
	binary, e := probeAnchor.Open("probe")
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = binary.Close() }()
	pw, write, e := os.Pipe()
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = pw.Close() }()
	_, _ = io.WriteString(write, "public-probe-password\n")
	_ = write.Close()
	leaked, e := os.Open("/etc/passwd")
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = leaked.Close() }()
	s := NewSandbox(Mounts{Data: fd}, group)
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := s.Command(ctx, "/proc/self/fd/4", "probe")
	cmd.ExtraFiles = append([]*os.File{pw, binary}, cmd.ExtraFiles...)
	cmd.Env = []string{"HALVO_SANDBOX_PROBE=1", "RESTIC_PASSWORD_FILE=/proc/self/fd/3"}
	output, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatalf("sandbox probe: %v\n%s", e, output)
	}
	if e = RunSandbox(nil); e == nil {
		t.Fatal("standalone helper accepted without handshake")
	}
}

func pinnedRestic(t *testing.T) string {
	t.Helper()
	return binariestest.Pinned(t, "restic", filepath.Join("..", "..", "..", ".cache", "binaries", "restic"))
}

// AC: SPEC-0006 AC-10
// AC: SPEC-0006 AC-11
func TestRootRealResticBackupSandboxAndReceipt(t *testing.T) {
	unlock := lockExecutionThread()
	defer unlock()
	_, group, _ := rootGroup(t)
	dataDir := t.TempDir()
	root := backupRootAt(t, dataDir)
	if e := root.WriteFile(t.Context(), "world.dat", strings.NewReader("world"), 5, 0600); e != nil {
		t.Fatal(e)
	}
	data, e := root.DupDataDir(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = data.Close() }()
	repoPath := t.TempDir()
	repoAnchor, e := os.OpenRoot(repoPath)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = repoAnchor.Close() }()
	repo, e := repoAnchor.Open(".")
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = repo.Close() }()
	ignore, e := TranslateIgnore([]string{"*.log"}, nil)
	if e != nil {
		t.Fatal(e)
	}
	meta, cleanup, e := makeMeta(description(), ignore)
	if e != nil {
		t.Fatal(e)
	}
	defer cleanup()
	s := NewSandbox(Mounts{Data: data, Meta: meta, Repository: repo}, group)
	defer s.Close()
	r, e := restic.New(restic.Config{BinaryPath: pinnedRestic(t), Command: s.Command})
	if e != nil {
		t.Fatal(e)
	}
	access := restic.Repo{Location: "/repo", Password: secret.New("public-root-test-password")}
	if e = r.Init(t.Context(), access); e != nil {
		t.Fatal(e)
	}
	if e := root.WriteFile(t.Context(), "ignore.log", strings.NewReader("ignored"), 7, 0600); e != nil {
		t.Fatal(e)
	}
	// Absolute links to host paths resolve only against the sandbox root.
	if e := root.Symlink(t.Context(), "/etc", "escape"); e == nil {
		t.Fatal("fs accepted outside link")
	}
	swap := filepath.Join(dataDir, "swapping")
	parked := swap + ".parked"
	if err := os.Mkdir(swap, 0700); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	stopped := make(chan struct{})
	ready := make(chan struct{})
	var cycles atomic.Uint64
	go func() {
		defer close(stopped)
		first := true
		for {
			select {
			case <-stop:
				return
			default:
			}
			if os.Rename(swap, parked) != nil {
				return
			}
			if os.Symlink("/etc", swap) != nil {
				_ = os.Rename(parked, swap)
				return
			}
			_ = os.Remove(swap)
			if os.Rename(parked, swap) != nil {
				return
			}
			cycles.Add(1)
			if first {
				close(ready)
				first = false
			}
		}
	}()
	defer func() { close(stop); <-stopped }()
	select {
	case <-ready:
	case <-t.Context().Done():
		t.Fatal("swap fixture failed to start")
	}
	attempt := "halvo:attempt=" + ids.New(ids.BackupAttempt)
	summary, e := r.Backup(t.Context(), access, restic.BackupOptions{Paths: []string{"/data", "/meta/.halvo/server.json"}, Tags: []string{"halvo:server=test", "halvo:backup=test", "halvo:repository=test"}, AttemptTag: attempt, ExcludeFile: "/meta/excludes"}, nil)
	if e != nil || (summary.ExitCode != 0 && summary.ExitCode != 3) || summary.TotalBytes < 5 {
		t.Fatal(summary, e)
	}
	sample, sampleErr := r.VerifySample(t.Context(), access, summary.SnapshotID, restic.SampleSelection{})
	if sampleErr != nil || sample.Files < 1 {
		t.Fatal(sample, sampleErr)
	}
	if cycles.Load() == 0 {
		t.Fatal("swap-loop did not run")
	}

	var content strings.Builder
	if e = r.Dump(t.Context(), access, summary.SnapshotID, "/data/world.dat", &content); e != nil || content.String() != "world" {
		t.Fatal(content.String(), e)
	}
	content.Reset()
	if e = r.Dump(t.Context(), access, summary.SnapshotID, "/meta/.halvo/server.json", &content); e != nil || content.String() != string(description()) {
		t.Fatal("metadata", e)
	}
	content.Reset()
	if e = r.Dump(t.Context(), access, summary.SnapshotID, "/data/swapping/passwd", &content); e == nil {
		t.Fatal("host /etc entered snapshot through swapped directory")
	}
	content.Reset()
	if e = r.Dump(t.Context(), access, summary.SnapshotID, "/data/ignore.log", &content); e == nil {
		t.Fatal("ignore pattern ineffective")
	}
}

func TestRootCgroupFencesDescendants(t *testing.T) {
	g, group, id := rootGroup(t)
	cmd := exec.CommandContext(t.Context(), "/proc/self/exe", "-test.run=^TestRootLongWriter$")
	cmd.Env = append(os.Environ(), "HALVO_LONG_WRITER=1")
	cmd.SysProcAttr = cgroupAttributes(group)
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	if e := g.Fence(t.Context(), id); e != nil {
		t.Fatal(e)
	}
	if e := cmd.Wait(); e == nil {
		t.Fatal("long writer survived cgroup.kill")
	}
}

func cgroupAttributes(f *os.File) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(f.Fd())}
}
func TestRootLongWriter(t *testing.T) {
	if os.Getenv("HALVO_LONG_WRITER") == "1" {
		<-time.NewTimer(5 * time.Minute).C
	}
}
