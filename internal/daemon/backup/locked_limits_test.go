package backup

import (
	"bytes"
	"context"
	"os"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0014 D59 (review M2): with --no-remote-settings the node's locked
// backup limits replace the limits each command carries: a backup runs
// restic at the locked upload limit, a restore and a download at the
// locked download limit, whatever the panel sent. Unlocked, the command's
// limits apply as before.
func TestLockedBackupLimitsReplaceCommandLimits(t *testing.T) {
	locked := func(context.Context) (uint32, uint32, bool) { return 100, 55, true }
	unlocked := func(context.Context) (uint32, uint32, bool) { return 100, 55, false }

	t.Run("backup", func(t *testing.T) {
		for name, tc := range map[string]struct {
			limits func(context.Context) (uint32, uint32, bool)
			want   uint64
		}{"locked": {locked, 100}, "unlocked": {unlocked, 1}, "nil": {nil, 1}} {
			t.Run(name, func(t *testing.T) {
				f := newFixture(t)
				f.s.o.LockedLimits = tc.limits
				c, b := f.attempt(t)
				b.UploadLimitKib = 1
				result, err := f.s.Execute(t.Context(), c, b, backupRoot(t))
				if err != nil || result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
					t.Fatal(result, err)
				}
				if f.r.options.UploadLimitKiB != tc.want {
					t.Fatalf("restic upload limit %d, want %d", f.r.options.UploadLimitKiB, tc.want)
				}
			})
		}
	})
	t.Run("restore", func(t *testing.T) {
		f := newRestoreFixture(t)
		f.s.o.LockedLimits = locked
		var got []uint64
		f.s.o.Factory = func(m Mounts, _ *os.File) (Runner, func(), error) {
			got = append(got, m.DownloadLimitKiB)
			return f.dump, func() {}, nil
		}
		c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_MERGE)
		b.DownloadLimitKib = 3
		if r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit); err != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal(r, err)
		}
		if len(got) == 0 || got[0] != 55 {
			t.Fatalf("restore download limits %v, want 55", got)
		}
	})
	t.Run("download", func(t *testing.T) {
		f := newFixture(t)
		f.s.o.LockedLimits = locked
		payload := restoreTar(t, "world/level.dat", "snapshot bytes")
		var got []uint64
		f.s.o.Factory = func(m Mounts, _ *os.File) (Runner, func(), error) {
			got = append(got, m.DownloadLimitKiB)
			return &dumpRunner{fakeRunner: f.r, tar: payload}, func() {}, nil
		}
		c := prepareDownload(t, f, ids.New(ids.Server), 3600)
		p := c.GetPrepareBackupDownload()
		var out bytes.Buffer
		if err := f.s.Download(t.Context(), p.ServerId, p.BackupId, p.TokenJti, &out, func(string) {}, func() {}); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0] != 55 {
			t.Fatalf("download limits %v, want 55 (the command carries 17)", got)
		}
	})
}
