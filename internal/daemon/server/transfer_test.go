package server

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// fakeTransfers is the transfer service seen by the actor: journals in the
// real store, every effect recorded.
type fakeTransfers struct {
	mu       sync.Mutex
	s        *store.Store
	calls    []string
	claimErr error
	claiming func()     // runs while the claim is not journaled yet
	canceled func()     // runs once a cancel is answered, before its cleanup
	stream   chan error // AwaitStream returns its value
	outState daemonv1.ServerState
}

func (f *fakeTransfers) record(c string) { f.mu.Lock(); f.calls = append(f.calls, c); f.mu.Unlock() }
func (f *fakeTransfers) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeTransfers) Claim(ctx context.Context, c *store.Command, p *daemonv1.PrepareTransferIn) error {
	f.record("claim")
	if f.claiming != nil {
		f.claiming()
	}
	if f.claimErr != nil {
		return f.claimErr
	}
	spec, _ := proto.Marshal(p.GetServerSpec())
	return f.s.SaveTransfer(ctx, &store.TransferJournal{TransferID: p.GetTransferId(), ServerID: p.GetServerSpec().GetServerId(), Side: store.TransferTarget, Attempt: p.GetAttempt(), Phase: store.TransferClaimed, CommandID: c.ID, Spec: spec}, nil)
}
func (f *fakeTransfers) AwaitStream(ctx context.Context, id, transferID string, attempt uint32) (*daemonv1.PrepareTransferInOutcome, error) {
	select {
	case err := <-f.stream:
		if err != nil {
			return nil, err
		}
		j, _ := f.s.Transfer(ctx, id)
		j.Phase = store.TransferVerified
		_ = f.s.SaveTransfer(ctx, j, nil)
		return &daemonv1.PrepareTransferInOutcome{Attempt: attempt, PhaseReached: daemonv1.TransferPhase_TRANSFER_PHASE_VERIFIED, Bytes: 42}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (f *fakeTransfers) Commit(ctx context.Context, c *daemonv1.CommitTransferIn) (*daemonv1.CommitTransferInOutcome, []byte, error) {
	f.record("commit")
	j, err := f.s.Transfer(ctx, c.GetServerId())
	if err != nil || j == nil {
		return nil, nil, runtime.Failure("not_found")
	}
	j.Phase, j.Published = store.TransferPublished, true
	return &daemonv1.CommitTransferInOutcome{Attempt: c.GetAttempt(), Bytes: 42}, j.Spec, f.s.SaveTransfer(ctx, j, nil)
}
func (f *fakeTransfers) Registered(ctx context.Context, id, transferID string) error {
	f.record("registered")
	j, _ := f.s.Transfer(ctx, id)
	j.Registered = true
	return f.s.SaveTransfer(ctx, j, nil)
}
func (f *fakeTransfers) Out(ctx context.Context, c *store.Command, t *daemonv1.TransferOut, _ int64) (*daemonv1.TransferOutOutcome, error) {
	f.record("out")
	if servers, err := f.s.Servers(ctx); err == nil && len(servers) == 1 {
		f.outState = servers[0].State
	}
	if err := f.s.SaveTransfer(ctx, &store.TransferJournal{TransferID: t.GetTransferId(), ServerID: t.GetServerId(), Side: store.TransferSource, Attempt: t.GetAttempt(), Phase: store.TransferFenced, CommandID: c.ID}, nil); err != nil {
		return nil, err
	}
	return &daemonv1.TransferOutOutcome{Attempt: t.GetAttempt(), DataBytes: 42}, nil
}
func (f *fakeTransfers) CancelSource(ctx context.Context, id, transferID string) (*daemonv1.CancelTransferOutcome, error) {
	f.record("cancel-source")
	return &daemonv1.CancelTransferOutcome{FenceReleased: true}, f.s.ClearTransfer(ctx, id, transferID)
}
func (f *fakeTransfers) CancelState(ctx context.Context, id, transferID string) (daemonv1.CancelTransferState, *store.TransferJournal, error) {
	j, err := f.s.Transfer(ctx, id)
	switch {
	case err != nil:
		return 0, nil, err
	case j == nil || j.TransferID != transferID:
		return daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNKNOWN, j, nil
	case j.Side == store.TransferSource:
		return daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNSPECIFIED, j, nil
	case j.Published:
		return daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED, j, nil
	}
	return daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING, j, nil
}
func (f *fakeTransfers) Tombstone(ctx context.Context, transferID, serverID string) error {
	if f.canceled != nil {
		f.canceled()
	}
	return f.s.AddTransferTombstone(ctx, transferID, serverID, time.Now())
}
func (f *fakeTransfers) Canceled(ctx context.Context, transferID string) bool {
	ok, err := f.s.TransferTombstoned(ctx, transferID)
	return err != nil || ok
}
func (f *fakeTransfers) MarkReverted(context.Context, string, string) error {
	f.record("reverted")
	return nil
}
func (f *fakeTransfers) DeleteServer(ctx context.Context, id string) error {
	f.record("delete-server")
	return f.s.ClearTransferForDelete(ctx, id)
}
func (f *fakeTransfers) Journal(ctx context.Context, id string) (*store.TransferJournal, error) {
	return f.s.Transfer(ctx, id)
}
func (f *fakeTransfers) Reports() []*daemonv1.ConnectRequest { return nil }

func transferHarness(t *testing.T) (*deleteHarness, *fakeTransfers) {
	t.Helper()
	d := newDeleteHarness(t, true)
	d.m.Close()
	f := &fakeTransfers{s: d.s, stream: make(chan error, 1)}
	d.o.Transfers = f
	m, err := New(context.Background(), d.o)
	if err != nil {
		t.Fatal(err)
	}
	d.m = m
	return d, f
}

func transferCommand(msg any) *daemonv1.Command {
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour))}
	switch v := msg.(type) {
	case *daemonv1.PrepareTransferIn:
		c.Action = &daemonv1.Command_PrepareTransferIn{PrepareTransferIn: v}
	case *daemonv1.TransferOut:
		c.Action = &daemonv1.Command_TransferOut{TransferOut: v}
	case *daemonv1.CommitTransferIn:
		c.Action = &daemonv1.Command_CommitTransferIn{CommitTransferIn: v}
	case *daemonv1.CancelTransfer:
		c.Action = &daemonv1.Command_CancelTransfer{CancelTransfer: v}
	}
	return c
}

