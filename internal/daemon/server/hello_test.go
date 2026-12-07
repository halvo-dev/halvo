package server

import (
	"context"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
)

// AC-49 (D39, D54): 10 open commands and 990 finished installs with full
// 8 KiB tails fill the Hello list; the request stays ≤ 1 MiB, the tails total
// ≤ 256 KiB (SPEC-0005 D60) with the oldest emptied first, no open command or final outcome
// is missing, and a 1 001st finished command is not listed.
// AC: SPEC-0002 AC-49
func TestHelloBounds(t *testing.T) {
	db, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	server := ids.New(ids.Server)
	now := time.Now()
	line := strings.Repeat("t", 81)
	tail := make([]string, 100) // 100 × 81 bytes ≈ 8 KiB
	for i := range tail {
		tail[i] = line
	}
	var all []*store.Command
	var open []string
	for i := 0; i < 10; i++ {
		c := &store.Command{ID: ids.New(ids.Command), ServerID: server, Action: "install", Generation: 1, ReceivedAt: now, ExecutionDeadline: now.Add(time.Hour), Phase: "installing"}
		open = append(open, c.ID)
		all = append(all, c)
	}
	var finished []string
	exit := int32(0)
	for i := 0; i < 991; i++ {
		c := &store.Command{ID: ids.New(ids.Command), ServerID: server, Action: "install", Generation: 1, ReceivedAt: now, ExecutionDeadline: now.Add(time.Hour), Phase: "done", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, CompletedAt: now.Add(-time.Duration(991-i) * time.Second), Install: &store.InstallOutcome{ExitCode: &exit, LogTail: tail}}
		finished = append(finished, c.ID) // ascending completion: finished[0] is the oldest
		all = append(all, c)
	}
	if err = db.Commit(context.Background(), nil, all, nil); err != nil {
		t.Fatal(err)
	}
	_, commands, _, err := db.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	statuses, truncation := boundedStatuses(commands)
	if !truncation.GetCommandEntries() {
		t.Fatal("cut command entries are not flagged")
	}
	if len(statuses) != HelloCommandLimit {
		t.Fatalf("%d statuses", len(statuses))
	}
	listed := map[string]*daemonv1.CommandStatus{}
	for i, s := range statuses {
		listed[s.GetCommandId()] = s
		if i < 10 && !s.GetOpen() {
			t.Fatal("open commands are not listed first")
		}
	}
	for _, id := range open {
		if listed[id] == nil || !listed[id].GetOpen() {
			t.Fatalf("open command %s missing", id)
		}
	}
	if listed[finished[0]] != nil {
		t.Fatal("the 1 001st (oldest) finished command is listed")
	}
	total := 0
	emptied := 0
	for _, id := range finished[1:] {
		s := listed[id]
		if s == nil || s.GetResult().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatalf("final outcome of %s missing", id)
		}
		install := s.GetResult().GetInstall()
		for _, l := range install.GetLogTail() {
			total += len(l)
		}
		if len(install.GetLogTail()) == 0 {
			emptied++
			if !install.GetLogTruncated() {
				t.Fatal("emptied tail without log_truncated")
			}
		}
	}
	if total > HelloTailBytes || emptied == 0 {
		t.Fatalf("tails %d bytes, %d emptied", total, emptied)
	}
	// The oldest listed finished tails are emptied first.
	seenFull := false
	for _, id := range finished[1:] {
		full := len(listed[id].GetResult().GetInstall().GetLogTail()) > 0
		if seenFull && !full {
			t.Fatal("a newer tail was emptied before an older one")
		}
		seenFull = seenFull || full
	}
	req := &daemonv1.HelloRequest{Commands: statuses}
	if proto.Size(req) > 1<<20 {
		t.Fatalf("Hello is %d bytes", proto.Size(req))
	}
}

// Audit follow-up of TASK-0032, F07 (audit overlay): 1 000 final starts
// with legal 512-entry cpusets and no argv or tails stay within the
// command budget and the Hello cap; the cut is flagged, open commands and
// the latest update result per server stay.
func TestHelloFitsMessageLimitWithCpusets(t *testing.T) {
	var cpus []uint32
	for i := range 512 {
		cpus = append(cpus, uint32(i))
	}
	open := &store.Command{ID: ids.New(ids.Command), Action: "start", Phase: "accepted"}
	update := &store.Command{ID: ids.New(ids.Command), ServerID: ids.New(ids.Server), Action: "update", Phase: "done", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED}
	cmds := []*store.Command{open}
	for range 998 {
		out := &daemonv1.StartOutcome{Cpuset: cpus, Applied: &daemonv1.AppliedResources{Cpuset: cpus}}
		b, _ := proto.Marshal(out)
		cmds = append(cmds, &store.Command{ID: ids.New(ids.Command), Action: "start", Phase: "done", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, StartOutcome: b})
	}
	cmds = append(cmds, update)
	statuses, truncation := boundedStatuses(cmds)
	h := &daemonv1.HelloRequest{Commands: statuses}
	if n := proto.Size(h); n > HelloCommandBytes || n > 1<<20 {
		t.Fatalf("bounded Hello commands are %d bytes", n)
	}
	if !truncation.GetCommandEntries() {
		t.Fatal("the cut is not flagged")
	}
	found := map[string]bool{}
	for _, st := range statuses {
		found[st.GetCommandId()] = true
	}
	if !found[open.ID] || !found[update.ID] {
		t.Fatal("an open command or the latest update result was dropped")
	}
}
