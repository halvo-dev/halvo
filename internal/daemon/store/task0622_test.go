package store

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/egg/configfile"
	"google.golang.org/protobuf/proto"
)

// beta1Command is Command of v1.0.0-beta.1, the oldest rollback target: it has
// neither the DeleteFiles field nor the JSON methods.
type beta1Command struct {
	ID, ServerID, Action string
	Generation           uint64
	Phase                string
	ContainerID          string
	ReadyAt              time.Time
	StartDeadline        time.Time
	KillDeadline         time.Time
	ExecutionDeadline    time.Time
	ReceivedAt           time.Time
	CompletedAt          time.Time
	Outcome              daemonv1.CommandOutcome
	ErrorCode            string
	Admission            bool

	ProvisionDeadline    time.Time          `json:",omitzero"`
	PullDeadline         time.Time          `json:",omitzero"`
	ConfigDeadline       time.Time          `json:",omitzero"`
	InstallDeadline      time.Time          `json:",omitzero"`
	FixupDeadline        time.Time          `json:",omitzero"`
	ImageDigest          string             `json:",omitempty"`
	ConfigPlan           []configfile.Entry `json:",omitempty"`
	Reinstall            bool               `json:",omitempty"`
	InstallerContainerID string             `json:",omitempty"`
	FixupAttempt         int                `json:",omitempty"`
	FixupContainerID     string             `json:",omitempty"`
	FixupTimedOut        bool               `json:",omitempty"`
	LogOffset            int64              `json:",omitempty"`
	Install              *InstallOutcome    `json:",omitempty"`
	Revocation           *RevocationEntry   `json:",omitempty"`
	StartOutcome         []byte             `json:",omitempty"`
	ResourceUpdate       *ResourceUpdate    `json:",omitempty"`
	Transfer             []byte             `json:",omitempty"`
	TransferID           string             `json:",omitempty"`
	TransferAttempt      uint32             `json:",omitempty"`
	StoppedAt            time.Time          `json:",omitzero"`
	UpdateDaemon         []byte             `json:",omitempty"`
}

func row(t *testing.T, s *Store, id string) (data []byte, completed int64) {
	t.Helper()
	if err := s.db.QueryRowContext(t.Context(), "SELECT data,completed FROM commands WHERE id=?", id).Scan(&data, &completed); err != nil {
		t.Fatal(err)
	}
	return data, completed
}

// The rows of every other action stay byte-identical: the JSON methods change
// an unfinished file deletion only.
//
// Task: TASK-0622 AC-06
func TestCommandRowsOfOtherActionsAreUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 25, 1, 2, 3, 4, time.UTC)
	for _, action := range []string{"create", "start", "stop", "restart", "kill", "install", "update", "delete", "console", "backup", "restore", "compare-backup", "update-daemon", "transfer-in", "transfer-out", "node-settings", ""} {
		for _, phase := range []string{"accepted", "running", "done"} {
			c := Command{ID: "cmd", ServerID: "srv", Action: action, Generation: 3, Phase: phase, ReceivedAt: now, ErrorCode: "a<b>&\u2028", UpdateDaemon: []byte{1, 2}, LogOffset: 7, StoppedAt: now, Install: &InstallOutcome{LogTail: []string{"<x>"}}}
			if phase == "done" {
				c.CompletedAt, c.Outcome = now, daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED
			}
			want, err := json.Marshal(storedCommand(c))
			if err != nil {
				t.Fatal(err)
			}
			// A row of beta.1 has the same fields in the same order.
			var old beta1Command
			if err = json.Unmarshal(want, &old); err != nil {
				t.Fatal(err)
			}
			beta1, err := json.Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			byValue, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			byPointer, err := json.Marshal(&c)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(byValue, want) || !bytes.Equal(byPointer, want) || !bytes.Equal(beta1, want) {
				t.Fatalf("%s/%s:\n%s\n%s\n%s\nwant %s", action, phase, byValue, byPointer, beta1, want)
			}
			var back Command
			if err = json.Unmarshal(want, &back); err != nil || back.Phase != phase || back.Action != action || !back.CompletedAt.Equal(c.CompletedAt) {
				t.Fatalf("%s/%s: %+v %v", action, phase, back, err)
			}
		}
	}
}