func prepareFor(spec *daemonv1.ServerSpec, transferID string) *daemonv1.PrepareTransferIn {
	return &daemonv1.PrepareTransferIn{TransferId: transferID, Attempt: 1, ServerSpec: spec, ExpectedBytes: 10, SourceNodeId: ids.New(ids.Node), TokenJti: "jti"}
}

// D3: CommandAccepted only after the claim; the command stays open until
// the stream is verified, then succeeds with the outcome; the commit
// registers the server, which Hello then observes.
func TestTransferTargetClaimVerifyCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		defer d.close()
		spec := testSpec()
		trf := ids.New(ids.Transfer)
		c := transferCommand(prepareFor(spec, trf))
		reply, err := d.m.Submit(context.Background(), c)
		if err != nil || reply.GetCommandAccepted() == nil {
			t.Fatalf("claim reply %v %v", reply, err)
		}
		if got := f.list(); len(got) != 1 || got[0] != "claim" {
			t.Fatal(got)
		}
		synctest.Wait()
		if r := d.result(t, c); r.Phase == "done" {
			t.Fatal("claim finished before the stream")
		}
		hello, err := d.m.HelloSnapshot(context.Background())
		if err != nil || len(hello.GetServers()) != 0 {
			t.Fatal("an unregistered claim is observed", hello.GetServers(), err)
		}
		f.stream <- nil
		synctest.Wait()
		r := d.result(t, c)
		want(t, r, "done", "")
		if r.Result().GetPrepareTransferIn().GetBytes() != 42 {
			t.Fatal(r.Result())
		}
		commit := transferCommand(&daemonv1.CommitTransferIn{TransferId: trf, Attempt: 1, ServerId: spec.GetServerId()})
		d.submit(t, commit)
		synctest.Wait()
		cr := d.result(t, commit)
		want(t, cr, "done", "")
		if cr.Result().GetCommitTransferIn().GetBytes() != 42 {
			t.Fatal(cr.Result())
		}
		servers, err := d.s.Servers(context.Background())
		if err != nil || len(servers) != 1 || !servers[0].VolumeReady || !servers[0].DataDir || servers[0].State != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatal("server not registered", servers, err)
		}
		hello, _ = d.m.HelloSnapshot(context.Background())
		if len(hello.GetServers()) != 1 || hello.GetServers()[0].GetServerId() != spec.GetServerId() {
			t.Fatal(hello.GetServers())
		}
		if j, _ := d.s.Transfer(context.Background(), spec.GetServerId()); j == nil || !j.Registered {
			t.Fatal("registration not recorded", j)
		}
		// The registered server runs normally on the target.
		want(t, d.do(t, "start", 1), "done", "")
	})
}

