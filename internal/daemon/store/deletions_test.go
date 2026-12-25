package store

import (
	"context"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0005 D47 (6): store_cleared removes every local row of the server
// except the deletion record, the revocation watermark and the journal, and
// touches no other server.
func TestClearServerKeepsRecordWatermarkAndJournal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	id, other := ids.New(ids.Server), ids.New(ids.Server)
	cmd := &Command{ID: ids.New(ids.Command), ServerID: id, Action: "delete", Phase: "accepted", ReceivedAt: time.Now(), ExecutionDeadline: time.Now().Add(time.Hour)}
	for _, sid := range []string{id, other} {
		if err = s.Commit(ctx, &Server{ID: sid, Spec: []byte{1}, State: daemonv1.ServerState_SERVER_STATE_OFFLINE, Ports: []Binding{{HostIP: "0.0.0.0", HostPort: 25565, ContainerPort: 25565, Primary: true}}}, nil, nil); err != nil {
			t.Fatal(err)
		}
		if err = s.SetRunningPlan(ctx, sid, &RunningPlan{ContainerID: "c"}); err != nil {
			t.Fatal(err)
		}
		if err = s.SetLayout(ctx, sid, LayoutDone, ""); err != nil {
			t.Fatal(err)
		}
		if err = s.SetMigration(ctx, sid, &Migration{Phase: "copying"}); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.Commit(ctx, nil, []*Command{cmd}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ApplyRevocations(ctx, []RevocationEntry{{Seq: 1, ServerID: id, GrantGeneration: 3}}, 1, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = s.SetDeletion(ctx, &Deletion{ServerID: id, Phase: "quota_released", ContentsDone: true, Attempts: 1}); err != nil {
		t.Fatal(err)
	}
	if err = s.ClearServer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.ServerRows(ctx, id); err != nil || rows {
		t.Fatal("rows of the deleted server left", err)
	}
	if rows, err := s.ServerRows(ctx, other); err != nil || !rows {
		t.Fatal("rows of another server removed", err)
	}
	if rec, err := s.Deletion(ctx, id); err != nil || rec == nil || !rec.ContentsDone {
		t.Fatal("deletion record", rec, err)
	}
	if c, err := s.Command(ctx, cmd.ID); err != nil || c == nil {
		t.Fatal("journal row", c, err)
	}
	w, err := s.Watermark(ctx)
	if err != nil || w.Servers[id] != 3 {
		t.Fatal("revocation watermark", w, err)
	}
	servers, _ := s.Servers(ctx)
	if len(servers) != 1 || servers[0].ID != other || len(servers[0].Ports) != 1 {
		t.Fatal("servers", servers)
	}
}