// An unfinished deletion is open for this daemon in every query that uses the
// completed column, however old it is, and finished and failed for beta.1.
//
// Task: TASK-0622 AC-06
func TestUnfinishedFileDeletionRow(t *testing.T) {
	s := openTest(t, t.TempDir(), 1)
	ctx := t.Context()
	received := time.Now().Add(-30 * 24 * time.Hour)
	c := &Command{ID: "cmd", ServerID: "srv", Action: ActionDeleteFiles, ReceivedAt: received, ExecutionDeadline: received.Add(time.Minute)}
	c, fresh, err := s.Accept(ctx, c, received.Add(time.Minute))
	if err != nil || !fresh || c.Phase != "accepted" || !c.CompletedAt.IsZero() || c.DeleteFiles != nil {
		t.Fatalf("%+v %v %v", c, fresh, err)
	}

	data, completed := row(t, s, "cmd")
	if completed != 0 {
		t.Fatal("the row left the open commands", completed)
	}
	var old beta1Command
	if err = json.Unmarshal(data, &old); err != nil {
		t.Fatal(err)
	}
	if old.Phase != "done" || old.Outcome != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || old.ErrorCode != "operation_interrupted" || !old.CompletedAt.Equal(received) || old.Action != ActionDeleteFiles || old.ServerID != "srv" {
		t.Fatalf("beta.1 reads %+v", old)
	}

	open := func(from string, got *Command) {
		t.Helper()
		if got == nil || got.Phase != "accepted" || !got.CompletedAt.IsZero() || got.Outcome != 0 || got.ErrorCode != "" || got.DeleteFiles != nil {
			t.Fatalf("%s: %+v", from, got)
		}
	}
	// Retention.
	if err = s.Prune(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := s.Command(ctx, "cmd")
	if err != nil {
		t.Fatal(err)
	}
	open("Command", got)
	// Open commands at start, commitments, maintenance.
	list, err := s.Commands(ctx, time.Now(), 10)
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	open("Commands", list[0])
	// Hello and reconnect reports.
	_, list, _, err = s.Snapshot(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	open("Snapshot", list[0])
	// A redelivery.
	again, fresh, err := s.Accept(ctx, &Command{ID: "cmd", ServerID: "srv", Action: ActionDeleteFiles, ReceivedAt: time.Now()}, received)
	if err != nil || fresh {
		t.Fatal(fresh, err)
	}
	open("Accept", again)

	// The final row has the outcome and is finished for both, for beta.1 as
	// a failure.
	outcome := &daemonv1.DeleteServerFilesOutcome{Results: []*daemonv1.DeletedServerPath{{DeletedEntries: 2}, {ErrorCode: "file_denied", Partial: true, KeptEntries: 1}}}
	b, err := proto.Marshal(outcome)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c.Phase, c.CompletedAt, c.Outcome, c.DeleteFiles = "done", now, daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, &DeleteFiles{Outcome: b}
	if err = s.Commit(ctx, nil, []*Command{c}, nil); err != nil {
		t.Fatal(err)
	}
	if got, err = s.Command(ctx, "cmd"); err != nil || !proto.Equal(got.Result().GetDeleteServerFiles(), outcome) || got.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(got, err)
	}
	data, completed = row(t, s, "cmd")
	if err = json.Unmarshal(data, &old); err != nil || completed != now.Unix() || old.Phase != "done" || old.Outcome != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || old.ErrorCode != "operation_interrupted" {
		t.Fatalf("%d %+v %v", completed, old, err)
	}
	if err = s.Prune(ctx, now.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err = s.Command(ctx, "cmd"); err != nil || got != nil {
		t.Fatal("a finished deletion is not pruned", got, err)
	}
}

// Only a succeeded DeleteServerFiles carries an outcome; a damaged one is left
// out.
func TestFileDeletionResultWithoutOutcome(t *testing.T) {
	for name, c := range map[string]*Command{
		"failed":  {Action: ActionDeleteFiles, Phase: "done", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, ErrorCode: "server_deleting", DeleteFiles: &DeleteFiles{}},
		"none":    {Action: ActionDeleteFiles, Phase: "done", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED},
		"damaged": {Action: ActionDeleteFiles, Phase: "done", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, DeleteFiles: &DeleteFiles{Outcome: []byte{0xff}}},
	} {
		if r := c.Result(); r.GetDeleteServerFiles() != nil {
			t.Fatal(name, r)
		}
	}
}

// A rolled back v1.0.0-beta.1 has no field for the outcome, and the panel
// closes the stream on a succeeded deletion without one. It reads a finished
// deletion as a failure; this daemon still reads the success and the outcome,
// also after the row was written again.
//
// Task: TASK-0622 AC-06
func TestAttackFinishedFileDeletionOnBeta1(t *testing.T) {
	now := time.Date(2026, 12, 25, 1, 2, 3, 4, time.UTC)
	for name, tc := range map[string]struct {
		paths []*daemonv1.DeletedServerPath
		code  string
	}{
		"deleted":            {paths: []*daemonv1.DeletedServerPath{{DeletedEntries: 3}}},
		"only missing paths": {paths: []*daemonv1.DeletedServerPath{{ErrorCode: "not_found"}, {ErrorCode: "not_found"}}},
		"denied":             {paths: []*daemonv1.DeletedServerPath{{ErrorCode: "file_denied", KeptEntries: 1, Partial: true}}},
		"nothing to say":     {paths: []*daemonv1.DeletedServerPath{{}}},
		"failed":             {code: "server_deleting"},
	} {
		t.Run(name, func(t *testing.T) {
			c := Command{ID: "cmd", ServerID: "srv", Action: ActionDeleteFiles, Phase: "done", ReceivedAt: now, CompletedAt: now}
			wantOld := "operation_interrupted"
			var outcome *daemonv1.DeleteServerFilesOutcome
			if tc.code != "" {
				c.Outcome, c.ErrorCode, wantOld = daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, tc.code, tc.code
			} else {
				outcome = &daemonv1.DeleteServerFilesOutcome{Results: tc.paths}
				b, err := proto.Marshal(outcome)
				if err != nil {
					t.Fatal(err)
				}
				c.Outcome, c.DeleteFiles = daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, &DeleteFiles{Outcome: b}
			}
			want := c.Result()
			first, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			if !proto.Equal(c.Result(), want) {
				t.Error("writing the row changed the command")
			}
			var old beta1Command
			if err = json.Unmarshal(first, &old); err != nil {
				t.Fatal(err)
			}
			if old.Phase != "done" || old.Outcome != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || old.ErrorCode != wantOld || !old.CompletedAt.Equal(now) {
				t.Errorf("beta.1 reads %s %v %q", old.Phase, old.Outcome, old.ErrorCode)
			}
			var got Command
			if err = json.Unmarshal(first, &got); err != nil {
				t.Fatal(err)
			}
			if r := got.Result(); !proto.Equal(r, want) || !proto.Equal(r.GetDeleteServerFiles(), outcome) {
				t.Errorf("this daemon reads %v, want %v", r, want)
			}
			again, err := json.Marshal(got)
			if err != nil || !bytes.Equal(again, first) {
				t.Errorf("written again:\n%s\n%s %v", again, first, err)
			}
		})
	}
}