// T-X01, D35(4): a live registry entry refuses the claim with a failed
// result (no CommandAccepted, nothing claimed); a deletion that is not done
// is stale data; a done tombstone allows a transfer back.
func TestTransferTargetClaimRefusals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		defer d.close()
		d.send(t, "create")
		_, err := d.m.Submit(context.Background(), transferCommand(prepareFor(d.spec, ids.New(ids.Transfer))))
		if runtime.Code(err) != "transfer_target_conflict" || len(f.list()) != 0 {
			t.Fatal(err, f.list())
		}
		other := testSpec()
		must(t, d.s.SetDeletion(context.Background(), &store.Deletion{ServerID: other.GetServerId(), Phase: PhaseDataRemoved}))
		if _, err = d.m.Submit(context.Background(), transferCommand(prepareFor(other, ids.New(ids.Transfer)))); runtime.Code(err) != "transfer_target_stale_data" {
			t.Fatal(err)
		}
		back := testSpec()
		must(t, d.s.SetDeletion(context.Background(), &store.Deletion{ServerID: back.GetServerId(), Phase: PhaseDone}))
		reply, err := d.m.Submit(context.Background(), transferCommand(prepareFor(back, ids.New(ids.Transfer))))
		if err != nil || reply.GetCommandAccepted() == nil {
			t.Fatal(reply, err)
		}
		if rec, _ := d.s.Deletion(context.Background(), back.GetServerId()); rec != nil {
			t.Fatal("tombstone kept")
		}
		synctest.Wait()
	})
}

// D3: another command wakes the reports while a claim runs. The panel stops
// the source once the claim is accepted, so neither the reports nor Hello
// name the command before the claim is journaled.
func TestTransferClaimIsNotReportedBeforeItEnds(t *testing.T) {
	for name, claimErr := range map[string]error{"claimed": nil, "refused": runtime.Failure("transfer_target_insufficient")} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, f := transferHarness(t)
				defer d.close()
				f.claimErr = claimErr
				c := transferCommand(prepareFor(testSpec(), ids.New(ids.Transfer)))
				accepted := func() (reported, listed bool) {
					reports, err := d.m.Reports(context.Background())
					must(t, err)
					hello, err := d.m.HelloSnapshot(context.Background())
					must(t, err)
					return slices.ContainsFunc(reports, func(r *daemonv1.ConnectRequest) bool {
							return r.GetCommandAccepted().GetCommandId() == c.GetCommandId()
						}), slices.ContainsFunc(hello.GetCommands(), func(s *daemonv1.CommandStatus) bool {
							return s.GetOpen() && s.GetCommandId() == c.GetCommandId()
						})
				}
				f.claiming = func() {
					if reported, listed := accepted(); reported || listed {
						t.Errorf("accepted before the claim: reported %t, in Hello %t", reported, listed)
					}
				}
				if _, err := d.m.Submit(context.Background(), c); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if reported, listed := accepted(); reported != (claimErr == nil) || listed != (claimErr == nil) {
					t.Errorf("after the claim: reported %t, in Hello %t", reported, listed)
				}
				if claimErr == nil {
					f.stream <- nil
					synctest.Wait()
				}
			})
		})
	}
}

