//go:build linux && halvo_root

package archive_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ulikunitz/xz/lzma"
	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/archive"
	at "github.com/halvo/halvo/internal/daemon/archive/archivetest"
	"github.com/halvo/halvo/internal/daemon/archive/decoder"
	"github.com/halvo/halvo/internal/daemon/archive/helper"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/testfs"
)

// The test binary stands in for halvod: the sandbox starts it again, and it
// takes the same two branches as cmd/halvod. An archive that begins with
// testArchive makes the helper misbehave, inside the same sandbox.
func init() {
	if len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case backup.ArchiveSandboxCommand:
		os.Exit(int(backup.RunArchiveSandbox(os.Args[2:])))
	case backup.ArchiveHelperCommand:
		task := make([]byte, 64)
		n, _ := unix.Pread(3, task, 0) // an os.File would close the descriptor one day
		if what, ok := bytes.CutPrefix(task[:max(n, 0)], []byte(testArchive)); ok {
			os.Exit(misbehave(string(what)))
		}
		os.Exit(decoder.Main())
	}
}

const testArchive = "7z\xbc\xaf\x27\x1ctest "

func misbehave(what string) int {
	if failure := backup.ConfineArchiveHelper(); failure != 0 {
		return int(failure)
	}
	// The start of a file shows the test that the helper is at work. It is more
	// than the pipe holds, so the helper still runs when the test reads it.
	out := tar.NewWriter(os.Stdout)
	if out.WriteHeader(&tar.Header{Name: "started", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1 << 20}) != nil {
		return 1
	}
	if _, err := out.Write(make([]byte, 512<<10)); err != nil {
		return 1
	}
	switch what {
	case "wait":
		<-time.After(time.Hour)
	case "memory":
		var keep [][]byte
		for range 16 { // 1 GiB
			b := make([]byte, 64<<20)
			for i := 0; i < len(b); i += 4096 {
				b[i] = 1
			}
			keep = append(keep, b)
		}
		return len(keep)
	case "crash":
		panic("crash")
	}
	return 0
}

// watched tells the test when the helper answered for the first time.
type watched struct {
	archive.Helper
	started func()
}

type watchedStream struct {
	io.ReadCloser
	started func()
}

func (w watched) Decode(ctx context.Context, src *fs.Reader) (io.ReadCloser, error) {
	s, err := w.Helper.Decode(ctx, src)
	if err != nil {
		return nil, err
	}
	return watchedStream{s, sync.OnceFunc(w.started)}, nil
}

func (s watchedStream) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	if n > 0 {
		s.started()
	}
	return n, err
}

// sandboxed returns the helper of a node with cgroups of its own and a
// function that names those which exist. The test must leave none.
func sandboxed(t *testing.T) (archive.Helper, func() []string) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	root := testfs.Cgroup(t)
	groups := func() []string {
		t.Helper()
		dirs, err := filepath.Glob(filepath.Join(root, "archive-*"))
		must(t, err)
		return dirs
	}
	t.Cleanup(func() {
		if left := groups(); len(left) != 0 {
			t.Error("cgroups left behind:", left)
		}
	})
	return prompt{helper.New(t.Context(), backup.ArchiveGroups{Root: root}, slog.New(slog.NewTextHandler(t.Output(), nil)))}, groups
}

// The same archives as without the sandbox.
// AC: SPEC-0003 AC-55
// Task: TASK-0577 AC-01
func TestRootSevenZipAndRar(t *testing.T) {
	h, _ := sandboxed(t)
	fixtures(t, h)
}

// AC: SPEC-0003 AC-55
// Task: TASK-0577 AC-01
func TestRootAttackSevenZipAndRar(t *testing.T) {
	h, _ := sandboxed(t)
	refused(t, h)
}

