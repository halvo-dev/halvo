//go:build linux && halvo_root

package quota

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/testfs"
)

// slowProbeTimeout is the bound for the delayed device. ProbeTimeout is meant
// for one source of delay; a busy CI disk adds its own to every sync, which
// took a probe past 30 s. TestProbeBoundErrorNamesTheTimeout pins the product's bound.
const slowProbeTimeout = 4 * ProbeTimeout

// TestProbeOnSlowDiskStaysEnforced is the TASK-0274 regression: on a data
// filesystem whose writes and flushes each wait (a disk busy with unrelated
// writeback, as on the CI VM where every root package's loop images share one
// disk), the enforcement probe takes longer than the former 10 s bound. It
// must still finish and report project quotas.
func TestProbeOnSlowDiskStaysEnforced(t *testing.T) {
	for _, kind := range []string{testfs.XFS, testfs.Ext4} {
		t.Run(kind, func(t *testing.T) {
			mount := testfs.Delayed(t, kind, 8*time.Millisecond)
			c := rootConfig(t, mount)
			c.probeTimeout = slowProbeTimeout
			start := time.Now()
			m, report, err := Detect(t.Context(), c)
			elapsed := time.Since(start)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := m.Close(); err != nil {
					t.Error(err)
				}
			})
			if report.Mode != ModeProjectQuota || report.ProbeError != "" {
				t.Fatalf("probe after %v: %+v", elapsed, report)
			}
			t.Logf("%s probe on the delayed device: %v", kind, elapsed)
			// The XFS probe (control write, then limited write: 768 syncs)
			// must exceed the former bound, or this test no longer covers it.
			if kind == testfs.XFS && elapsed <= 10*time.Second {
				t.Fatalf("xfs probe took %v; the delay no longer exceeds the former 10 s bound", elapsed)
			}
		})
	}
}

// TestProbeBoundExpiryFallsBackToMeasured injects a bound far below the
// delayed device's probe time instead of waiting 30 s: the probe is killed,
// Detect keeps measured mode exactly as for any other probe failure, and the
// report names the timeout so the daemon's single fallback WARN carries it.
//
// Task: TASK-0330 AC-01
func TestProbeBoundExpiryFallsBackToMeasured(t *testing.T) {
	for _, kind := range []string{testfs.XFS, testfs.Ext4} {
		t.Run(kind, func(t *testing.T) {
			mount := testfs.Delayed(t, kind, 8*time.Millisecond)
			c := rootConfig(t, mount)
			c.probeTimeout = 500 * time.Millisecond
			// The daemon logs the fallback once (platform/storage.go, with
			// report.ProbeError as the reason); the killed probe itself must
			// clean up without a second warning.
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
			m, report, err := Detect(t.Context(), c)
			slog.SetDefault(previous)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := m.Close(); err != nil {
					t.Error(err)
				}
			})
			if logs.Len() != 0 {
				t.Fatalf("probe timeout logged by the quota package: %s", logs.String())
			}
			if report.Mode != ModeMeasured || m.Mode() != ModeMeasured {
				t.Fatalf("mode after an expired bound: %+v", report)
			}
			if !strings.Contains(report.ProbeError, ErrProbeTimeout.Error()) || !strings.Contains(report.ProbeError, "500ms bound") {
				t.Fatalf("probe error does not name the timeout: %q", report.ProbeError)
			}
			// The killed probe still cleans up: a second Detect with enough
			// time reuses the persisted key and enforces quotas.
			if err = m.Close(); err != nil {
				t.Fatal(err)
			}
			c.probeTimeout = slowProbeTimeout
			again, report, err := Detect(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			m = again
			if report.Mode != ModeProjectQuota || report.ProbeError != "" {
				t.Fatalf("second probe: %+v", report)
			}
		})
	}
}
