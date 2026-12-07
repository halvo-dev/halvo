//go:build linux

package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/restic"
	"golang.org/x/sys/unix"
)

type threadDump struct {
	*dumpRunner
	thread int
}

func (r *threadDump) Dump(ctx context.Context, repo restic.Repo, snapshot, path string, w io.Writer) error {
	if unix.Gettid() != r.thread {
		return errors.New("dump left its pinned execution thread")
	}
	return r.dumpRunner.Dump(ctx, repo, snapshot, path, w)
}

func TestRestoreDumpUsesCreatingThread(t *testing.T) {
	f := newRestoreFixture(t)
	f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) {
		return &threadDump{dumpRunner: f.dump, thread: unix.Gettid()}, func() {}, nil
	}
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
	if err != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(r, err)
	}
}