// A failed claim answers a failed result, never CommandAccepted.
func TestTransferTargetClaimFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		defer d.close()
		f.claimErr = runtime.Failure("transfer_target_insufficient")
		reply, err := d.m.Submit(context.Background(), transferCommand(prepareFor(testSpec(), ids.New(ids.Transfer))))
		if err != nil || reply.GetCommandResult().GetErrorCode() != "transfer_target_insufficient" || reply.GetCommandAccepted() != nil {
			t.Fatal(reply, err)
		}
	})
}

// D4, D29, D35(5): TransferOut stops a running server before the stream;
// afterwards every command but stop, kill and delete is server_transferring;
// DeleteServer (the source cleanup) releases the fence through the service.
func TestTransferSourceStopFenceAndCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		defer d.close()
		d.running(t)
		trf := ids.New(ids.Transfer)
		out := transferCommand(&daemonv1.TransferOut{TransferId: trf, Attempt: 1, ServerId: d.spec.GetServerId(), TargetNodeId: ids.New(ids.Node), TargetUrl: "https://target:8443", TargetSpkiSha256: make([]byte, 32), Token: "t"})
		d.submit(t, out)
		settle()
		want(t, d.result(t, out), "done", "")
		if f.outState != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatal("streamed while", f.outState)
		}
		if _, err := d.m.Submit(context.Background(), lifecycleCommand(d.spec.GetServerId(), "start", 1)); runtime.Code(err) != "server_transferring" {
			t.Fatal(err)
		}
		if d.result(t, out).Result().GetTransferOut().GetDataBytes() != 42 {
			t.Fatal(d.result(t, out).Result())
		}
		want(t, d.deleteNow(t, d.spec.GetServerId()), "done", "")
		calls := f.list()
		if calls[len(calls)-1] != "delete-server" {
			t.Fatal(calls)
		}
	})
}

// D9: a source cancel releases the fence; the server stays stopped and
// accepts commands again.
func TestTransferSourceCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		defer d.close()
		d.send(t, "create")
		trf := ids.New(ids.Transfer)
		d.submit(t, transferCommand(&daemonv1.TransferOut{TransferId: trf, Attempt: 1, ServerId: d.spec.GetServerId(), TargetNodeId: ids.New(ids.Node), TargetUrl: "https://target:8443", TargetSpkiSha256: make([]byte, 32), Token: "t"}))
		settle()
		cancel := transferCommand(&daemonv1.CancelTransfer{TransferId: trf, ServerId: d.spec.GetServerId()})
		d.submit(t, cancel)
		synctest.Wait()
		r := d.result(t, cancel)
		want(t, r, "done", "")
		if !r.Result().GetCancelTransfer().GetFenceReleased() {
			t.Fatal(r.Result())
		}
		if d.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatal("server started by the cancel")
		}
		want(t, d.do(t, "start", 1), "done", "")
		_ = f
	})
}

