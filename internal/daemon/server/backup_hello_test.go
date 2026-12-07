package server

import (
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
)

func TestHelloKeepsBackupSettlementBeforeManagementPages(t *testing.T) {
	var commands []*store.Command
	for range HelloCommandLimit {
		commands = append(commands, &store.Command{ID: ids.New(ids.Command), Action: "install", Phase: "done"})
	}
	for range 2 {
		result := &daemonv1.CommandResult{Snapshots: &daemonv1.SnapshotList{NextCursor: strings.Repeat("p", 384<<10)}}
		b, err := proto.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		commands = append(commands, &store.Command{ID: ids.New(ids.Command), Action: "backup-management", Phase: "done", Backup: &store.BackupAttempt{Result: b}})
	}
	want := map[string]bool{}
	for i := range 100 {
		c := &store.Command{ID: ids.New(ids.Command), Action: "backup", Phase: "done", Backup: &store.BackupAttempt{ID: ids.New(ids.BackupAttempt), Fenced: i%2 == 0}}
		if i%2 != 0 {
			result := &daemonv1.CommandResult{Backup: &daemonv1.BackupOutcome{Receipt: &daemonv1.BackupReceipt{SnapshotId: strings.Repeat("a", 64), Summary: []byte(`{"message_type":"summary"}`)}}}
			c.Backup.Result, _ = proto.Marshal(result)
		}
		commands = append(commands, c)
		want[c.ID] = true
	}
	for _, entries := range [][]*store.Command{commands, commands[HelloCommandLimit:]} {
		statuses, truncation := boundedStatuses(entries)
		if !truncation.GetCommandEntries() {
			t.Fatal("overflow not flagged")
		}
		seen := map[string]bool{}
		for _, st := range statuses {
			seen[st.CommandId] = true
		}
		for id := range want {
			if !seen[id] {
				t.Fatal("settlement proof evicted", id)
			}
		}
		if proto.Size(&daemonv1.HelloRequest{Commands: statuses}) > HelloCommandBytes {
			t.Fatal("command budget exceeded")
		}
	}
}

func TestWholeHelloDropsManagementBeforeBackupProof(t *testing.T) {
	proof := &daemonv1.CommandStatus{CommandId: "fenced", Fenced: true}
	page := &daemonv1.CommandStatus{CommandId: "page", Result: &daemonv1.CommandResult{Snapshots: &daemonv1.SnapshotList{NextCursor: strings.Repeat("p", HelloMaxBytes)}}}
	h := &daemonv1.HelloRequest{Commands: []*daemonv1.CommandStatus{page, proof}}
	BoundHello(h)
	if len(h.Commands) != 1 || h.Commands[0] != proof {
		t.Fatal("whole-Hello budget discarded proof first", h.Commands)
	}
}
