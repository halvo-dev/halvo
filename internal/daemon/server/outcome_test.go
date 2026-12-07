package server

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

// AC-21: hidden values (one-byte and overlapping) are redacted in
// effective_argv; truncation at 16 KiB; Hello with 1 000 commands keeps the
// start outcomes ≤ 64 KiB (SPEC-0005 D60) by emptying the oldest finished ones first, and
// no open command or final outcome is missing.
// AC: SPEC-0004 AC-21
func TestStartOutcomeBounds(t *testing.T) {
	argv, truncated := resources.EffectiveArgv([]string{"java", "-Dtoken=abcabc", "x", "-Dk=ab"}, []string{"x", "abc", "abcab"})
	if truncated || argv[1] != "-Dtoken=[redacted]c" || argv[2] != "[redacted]" || argv[3] != "-Dk=ab" {
		t.Fatal(argv)
	}
	long := make([]string, 200)
	for i := range long {
		long[i] = strings.Repeat("a", 100)
	}
	if argv, truncated = resources.EffectiveArgv(long, nil); !truncated || len(argv) > resources.MaxOutcomeArgv {
		t.Fatal(len(argv), truncated)
	}
	if argv, truncated = resources.EffectiveArgv([]string{strings.Repeat("b", 17<<10)}, nil); !truncated || len(argv) != 0 {
		t.Fatal("16 KiB bound")
	}
	var commands []*store.Command
	for i := range 1000 {
		c := &store.Command{ID: "cmd_" + strconv.Itoa(i), ServerID: "srv_x", Action: "start", Phase: "done", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, CompletedAt: time.Unix(int64(2000-i), 0)}
		out := &daemonv1.StartOutcome{EffectiveArgv: []string{strings.Repeat("z", 1000)}}
		c.StartOutcome, _ = proto.Marshal(out)
		if i < 3 {
			c.Phase, c.Outcome, c.StartOutcome = "applying_start", 0, nil
		}
		commands = append(commands, c)
	}
	statuses, truncation := boundedStatuses(commands)
	if !truncation.GetStartOutcomeArgv() || truncation.GetCommandEntries() {
		t.Fatal("truncation flags", truncation)
	}
	total, open, final := 0, 0, 0
	for i, st := range statuses {
		total += startBytes(st)
		if st.GetOpen() {
			open++
		} else if st.GetResult() != nil {
			final++
		}
		if i > 0 && startBytes(statuses[i-1]) == 0 && startBytes(st) > 0 && !st.GetOpen() && !statuses[i-1].GetOpen() {
			t.Fatal("a newer outcome was emptied before an older one")
		}
	}
	if total > resources.MaxHelloOutcomes || open != 3 || final != 997 || len(statuses) != 1000 {
		t.Fatal(total, open, final, len(statuses))
	}
	if !statuses[len(statuses)-1].GetResult().GetStart().GetArgvTruncated() {
		t.Fatal("the oldest outcome was not truncated")
	}
}

// AC-20: 100 servers fit in 64 KiB.
// AC: SPEC-0004 AC-20
func TestReportBound(t *testing.T) {
	m := &Manager{}
	mo := m.NewMonitor()
	now := time.Now()
	for i := range 120 {
		id := "c" + strconv.Itoa(i)
		mo.samples[id] = []sample{{at: now.Add(-30 * time.Second)}, {at: now, memory: 1 << 30, limit: 2 << 30}}
		mo.server[id] = "srv_" + strings.Repeat(strconv.Itoa(i%10), 26)
	}
	mo.Now = func() time.Time { return now }
	r := mo.Report(context.Background(), nil, nil)
	if len(r.GetServers()) != MaxReported || proto.Size(r) > 64<<10 {
		t.Fatal(len(r.GetServers()), proto.Size(r))
	}
}
