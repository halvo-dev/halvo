package server

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The installations of 1,000 servers fit into Hello, with a log each, and newer
// results of other commands do not push them out.
//
// Task: TASK-0720 AC-03
func TestInstallationsOfManyServersInHello(t *testing.T) {
	now, exit := time.Now(), int32(0)
	var commands []*store.Command
	for range 200 {
		commands = append(commands, &store.Command{ID: ids.New(ids.Command), ServerID: ids.New(ids.Server), Action: "stop", Phase: "done", CompletedAt: now, ExecutionDeadline: now})
	}
	installs := map[string]bool{}
	for i := range HelloCommandLimit {
		c := &store.Command{ID: ids.New(ids.Command), ServerID: ids.New(ids.Server), Action: "install", Phase: "done", CompletedAt: now.Add(-time.Duration(i+61) * time.Minute), ExecutionDeadline: now,
			Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, Install: &store.InstallOutcome{ExitCode: &exit, LogTail: []string{strings.Repeat("x", 1000)}}}
		installs[c.ID] = true
		commands = append(commands, c)
	}
	statuses, truncation := boundedStatuses(commands)
	hello := &daemonv1.HelloRequest{Commands: statuses, Truncation: truncation}
	if len(statuses) != HelloCommandLimit || !truncation.GetCommandEntries() || proto.Size(hello) > HelloCommandBytes+1024 {
		t.Fatalf("%d entries with %d bytes, %v", len(statuses), proto.Size(hello), truncation)
	}
	tails := 0
	for _, s := range statuses {
		if !installs[s.GetCommandId()] || s.GetResult().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal("not an installation that succeeded", s)
		}
		for _, line := range s.GetResult().GetInstall().GetLogTail() {
			tails += len(line)
		}
	}
	if tails == 0 || tails > HelloTailBytes {
		t.Fatalf("%d bytes of logs", tails)
	}
}