// D37: a cancel that waits behind a claim which fails late still runs its
// cleanup and reports it. The failed claim leaves a server this node does not
// know, and such a server's actor may end once nobody waits for it: not while
// it works on the cancel.
func TestTransferCancelAfterALateClaimFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		defer d.close()
		spec, trf, ctx := testSpec(), ids.New(ids.Transfer), context.Background()
		release, answered := make(chan struct{}), make(chan struct{})
		f.claimErr = context.DeadlineExceeded
		f.claiming = func() {
			must(t, d.s.SaveTransfer(ctx, &store.TransferJournal{TransferID: trf, ServerID: spec.GetServerId(), Side: store.TransferTarget, Attempt: 1, Phase: store.TransferFailed}, nil))
			<-release
		}
		f.canceled = func() { <-answered }
		if _, err := d.m.Submit(ctx, transferCommand(prepareFor(spec, trf))); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("the claim answered in time", err)
		}
		cancel := transferCommand(&daemonv1.CancelTransfer{TransferId: trf, ServerId: spec.GetServerId()})
		go func() {
			defer close(answered)
			if reply, err := d.m.Submit(ctx, cancel); err != nil || reply.GetCommandAccepted() == nil {
				t.Errorf("cancel reply %v %v", reply, err)
			}
		}()
		synctest.Wait() // the cancel waits in the mailbox
		close(release)
		synctest.Sleep(time.Minute)
		want(t, d.result(t, cancel), "done", "")
		if got := f.list(); !slices.Contains(got, "delete-server") {
			t.Fatal("no cleanup", got)
		}
	})
}

// D37: a target cancel purges staging (or a published tree) through the
// deletion protocol and confirms only then with the state it found; an
// unknown transfer succeeds with UNKNOWN.
func TestTransferTargetCancel(t *testing.T) {
	for _, published := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			d, f := transferHarness(t)
			defer d.close()
			spec := testSpec()
			trf := ids.New(ids.Transfer)
			prep := transferCommand(prepareFor(spec, trf))
			d.submit(t, prep)
			if published {
				f.stream <- nil
				synctest.Wait()
				d.submit(t, transferCommand(&daemonv1.CommitTransferIn{TransferId: trf, Attempt: 1, ServerId: spec.GetServerId()}))
				synctest.Wait()
			}
			unknown := transferCommand(&daemonv1.CancelTransfer{TransferId: ids.New(ids.Transfer), ServerId: ids.New(ids.Server)})
			d.submit(t, unknown)
			if got := d.result(t, unknown).Result().GetCancelTransfer().GetState(); got != daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNKNOWN {
				t.Fatal(got)
			}
			cancel := transferCommand(&daemonv1.CancelTransfer{TransferId: trf, ServerId: spec.GetServerId()})
			d.submit(t, cancel)
			settle()
			r := d.result(t, cancel)
			want(t, r, "done", "")
			wantState := daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING
			if published {
				wantState = daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED
			}
			if r.Result().GetCancelTransfer().GetState() != wantState {
				t.Fatal(r.Result())
			}
			if !published {
				want(t, d.result(t, prep), "done", "server_deleting")
			}
			if rec, _ := d.s.Deletion(context.Background(), spec.GetServerId()); rec == nil || rec.Phase != PhaseDone {
				t.Fatal("not purged", rec)
			}
			if servers, _ := d.s.Servers(context.Background()); len(servers) != 0 {
				t.Fatal("server still registered", servers)
			}
			calls := f.list()
			if calls[len(calls)-1] != "delete-server" || d.f.count("deprovision") != 1 {
				t.Fatal(calls, d.f.list())
			}
			marked := slices.Contains(calls, "reverted")
			if marked != published {
				t.Fatal("revert marking", published, calls)
			}
		})
	}
}

