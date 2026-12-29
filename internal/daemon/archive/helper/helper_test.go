package helper

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/fs"
)

// The operator reads in the log why the node cannot decode these formats, and
// not the name of the file somebody wanted to extract.
// Task: TASK-0577
func TestUnavailableIsLoggedWithoutTheFile(t *testing.T) {
	var out bytes.Buffer
	h := New(t.Context(), backup.ArchiveGroups{Root: t.TempDir()}, slog.New(slog.NewTextHandler(&out, nil)))
	err := h.unavailable(&fs.Error{Op: "open", Path: "private/name.7z", Cause: errors.New("no user namespaces")})
	if !errors.Is(err, archive.ErrUnavailable) {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "level=ERROR") || !strings.Contains(s, "no user namespaces") || strings.Contains(s, "private") {
		t.Fatal(s)
	}
}

// A canceled extraction kills the helper, which looks like any other failure of
// it. It ends with the reason of the caller, and the log does not blame the
// node for it.
// Task: TASK-0577
func TestOutcomeOfACanceledHelper(t *testing.T) {
	var out bytes.Buffer
	h := New(t.Context(), backup.ArchiveGroups{Root: t.TempDir()}, slog.New(slog.NewTextHandler(&out, nil)))
	stopped := errors.New("stopped")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(stopped)
	if err := h.outcome(ctx, "archive-x", errors.New("signal: killed")); !errors.Is(err, stopped) || out.Len() != 0 {
		t.Fatalf("%v, log %q", err, out.String())
	}
}

// The sandbox can tell only by its exit code which step failed, and the
// operator reads that step in the log. Any other code is one of the helper.
// Task: TASK-0577
func TestOutcomeNamesTheFailedStep(t *testing.T) {
	seen := map[string]bool{}
	for code, want := range map[int]string{
		117: "", 118: "filter of the archive helper", 119: "CGO_ENABLED=0", 120: "start halvod", 121: "privileges",
		122: "leave the file system", 123: "copy halvod", 124: "mount", 125: "not started by the daemon", 126: "",
	} {
		var out bytes.Buffer
		h := New(t.Context(), backup.ArchiveGroups{Root: t.TempDir()}, slog.New(slog.NewTextHandler(&out, nil)))
		ended := exec.CommandContext(t.Context(), "sh", "-c", "exit "+strconv.Itoa(code)).Run() //nolint:gosec // a constant of this test
		err := h.outcome(t.Context(), "archive-x", ended)
		_, reason, logged := strings.Cut(out.String(), "7z and rar archives are refused")
		if want == "" {
			if !errors.Is(err, archive.ErrInvalid) || logged {
				t.Errorf("%d: %v, log %q", code, err, out.String())
			}
			continue
		}
		if !errors.Is(err, archive.ErrUnavailable) || !strings.Contains(reason, want) || seen[reason] {
			t.Errorf("%d: %v, log %q, want %q", code, err, out.String(), want)
		}
		seen[reason] = true
	}
}

// FuzzHelperOutput: what the helper wrote arrives unchanged, and it ends like a
// whole stream only when the helper ended well. A helper that dies behind a
// complete looking tar must not pass.
// AC: SPEC-0003 AC-55
func FuzzHelperOutput(f *testing.F) {
	f.Add([]byte(nil), uint8(0), uint16(1))
	f.Add([]byte("tar"), uint8(archive.HelperEntries), uint16(2))
	f.Add(make([]byte, 100<<10), uint8(255), uint16(4096))
	f.Fuzz(func(t *testing.T, out []byte, code uint8, chunk uint16) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		s := &stream{cancel: func() {}, pipe: r, done: make(chan struct{})}
		go func() {
			_, _ = w.Write(out)
			_ = w.Close()
			if code != 0 {
				s.err = archive.HelperError(int(code))
			}
			close(s.done)
		}()
		var got []byte
		b := make([]byte, int(chunk)+1)
		for err == nil {
			var n int
			n, err = s.Read(b)
			got = append(got, b[:n]...)
		}
		if !bytes.Equal(got, out) {
			t.Fatalf("%d bytes became %d", len(out), len(got))
		}
		if code == 0 != errors.Is(err, io.EOF) {
			t.Fatalf("exit code %d ends with %v", code, err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	})
}
