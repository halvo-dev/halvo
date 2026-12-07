//go:build linux && halvo_root && halvo_restic

package backup

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
)

// AC: SPEC-0006 AC-47
func TestRootUnreadableContainerFileProducesIncompleteReceipt(t *testing.T) {
	f := newFixture(t)
	root := backupRoot(t)
	if err := root.WriteFile(t.Context(), "readable", strings.NewReader("world"), 5, 0600); err != nil {
		t.Fatal(err)
	}
	data, err := root.DupDataDir(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = data.Close() }()
	// A file deliberately unreadable to the container remains unreadable to
	// restic; no DAC capability or host-root fallback may rescue it.
	if err = root.WriteFile(t.Context(), "unreadable", strings.NewReader("private"), 7, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod("/proc/self/fd/"+strconv.Itoa(int(data.Fd()))+"/unreadable", 0000); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.dir, "native-incomplete")
	s, err := newRootService(t.Context(), t, Options{Store: f.db, BackupsDir: dir, ResticPath: pinnedRestic(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	repoDir := filepath.Join(dir, f.repo.RepositoryId)
	if err = os.Mkdir(repoDir, 0700); err != nil {
		t.Fatal(err)
	}
	repoAnchor, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = repoAnchor.Close() }()
	repository, err := repoAnchor.Open(f.repo.RepositoryId)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = repository.Close() }()
	_, group, _ := rootGroup(t)
	sandbox := NewSandbox(Mounts{Data: data, Repository: repository}, group)
	defer sandbox.Close()
	unlock := lockExecutionThread()
	defer unlock()
	runner, err := restic.New(restic.Config{BinaryPath: pinnedRestic(t), Command: sandbox.Command})
	if err != nil {
		t.Fatal(err)
	}
	if err = runner.Init(t.Context(), restic.Repo{Location: "/repo", Password: secret.New(f.repo.Password)}); err != nil {
		t.Fatal(err)
	}
	c, b := f.attempt(t)
	result, err := s.Execute(t.Context(), c, b, root)
	if err != nil || result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || !result.GetBackup().GetIncomplete() || result.GetBackup().GetReceipt().GetExitCode() != 3 || result.GetBackup().GetReceipt().GetUnreadableFiles() == 0 {
		t.Fatalf("unreadable file was not reported as incomplete: %v %v", result, err)
	}
}

// AC: SPEC-0006 AC-47
func TestRootSandboxDiesWithCreatingDaemon(t *testing.T) {
	if os.Getenv("HALVO_PARENT_PROBE") == "1" {
		group := os.NewFile(3, "parent-cgroup")
		data := os.NewFile(4, "parent-data")
		binary := os.NewFile(5, "parent-probe")
		pw, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(write, "public-probe-password\n")
		_ = write.Close()
		sandbox := NewSandbox(Mounts{Data: data}, group)
		unlock := lockExecutionThread()
		defer unlock()
		child := sandbox.Command(t.Context(), "/proc/self/fd/4", "probe")
		child.ExtraFiles = append([]*os.File{pw, binary}, child.ExtraFiles...)
		child.Env = []string{"HALVO_PARENT_WAIT=1"}
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err = child.Run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	g, group, id := rootGroup(t)
	root := backupRoot(t)
	data, err := root.DupDataDir(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = data.Close() }()
	// Pass the pinned data descriptor through the parent process unchanged.
	probeDir := t.TempDir()
	executable := filepath.Join(probeDir, "probe")
	build := exec.CommandContext(t.Context(), "go")
	build.Args = append(build.Args, "build", "-o", executable, "./testdata/probe")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	probeAnchor, err := os.OpenRoot(probeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probeAnchor.Close() }()
	probe, err := probeAnchor.Open("probe")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	parent := exec.CommandContext(ctx, "/proc/self/exe", "-test.run=^TestRootSandboxDiesWithCreatingDaemon$")
	parent.ExtraFiles = []*os.File{group, data, probe}
	parent.Env = append(os.Environ(), "HALVO_PARENT_PROBE=1")
	stdout, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	parent.Stderr = os.Stderr
	if err = parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Process.Kill() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || line != "probe-ok\n" {
		_ = parent.Process.Kill()
		_ = parent.Wait()
		t.Fatal("sandbox did not start", line, err)
	}
	if err = parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = parent.Wait()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	cgroupAnchor, err := os.OpenRoot(g.root())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cgroupAnchor.Close() }()
	for {
		events, err := cgroupAnchor.ReadFile(filepath.Join("restic-"+id, "cgroup.events"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(events), "populated 0") {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("restic survived daemon death")
		case <-tick.C:
		}
	}
}