// D10: after a restart an open claim never pulls a spec from the panel (the
// server is not this node's yet); its wait settles from the journal.
func TestTransferTargetResumeWithoutSpec(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		spec := testSpec()
		prep := transferCommand(prepareFor(spec, ids.New(ids.Transfer)))
		d.submit(t, prep)
		d.m.Close()
		d.o.GetSpec = func(context.Context, string) (*daemonv1.ServerSpec, error) {
			return nil, errors.New("the panel refuses a server of another node")
		}
		f.stream <- runtime.Failure("transfer_target_unavailable")
		d.reopen(t)
		defer d.close()
		want(t, d.result(t, prep), "done", "transfer_target_unavailable")
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// D37: a reverted transfer's published server is deleted when the target
// reconnects (the panel's deletion record sends DeleteServer): the delete
// protocol purges it and releases the transfer journal.
func TestTransferRevertedTargetDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		defer d.close()
		spec := testSpec()
		trf := ids.New(ids.Transfer)
		d.submit(t, transferCommand(prepareFor(spec, trf)))
		f.stream <- nil
		synctest.Wait()
		d.submit(t, transferCommand(&daemonv1.CommitTransferIn{TransferId: trf, Attempt: 1, ServerId: spec.GetServerId()}))
		synctest.Wait()
		want(t, d.deleteNow(t, spec.GetServerId()), "done", "")
		if servers, _ := d.s.Servers(context.Background()); len(servers) != 0 {
			t.Fatal("server kept", servers)
		}
		if j, _ := d.s.Transfer(context.Background(), spec.GetServerId()); j != nil {
			t.Fatal("journal kept", j)
		}
		if d.f.count("deprovision") != 1 {
			t.Fatal(d.f.list())
		}
	})
}

// D10: a source attempt that a crash interrupted fails at start; the fence
// (the journal) stays until a cancel or DeleteServer.
func TestTransferSourceResumeFailsAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		d.send(t, "create")
		trf := ids.New(ids.Transfer)
		out := transferCommand(&daemonv1.TransferOut{TransferId: trf, Attempt: 1, ServerId: d.spec.GetServerId(), TargetNodeId: ids.New(ids.Node), TargetUrl: "https://target:8443", TargetSpkiSha256: make([]byte, 32), Token: "t"})
		c := &store.Command{ID: out.GetCommandId(), ServerID: d.spec.GetServerId(), Action: actionTransferOut, Phase: "accepted", ReceivedAt: time.Now(), ExecutionDeadline: time.Now().Add(time.Hour), TransferID: trf, TransferAttempt: 1}
		must(t, d.s.Commit(context.Background(), nil, []*store.Command{c}, nil))
		must(t, f.s.SaveTransfer(context.Background(), &store.TransferJournal{TransferID: trf, ServerID: d.spec.GetServerId(), Side: store.TransferSource, Attempt: 1, Phase: store.TransferFenced, CommandID: c.ID}, nil))
		d.m.Close()
		d.reopen(t)
		defer d.close()
		want(t, d.result(t, out), "done", "transfer_target_unavailable")
		if _, err := d.m.Submit(context.Background(), lifecycleCommand(d.spec.GetServerId(), "start", 1)); runtime.Code(err) != "server_transferring" {
			t.Fatal(err)
		}
	})
}

// M1 (review): from the acceptance of TransferOut on, before the stop has
// finished and the fence is journaled, start, restart, install and backup
// are server_transferring; stop and kill are not.
func TestTransferOutFencesBeforeTheStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		defer d.close()
		d.running(t)
		d.slowStop(t)
		trf := ids.New(ids.Transfer)
		d.submit(t, transferCommand(&daemonv1.TransferOut{TransferId: trf, Attempt: 1, ServerId: d.spec.GetServerId(), TargetNodeId: ids.New(ids.Node), TargetUrl: "https://target:8443", TargetSpkiSha256: make([]byte, 32), Token: "t"}))
		if calls := f.list(); len(calls) != 0 {
			t.Fatal("streamed before the stop", calls)
		}
		for _, action := range []string{"start", "restart", "install"} {
			if _, err := d.m.Submit(context.Background(), lifecycleCommand(d.spec.GetServerId(), action, 1)); runtime.Code(err) != "server_transferring" {
				t.Fatal(action, err)
			}
		}
		if _, err := d.m.Submit(context.Background(), lifecycleCommand(d.spec.GetServerId(), "kill", 0)); err != nil {
			t.Fatal("kill refused", err)
		}
		settle()
	})
}

