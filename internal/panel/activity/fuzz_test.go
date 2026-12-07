package activity_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// The panel of the current fuzz run: a node with one server and a cursor
// at last_seq 10 of epoch 3, and another node's server.
var fuzzW *ingestWorld

const (
	fuzzEpoch   = 3
	fuzzLastSeq = 10
)

func batchSeeds(srv, foreign, user string) []*daemonv1.ActivityBatch {
	at := timestamppb.New(paneltest.Epoch)
	console := func(server string) *daemonv1.ActivityEvent {
		e := paneltest.ConsoleActivity(server, user, paneltest.Epoch, 3)
		e.OccurredAt = at
		return e
	}
	b := func(epoch, first, pruned uint64, evs ...*daemonv1.ActivityEvent) *daemonv1.ActivityBatch {
		return paneltest.ActivityBatch(epoch, first, pruned, evs...).GetActivityBatch()
	}
	crash := &daemonv1.ActivityEvent{Event: "server:crashed", ServerId: srv, OccurredAt: at, Properties: []*daemonv1.ActivityProperty{
		{Key: "exit_code", Value: &daemonv1.ActivityProperty_I{I: 1}}, {Key: "exit_reason", Value: &daemonv1.ActivityProperty_S{S: "exited"}},
		{Key: "buffered_line_count", Value: &daemonv1.ActivityProperty_I{I: 0}}}}
	sftp := sftpEvent(srv, user, paneltest.Epoch, strings.Repeat("\"\\", 256))
	return []*daemonv1.ActivityBatch{
		b(fuzzEpoch, 11, 0, console(srv), console(foreign), crash, sftp),
		b(fuzzEpoch, 5, 0, console(srv), console(srv), console(srv), console(srv), console(srv), console(srv), console(srv)),
		b(fuzzEpoch, 20, 19, console(srv)),
		b(fuzzEpoch, 20, 10, console(srv)),
		b(fuzzEpoch-1, 11, 0, console(srv)),
		b(fuzzEpoch+1, 1, 0, console(srv)),
		b(fuzzEpoch, 11, 11, console(srv)),
		b(fuzzEpoch, 0, 0, console(srv)),
		b(0, 1, 0),
		{Epoch: fuzzEpoch, FirstSeq: 11, Events: []*daemonv1.ActivityEvent{{Seq: 12, Event: "server:power.start"}}},
		{Epoch: fuzzEpoch, FirstSeq: 11, Events: []*daemonv1.ActivityEvent{{Seq: 11, Event: "server:console.command", ServerId: srv,
			Properties: []*daemonv1.ActivityProperty{{Key: "length"}, {Key: "length", Value: &daemonv1.ActivityProperty_I{I: -1}}}}}},
	}
}

// FuzzActivityBatch is the AC-16 target for the panel ingest (D9, D37,
// D51, S-04, S-07): arbitrary bytes decoded as an ActivityBatch are applied
// to a node at last_seq 10 in a transaction that is rolled back; the ACK
// never passes an unproven gap, rejects are seqs of the batch, a refused
// batch changes nothing, another node's server never gets an event and
// nothing is a stream error.
// AC: SPEC-0008 AC-16
func FuzzActivityBatch(f *testing.F) {
	fuzzW = newIngestWorld(f)
	f.Cleanup(func() { fuzzW = nil })
	wantAck(f, fuzzW.apply(paneltest.ActivityBatch(fuzzEpoch, 1, 0, fuzzW.console(fuzzLastSeq)...)), fuzzEpoch, fuzzLastSeq)
	for _, b := range batchSeeds(fuzzW.srv, fuzzW.foreign, fuzzW.owner.ID) {
		raw, err := proto.Marshal(b)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(raw)
	}
	f.Fuzz(checkActivityBatch)
}

var errRollback = errors.New("fuzz: roll back")

func checkActivityBatch(t *testing.T, data []byte) {
	var b daemonv1.ActivityBatch
	if err := proto.Unmarshal(data, &b); err != nil {
		return
	}
	valid := activity.ValidateBatch(&b)
	ctx := context.Background()
	w := fuzzW
	var out activity.Outcome
	var stored, foreign int
	err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		var err error
		if out, err = w.p.App.NodeLink.Activity.ApplyTx(ctx, tx, w.d.NodeID, &b); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE server_id = $1), count(*) FILTER (WHERE server_id = $2)
			FROM activity.events WHERE reported_by_node`, w.srv, w.foreign).Scan(&stored, &foreign); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("ApplyTx(%v) = %v", &b, err)
	}
	if foreign != 0 {
		t.Fatalf("an event of another node's server was stored (S-04): %v", &b)
	}
	ack := out.Ack
	if ack == nil {
		t.Fatal("no ack")
	}
	if valid != nil && out.Refused == nil {
		t.Fatalf("invalid batch %v applied", &b)
	}
	if out.Refused != nil {
		// Nothing applied; the ACK is the committed cursor.
		// A valid batch of a newer epoch resets the cursor to 0 first (D37).
		wantEpoch, wantSeq := uint64(fuzzEpoch), uint64(fuzzLastSeq)
		if valid == nil && b.GetEpoch() > fuzzEpoch {
			wantEpoch, wantSeq = b.GetEpoch(), 0
		}
		if stored != fuzzLastSeq || len(ack.GetRejectedSeqs()) != 0 || ack.GetSeq() != wantSeq || ack.GetEpoch() != wantEpoch {
			t.Fatalf("refused batch %v: ack %v, stored %d", &b, ack, stored)
		}
		return
	}
	n := uint64(len(b.GetEvents()))
	last := b.GetFirstSeq() + n - 1
	if b.GetEpoch() == fuzzEpoch {
		if b.GetFirstSeq() > fuzzLastSeq+1 && b.GetPrunedThrough() < b.GetFirstSeq()-1 {
			t.Fatalf("unproven gap accepted: %v", &b)
		}
		if ack.GetSeq() != max(last, fuzzLastSeq) {
			t.Fatalf("ack %v for %v", ack, &b)
		}
	} else if b.GetEpoch() < fuzzEpoch || ack.GetSeq() != last {
		t.Fatalf("epoch %d: ack %v", b.GetEpoch(), ack)
	}
	for _, s := range ack.GetRejectedSeqs() {
		if s < b.GetFirstSeq() || s > last || !slices.IsSorted(ack.GetRejectedSeqs()) {
			t.Fatalf("rejected seq %d outside %v", s, &b)
		}
	}
	if out.Applied+len(ack.GetRejectedSeqs())+out.Duplicates != len(b.GetEvents()) || stored != fuzzLastSeq+out.Applied {
		t.Fatalf("outcome %+v does not cover %d events (%d stored)", out, n, stored)
	}
}
