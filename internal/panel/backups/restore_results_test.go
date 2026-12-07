package backups_test

import (
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func TestRestoreSkipWarningPersistenceAndProjection(t *testing.T) {
	maxSample := make([]string, 16)
	for i := range maxSample {
		maxSample[i] = "links/" + strings.Repeat("a", i+1)
	}
	for _, tc := range []struct {
		name    string
		count   uint32
		sample  []string
		invalid bool
		older   bool
		failed  bool
	}{
		{name: "DONE with warnings", count: 2, sample: []string{"world/link", "mods/ä.jar"}},
		{name: "maximum cardinality", count: 16, sample: maxSample},
		{name: "UTF-8 byte boundary", count: 1, sample: []string{strings.Repeat("界", 85) + "x"}},
		{name: "maximum count", count: math.MaxUint32, sample: []string{"link"}},
		{name: "empty valid sample", count: 7},
		{name: "older outcome", older: true},
		{name: "failed outcome retains warnings", count: 1, sample: []string{"link"}, failed: true},
		{name: "too many entries", count: 17, sample: append(append([]string{}, maxSample...), "extra"), invalid: true},
		{name: "sample exceeds count", count: 1, sample: []string{"one", "two"}, invalid: true},
		{name: "sample with zero count", sample: []string{"one"}, invalid: true},
		{name: "UTF-8 over byte bound", count: 1, sample: []string{strings.Repeat("界", 85) + "xy"}, invalid: true},
		{name: "absolute path", count: 1, sample: []string{"/bad-secret-sample"}, invalid: true},
		{name: "parent path", count: 1, sample: []string{"../bad-secret-sample"}, invalid: true},
		{name: "internal parent component", count: 1, sample: []string{"dir/../bad-secret-sample"}, invalid: true},
		{name: "current directory", count: 1, sample: []string{"."}, invalid: true},
		{name: "empty entry", count: 1, sample: []string{""}, invalid: true},
		{name: "NUL", count: 1, sample: []string{"bad-secret-sample\x00"}, invalid: true},
		{name: "newline", count: 1, sample: []string{"bad-secret-sample\n"}, invalid: true},
		{name: "DEL", count: 1, sample: []string{"bad-secret-sample\x7f"}, invalid: true},
		{name: "C1 control", count: 1, sample: []string{"bad-secret-sample\u0085"}, invalid: true},
		{name: "invalid UTF-8", count: 1, sample: []string{string([]byte{0xff})}, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, b, _ := readyReviewBackup(t, 5)
			before := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.server, Cookie: w.cookie})
			var initial openapi.Server
			before.JSON(t, &initial)
			if before.Status != http.StatusOK || initial.RestoreResult != nil {
				t.Fatal("server without restore acquired a result")
			}
			r, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", false)
			if err != nil {
				t.Fatal(err)
			}
			if r.SkippedAbsoluteSymlinks != nil || r.SkippedSample != nil {
				t.Fatal("admission asserted a warning outcome")
			}
			sender := &operationSender{}
			w.s.Sender = sender
			command := operationID(t, w, r.Id)
			_ = w.s.DeliverOperation(t.Context(), command)
			if sender.cmd == nil {
				t.Fatal("restore not delivered")
			}
			if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, paneltest.Accepted(command, w.p.Clock.Now().Add(time.Hour))); err != nil {
				t.Fatal(err)
			}
			result := paneltest.Result(command, "")
			result.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now())
			result.GetCommandResult().Restore = &daemonv1.RestoreOutcome{PhaseReached: daemonv1.RestorePhase_RESTORE_PHASE_DONE, SkippedAbsoluteSymlinks: tc.count, SkippedSample: tc.sample}
			if tc.failed {
				result.GetCommandResult().Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED
				result.GetCommandResult().ErrorCode = "restore_verification_failed"
				result.GetCommandResult().Restore.PhaseReached = daemonv1.RestorePhase_RESTORE_PHASE_VERIFIED
			}
			for range 2 {
				if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, result); err != nil {
					t.Fatalf("warning poisoned terminal import: %v", err)
				}
			}
			var count *int64
			var sample []string
			var active *string
			var latest string
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT r.skipped_absolute_symlinks,r.skipped_sample,s.restore_state,s.latest_restore_id FROM backups.restores r JOIN servers.servers s ON s.id=r.server_id WHERE r.id=$1`, r.Id).Scan(&count, &sample, &active, &latest); err != nil {
				t.Fatal(err)
			}
			if active != nil || latest != r.Id {
				t.Fatal("terminal outcome lost the retained restore reference")
			}
			if tc.older {
				if count != nil || sample != nil {
					t.Fatal("older outcome was converted to an exact zero")
				}
			} else if count == nil || *count != int64(tc.count) {
				t.Fatalf("count discarded: %v", count)
			}
			if tc.invalid {
				if sample != nil || !strings.Contains(w.p.Logs.String(), "Dropped invalid restore skip sample") || strings.Contains(w.p.Logs.String(), "bad-secret-sample") {
					t.Fatal("invalid sample was persisted, not logged, or logged as raw data")
				}
			} else if !tc.older && !reflect.DeepEqual(sample, append([]string{}, tc.sample...)) {
				t.Fatalf("valid sample changed: %#v", sample)
			}
			view := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.server, Cookie: w.cookie})
			var server openapi.Server
			view.JSON(t, &server)
			if view.Status != http.StatusOK || server.RestoreResult == nil || server.RestoreResult.Id != r.Id || server.RestoreState != nil {
				t.Fatalf("missing result after clearing restore state: %d", view.Status)
			}
			got := server.RestoreResult
			if !reflect.DeepEqual(got.SkippedAbsoluteSymlinks, count) {
				t.Fatal("Restore model lost the count")
			}
			if sample == nil && got.SkippedSample != nil || sample != nil && (got.SkippedSample == nil || !reflect.DeepEqual(*got.SkippedSample, sample)) {
				t.Fatal("Restore model lost the validated sample")
			}
			if !tc.failed && (got.State != openapi.RestoreStateSucceeded || got.PhaseReached == nil || *got.PhaseReached != openapi.BackupRestorePhaseDone) {
				t.Fatal("DONE with skips did not remain successful")
			}
			if tc.failed && (got.State != openapi.RestoreStateFailed || got.ErrorType == nil || *got.ErrorType != "urn:halvo:problem:restore_verification_failed") {
				t.Fatal("failed Restore read model lost its outcome")
			}
		})
	}
}

func TestRestoreSkipWarningsResetOnNextRestore(t *testing.T) {
	w, b, _ := readyReviewBackup(t, 5)
	first, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", false)
	if err != nil {
		t.Fatal(err)
	}
	command := operationID(t, w, first.Id)
	_ = w.s.DeliverOperation(t.Context(), command)
	result := paneltest.Result(command, "")
	result.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now())
	result.GetCommandResult().Restore = &daemonv1.RestoreOutcome{PhaseReached: daemonv1.RestorePhase_RESTORE_PHASE_DONE, SkippedAbsoluteSymlinks: 1, SkippedSample: []string{"link"}}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, result); err != nil {
		t.Fatal(err)
	}
	second, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", false)
	if err != nil {
		t.Fatal(err)
	}
	view := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.server, Cookie: w.cookie})
	var server openapi.Server
	view.JSON(t, &server)
	if view.Status != http.StatusOK || server.RestoreResult == nil || server.RestoreResult.Id != second.Id || server.RestoreResult.State != openapi.RestoreStatePending || server.RestoreResult.SkippedAbsoluteSymlinks != nil || server.RestoreResult.SkippedSample != nil {
		t.Fatal("new restore reused the previous outcome")
	}
	// A replay of the completed predecessor cannot overwrite the new pointer.
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, result); err != nil {
		t.Fatal(err)
	}
	var latest string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT latest_restore_id FROM servers.servers WHERE id=$1`, w.server).Scan(&latest); err != nil || latest != second.Id {
		t.Fatalf("old result replaced current restore: %s %v", latest, err)
	}
}