// L6 (review): a failed claim keeps the deletion tombstone.
func TestTransferFailedClaimKeepsTombstone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		defer d.close()
		back := testSpec()
		must(t, d.s.SetDeletion(context.Background(), &store.Deletion{ServerID: back.GetServerId(), Phase: PhaseDone}))
		f.claimErr = runtime.Failure("transfer_target_insufficient")
		reply, err := d.m.Submit(context.Background(), transferCommand(prepareFor(back, ids.New(ids.Transfer))))
		if err != nil || reply.GetCommandResult().GetErrorCode() != "transfer_target_insufficient" {
			t.Fatal(reply, err)
		}
		if rec, _ := d.s.Deletion(context.Background(), back.GetServerId()); rec == nil || rec.Phase != PhaseDone {
			t.Fatal("tombstone lost", rec)
		}
	})
}

// L7 (review): a retried CommitTransferIn of a registered, running server
// answers its outcome and leaves the record alone.
func TestTransferRetriedCommitKeepsTheRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		defer d.close()
		spec := proto.Clone(d.spec).(*daemonv1.ServerSpec)
		trf := ids.New(ids.Transfer)
		d.submit(t, transferCommand(prepareFor(spec, trf)))
		f.stream <- nil
		synctest.Wait()
		d.submit(t, transferCommand(&daemonv1.CommitTransferIn{TransferId: trf, Attempt: 1, ServerId: spec.GetServerId()}))
		synctest.Wait()
		want(t, d.do(t, "start", 1), "done", "")
		before, _ := d.s.Servers(context.Background())
		again := transferCommand(&daemonv1.CommitTransferIn{TransferId: trf, Attempt: 1, ServerId: spec.GetServerId()})
		d.submit(t, again)
		synctest.Wait()
		want(t, d.result(t, again), "done", "")
		after, _ := d.s.Servers(context.Background())
		if len(after) != 1 || after[0].ContainerID != before[0].ContainerID || after[0].State != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatal("record replaced", before[0], after[0])
		}
		registered := 0
		for _, c := range f.list() {
			if c == "registered" {
				registered++
			}
		}
		if registered != 1 {
			t.Fatal("registered", registered)
		}
	})
}

// TASK-0105 H1 follow-up: a CancelTransfer for a transfer the source holds
// no journal for leaves a tombstone; a later, stale TransferOut of it is
// refused before any stop or fence, and the server keeps running.
func TestTransferCancelWithoutJournalRefusesLateTransferOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, f := transferHarness(t)
		defer d.close()
		d.running(t)
		trf := ids.New(ids.Transfer)
		cancel := transferCommand(&daemonv1.CancelTransfer{TransferId: trf, ServerId: d.spec.GetServerId()})
		d.submit(t, cancel)
		synctest.Wait()
		r := d.result(t, cancel)
		want(t, r, "done", "")
		if r.Result().GetCancelTransfer().GetState() != daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNKNOWN {
			t.Fatal(r.Result())
		}
		out := transferCommand(&daemonv1.TransferOut{TransferId: trf, Attempt: 1, ServerId: d.spec.GetServerId(), TargetNodeId: ids.New(ids.Node), TargetUrl: "https://target:8443", TargetSpkiSha256: make([]byte, 32), Token: "t"})
		if _, err := d.m.Submit(context.Background(), out); runtime.Code(err) != "conflict" {
			t.Fatal("stale TransferOut:", err)
		}
		settle()
		if s := d.state(t); s != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatal("server stopped by a stale TransferOut", s)
		}
		if slices.Contains(f.list(), "out") {
			t.Fatal("the stale TransferOut streamed")
		}
		if j, _ := d.s.Transfer(context.Background(), d.spec.GetServerId()); j != nil {
			t.Fatal("fenced", j)
		}
		// Another transfer of the same server is not affected.
		want(t, d.do(t, "stop", 0), "done", "")
	})
}