// TestRootAttackHelperEnds: a helper that is killed, crashes, takes too much
// memory or never ends fails the extraction with the right error, and leaves
// no file, no process and no cgroup behind.
// AC: SPEC-0003 AC-55
func TestRootAttackHelperEnds(t *testing.T) {
	for name, c := range map[string]struct {
		what   string
		lim    archive.Limits
		end    func(cancel func(), group string)
		want   error
		reason string
	}{
		"memory":    {what: "memory", want: archive.ErrLimit, reason: "memory"},
		"crash":     {what: "crash", want: archive.ErrInvalid, reason: "did not finish"},
		"no answer": {what: "exit", want: archive.ErrInvalid, reason: "truncated"},
		"killed": {what: "wait", want: archive.ErrInvalid, reason: "did not finish", end: func(_ func(), group string) {
			if err := os.WriteFile(filepath.Join(group, "cgroup.kill"), []byte("1"), 0); err != nil {
				t.Error(err)
			}
		}},
		"canceled":  {what: "wait", want: context.Canceled, end: func(cancel func(), _ string) { cancel() }},
		"too long":  {what: "wait", want: context.DeadlineExceeded, lim: archive.Limits{MaxDuration: 2 * time.Second}},
		"no output": {what: "wait", want: archive.ErrIdle, lim: archive.Limits{IdleTimeout: 2 * time.Second}},
	} {
		t.Run(name, func(t *testing.T) {
			h, groups := sandboxed(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			seen := false
			c.lim.RatioGraceBytes = 1 << 20 // what the helper writes is larger than the archive
			c.lim.Helper = watched{h, func() {
				running := groups()
				if seen = len(running) == 1; seen && c.end != nil {
					c.end(cancel, running[0])
				}
			}}
			_, _, err := archive.NewTestServer(t).Unpack(ctx, t, []byte(testArchive+c.what), "out", false, c.lim)
			if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.reason) {
				t.Errorf("got %v, want %v (%s)", err, c.want, c.reason)
			}
			if !seen {
				t.Error("the helper was not seen at work")
			}
		})
	}
}

// TestRootNewEndsWhatIsLeft: the start of the daemon ends a helper that the
// one before it could not end, and removes its cgroup.
// Task: TASK-0577
func TestRootNewEndsWhatIsLeft(t *testing.T) {
	groups := backup.ArchiveGroups{Root: testfs.Cgroup(t)}
	name, group, err := groups.Open(t.Context())
	must(t, err)
	defer func() { _ = group.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	left := exec.CommandContext(ctx, "sleep", "3600")
	left.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(group.Fd())}
	must(t, left.Start())
	var log bytes.Buffer
	helper.New(t.Context(), groups, slog.New(slog.NewTextHandler(&log, nil)))
	if _, err = os.Stat(filepath.Join(groups.Root, name)); !errors.Is(err, os.ErrNotExist) || log.Len() != 0 {
		t.Errorf("the cgroup is still there: %v, log %q", err, log.String())
	}
	if err = left.Wait(); err == nil || ctx.Err() != nil {
		t.Error("the process lives on:", err)
	}
}

// TestRootTwoHelpers: a node has two helpers at the same time. A third
// extraction starts none before one of them has ended.
// AC: SPEC-0003 AC-55
func TestRootTwoHelpers(t *testing.T) {
	h, groups := sandboxed(t)
	s := archive.NewTestServer(t)
	src := s.Open(t, []byte(testArchive+"wait"))
	streams := make([]io.ReadCloser, archive.MaxHelpers)
	for i := range streams {
		var err error
		streams[i], err = h.Decode(t.Context(), src)
		must(t, err)
	}
	if n := len(groups()); n != 2 {
		t.Fatal("helpers:", n)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := h.Decode(ctx, src); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a third helper:", err)
	}
	if n := len(groups()); n != 2 {
		t.Fatal("helpers:", n)
	}
	must(t, streams[0].Close())
	third, err := h.Decode(t.Context(), src)
	must(t, err)
	must(t, third.Close())
	must(t, streams[1].Close())
}

// TestRootHelperMemory: the largest dictionary that is allowed fits into the
// memory of the helper, and so does another one behind it.
// AC: SPEC-0003 AC-55
func TestRootHelperMemory(t *testing.T) {
	h, _ := sandboxed(t)
	const size = 264 << 20 // more than the dictionary, so that all of it is used
	var packed bytes.Buffer
	w, err := lzma.NewWriter2(&packed)
	must(t, err)
	zero := make([]byte, size)
	_, err = w.Write(zero)
	must(t, errors.Join(err, w.Close()))
	folder := at.Folder{Coder: at.Coder("\x21", 32), Packed: packed.Bytes(), Files: []at.Entry{{Name: "a", Data: string(zero)}}}
	second := folder
	second.Files = []at.Entry{{Name: "b", Data: folder.Files[0].Data}}
	stream, err := h.Decode(t.Context(), archive.NewTestServer(t).Open(t, at.SevenZipFolders(folder, second)))
	must(t, err)
	n, err := io.Copy(io.Discard, stream)
	must(t, errors.Join(err, stream.Close()))
	if n < 2*size {
		t.Fatal(n, "bytes")
	}
}
