package link

import (
	"context"
	"errors"
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// panelState is what a dump of the panel holds of a node: the last event it has,
// and the revocation log with the versions.
type panelState struct {
	events   uint64
	revision uint64 // the revision of the node settings
	head     uint64
	log      map[uint64]*daemonv1.RevocationEntry
	users    map[string]uint64
	servers  map[string]uint64
}

func (s panelState) dump() panelState {
	s.log, s.users, s.servers = maps.Clone(s.log), maps.Clone(s.users), maps.Clone(s.servers)
	return s
}

// testPanel answers a node like the handlers of the panel do.
type testPanel struct {
	*linkHarness
	panelState
	authority *revocation.Authority
	server    string
	peer      *peer
	done      chan error
	stop      context.CancelFunc
	snapshots int
	got       []*daemonv1.ServerStateChanged
	// held are the revisions of the stored settings when those of a Hello come.
	held []uint64
}

// newTestPanel has a node with one server that is up, or without one.
func newTestPanel(t *testing.T, withServer bool) *testPanel {
	t.Helper()
	p := &testPanel{linkHarness: newLinkHarness(t), server: ids.New(ids.Server)}
	p.authority = withAuthority(t, p.linkHarness)
	p.panelState = panelState{revision: 7, log: map[uint64]*daemonv1.RevocationEntry{}, users: map[string]uint64{}, servers: map[string]uint64{p.server: 1}}
	observations := []*daemonv1.ServerObservation{}
	if withServer {
		p.addServer(t)
		observations = nil
	}
	p.client.Backend = testBackend{observations: observations}
	p.client.HelloSettings = func(ctx context.Context, s *daemonv1.NodeSettings) error {
		stored, err := p.store.NodeSettings(ctx)
		p.held = append(p.held, stored.GetSettingsRevision())
		return errors.Join(err, p.store.SetNodeSettings(ctx, s))
	}
	answer := p.hello
	p.hello = func(req *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
		res, err := answer(req)
		cursor := req.GetRevocationCursor()
		res.NodeSettings = &daemonv1.NodeSettings{SettingsRevision: p.revision}
		res.AckedEventSeq, res.RevocationHead, res.SnapshotRequired = p.events, p.head, cursor > p.head
		for seq := cursor + 1; seq <= p.head; seq++ {
			if p.log[seq] != nil {
				res.Revocations = append(res.Revocations, p.log[seq])
			}
		}
		return res, err
	}
	p.rpc = func(procedure string, _ proto.Message) (proto.Message, error) {
		if procedure != daemonv1connect.NodeLinkGetRevocationSnapshotProcedure {
			return nil, connect.NewError(connect.CodeUnimplemented, "x")
		}
		p.snapshots++
		res := &daemonv1.GetRevocationSnapshotResponse{Head: p.head}
		for id, version := range p.users {
			res.Users = append(res.Users, &daemonv1.UserVersion{UserId: id, AuthVersion: version})
		}
		for id, generation := range p.servers {
			res.Servers = append(res.Servers, &daemonv1.ServerVersion{ServerId: id, GrantGeneration: generation})
		}
		return res, nil
	}
	return p
}

func (p *testPanel) addServer(t *testing.T) {
	t.Helper()
	spec, err := proto.Marshal(&daemonv1.ServerSpec{ServerId: p.server, Generation: 7})
	if err != nil {
		t.Fatal(err)
	}
	if err = p.store.Commit(t.Context(), &store.Server{ID: p.server, Spec: spec, State: daemonv1.ServerState_SERVER_STATE_RUNNING}, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func (p *testPanel) connect(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	p.stop, p.done = cancel, make(chan error, 1)
	go func() { p.done <- p.client.session(ctx) }()
	select {
	case p.peer = <-p.peers:
	case err := <-p.done:
		t.Fatal(err)
	}
	p.receive(t)
}

func (p *testPanel) disconnect(t *testing.T) {
	t.Helper()
	p.stop()
	if err := <-p.done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// receive confirms the events of the node until it sends nothing more.
func (p *testPanel) receive(t *testing.T) {
	t.Helper()
	for {
		synctest.Wait()
		select {
		case m := <-p.peer.outgoing:
			if m.GetHeartbeat() != nil {
				p.peer.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_Heartbeat{Heartbeat: &daemonv1.Heartbeat{SentAt: timestamppb.Now()}}}
			}
			event := m.GetStateChanged()
			if event == nil {
				continue
			}
			if event.GetSeq() != p.events+1 {
				t.Fatalf("event %d after %d", event.GetSeq(), p.events)
			}
			p.events++
			p.got = append(p.got, event)
			p.peer.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_EventAck{EventAck: &daemonv1.EventAck{Epoch: 1, Seq: p.events}}}
		default:
			return
		}
	}
}

// minute lets four heartbeats pass.
func (p *testPanel) minute(t *testing.T) {
	t.Helper()
	for range 4 {
		synctest.Sleep(15 * time.Second)
		p.receive(t)
	}
}

// revoke gives the user the version, and pushes the entry if the node is there.
func (p *testPanel) revoke(t *testing.T, user string, version uint64, push bool) {
	t.Helper()
	p.head++
	p.users[user], p.log[p.head] = version, userRevocation(p.head, user, version)
	if push {
		p.peer.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_Command{Command: &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)),
			Action: &daemonv1.Command_RevokeSessions{RevokeSessions: &daemonv1.RevokeSessions{Revocation: p.log[p.head]}}}}}
		p.receive(t)
	}
}

func (p *testPanel) stale(t *testing.T) bool {
	t.Helper()
	servers, err := p.store.Servers(t.Context())
	if err != nil || len(servers) != 1 {
		t.Fatal(servers, err)
	}
	return p.store.SpecStale(servers[0])
}

func (p *testPanel) check(user string, version uint64) error {
	return p.authority.Check(revocation.Session{UserID: user, ServerID: p.server, AuthVersion: version, GrantGeneration: 1})
}

// Nothing happens on the node but what it takes from the panel. The panel is
// then restored from the dump before that, and its log has reached the cursor of
// the node again: entry 6 is another one than the node has. The node notices it
// all the same, takes the versions of the panel, and asks once for every spec.
//
// Task: TASK-0717 AC-01, AC-02
func TestQuietNodeNoticesARestoredPanel(t *testing.T) {
	u, v := ids.New(ids.User), ids.New(ids.User)
	for name, take := range map[string]func(*testing.T, *testPanel){
		"a revocation": func(t *testing.T, p *testPanel) { p.revoke(t, u, 6, true) },
		"a revocation while it was away": func(t *testing.T, p *testPanel) {
			p.disconnect(t)
			p.revoke(t, u, 6, false)
			p.connect(t)
		},
		"a spec": func(t *testing.T, p *testPanel) {
			if _, err := p.client.GetSpec(t.Context(), p.server); err != nil {
				t.Fatal(err)
			}
			synctest.Sleep(15 * time.Second)
			p.receive(t)
			p.head = 6 // the entry of a server of another node
			p.log[6] = nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newTestPanel(t, true)
				defer p.close()
				p.head, p.users[u], p.users[v] = 4, 5, 3
				p.log[4] = userRevocation(4, u, 5)
				p.connect(t)
				p.revoke(t, u, 5, true) // entry 5; the same version again
				dump := p.dump()
				take(t, p)
				p.disconnect(t)
				if p.stale(t) || p.snapshots != 0 {
					t.Fatalf("before the restore: marked %t, %d snapshots", p.stale(t), p.snapshots)
				}

				p.panelState = dump
				p.revoke(t, v, 4, false)
				if p.head != 6 {
					t.Fatal("setup: the log has not reached the cursor", p.head)
				}
				p.connect(t)
				if p.check(v, 3) == nil {
					t.Error("a credential that the restored panel revoked is accepted")
				}
				if err := errors.Join(p.check(v, 4), p.check(u, 5)); err != nil {
					t.Error("a good credential of the restored panel is refused:", err)
				}
				if p.snapshots != 1 || !p.stale(t) {
					t.Errorf("%d snapshots, the spec is marked: %t", p.snapshots, p.stale(t))
				}
				if last := len(p.held) - 1; p.held[last] != 0 {
					t.Error("the node settings of the restored panel do not count whatever their revision is:", p.held)
				}
				p.disconnect(t)

				// The next connection finds nothing any more.
				p.connect(t)
				if p.snapshots != 1 {
					t.Errorf("%d snapshots after another connection", p.snapshots)
				}
				p.disconnect(t)
			})
		})
	}
}

// Without a restore a quiet node sends one event per connection, with the state
// the panel has from its Hello. It takes no snapshot, no session ends, and no
// spec is marked. That is also so if the panel has pruned its whole log.
//
// Task: TASK-0717 AC-03
func TestQuietNodeWithoutARestore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPanel(t, true)
		defer p.close()
		user := ids.New(ids.User)
		p.connect(t)
		p.revoke(t, user, 2, true)
		ended := error(nil)
		defer p.authority.Register(revocation.Session{UserID: user, ServerID: p.server, AuthVersion: 2, GrantGeneration: 1, Close: func(reason error) { ended = reason }})()
		clear(p.log)
		for i := range 5 {
			p.disconnect(t)
			p.got = nil
			p.connect(t)
			p.minute(t)
			if len(p.got) != 1 || p.got[0].GetServerId() != p.server || p.got[0].GetState() != daemonv1.ServerState_SERVER_STATE_RUNNING || p.got[0].GetObservedGeneration() != 7 {
				t.Fatalf("connection %d: events %v", i, p.got)
			}
		}
		if p.snapshots != 0 || ended != nil || p.stale(t) {
			t.Errorf("%d snapshots, session ended with %v, spec marked: %t", p.snapshots, ended, p.stale(t))
		}
		p.disconnect(t)
	})
}

// An event that the node sends anyway is enough: a connection with one that
// waits, and a start after its spec, add none.
//
// Task: TASK-0717 AC-03
func TestNoSecondEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPanel(t, true)
		defer p.close()
		starting := &daemonv1.ServerStateChanged{ServerId: p.server, State: daemonv1.ServerState_SERVER_STATE_STARTING}
		if err := p.store.Commit(t.Context(), nil, nil, proto.CloneOf(starting)); err != nil {
			t.Fatal(err)
		}
		p.connect(t)
		if len(p.got) != 1 {
			t.Fatalf("connected with a waiting event: %v", p.got)
		}
		if _, err := p.client.GetSpec(t.Context(), p.server); err != nil {
			t.Fatal(err)
		}
		if err := p.store.Commit(t.Context(), nil, nil, proto.CloneOf(starting)); err != nil {
			t.Fatal(err)
		}
		p.minute(t)
		if len(p.got) != 2 {
			t.Fatalf("a spec and a start: %v", p.got)
		}
		p.disconnect(t)
	})
}

// A burst of revocations gets one event per batch, and the last one follows the
// last revocation.
//
// Task: TASK-0717 AC-01, AC-03
func TestOneEventForABatchOfRevocations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPanel(t, true)
		defer p.close()
		p.connect(t)
		p.got = nil
		q := &revocationQueue{authority: p.authority, taken: p.client.taken, send: func(*daemonv1.ConnectRequest) {}, log: p.client.logger(), wake: make(chan struct{}, 1)}
		var batch []*daemonv1.Command
		for seq := uint64(1); seq <= 500; seq++ {
			batch = append(batch, &daemonv1.Command{CommandId: ids.New(ids.Command), Action: &daemonv1.Command_RevokeSessions{RevokeSessions: &daemonv1.RevokeSessions{Revocation: userRevocation(seq, ids.New(ids.User), 2)}}})
		}
		q.apply(batch)
		p.receive(t)
		if len(p.got) != 1 || p.authority.Cursor() != 500 {
			t.Fatalf("%d events, cursor %d", len(p.got), p.authority.Cursor())
		}
		p.disconnect(t)
	})
}

// A node without a server has no event to send. It forgets the versions it has at
// the next connection, so nobody stays locked out when it gets a server later.
// If it has none, it does nothing. The snapshot names the administrators of the
// panel, so from then on the node takes one at every connection.
//
// Task: TASK-0717 AC-01
func TestNodeWithoutAServerTakesTheVersionsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newTestPanel(t, false)
		defer p.close()
		u, admin := ids.New(ids.User), ids.New(ids.User)
		clear(p.servers)
		p.users[admin] = 2
		p.connect(t)
		p.disconnect(t)
		if p.snapshots != 0 {
			t.Fatal("a snapshot without a version to forget")
		}
		p.connect(t)
		dump := p.dump()
		p.revoke(t, u, 4, true)
		p.disconnect(t)

		p.panelState = dump
		p.head, p.log[1] = 1, nil // the entry of a server of another node
		for n := 1; n <= 3; n++ {
			p.connect(t)
			if err := errors.Join(p.check(u, 3), p.check(admin, 2)); err != nil || p.snapshots != n || len(p.got) != 0 {
				t.Errorf("connection %d with the restored panel: %v; %d snapshots, events %v", n, err, p.snapshots, p.got)
			}
			if p.check(admin, 1) == nil {
				t.Error("an old credential of the administrator is accepted")
			}
			p.disconnect(t)
		}
	})
}

// Only the settings of the node changed after the dump. The panel never lowers
// their revision, so an older one in a Hello shows the restore, also on a node
// without a server. The next connection finds nothing any more, and settings
// that arrive while the Hello is on its way are no restore.
//
// Task: TASK-0717 AC-01, AC-03
func TestOlderNodeSettingsShowARestore(t *testing.T) {
	for name, withServer := range map[string]bool{"a server": true, "no server": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newTestPanel(t, withServer)
				defer p.close()
				if !withServer {
					clear(p.servers)
				}
				p.connect(t)
				p.disconnect(t)
				answer := p.hello
				p.hello = func(req *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
					res, err := answer(req)
					p.revision++
					return res, errors.Join(err, p.store.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{SettingsRevision: p.revision}))
				}
				p.connect(t)
				p.disconnect(t)
				p.hello = answer
				if stored, err := p.store.NodeSettings(t.Context()); err != nil || stored.GetSettingsRevision() != 8 || p.snapshots != 0 || withServer && p.stale(t) {
					t.Fatalf("settings during the Hello: %v, %d snapshots, %v", stored, p.snapshots, err)
				}
				if withServer {
					p.revision = 0 // an answer without settings says nothing
					p.connect(t)
					p.disconnect(t)
					if p.snapshots != 0 || p.stale(t) {
						t.Fatalf("a Hello without settings is a restore: %d snapshots", p.snapshots)
					}
				}

				p.revision = 5
				for range 2 {
					p.connect(t)
					p.disconnect(t)
					if stored, err := p.store.NodeSettings(t.Context()); err != nil || stored.GetSettingsRevision() != 5 || p.snapshots != 1 || withServer && !p.stale(t) {
						t.Fatalf("settings of the restored panel: %v, %d snapshots, %v", stored, p.snapshots, err)
					}
				}
			})
		})
	}
}

// failingOnce cannot store the start of the revocation log again at first.
type failingOnce struct {
	*store.Store
	failed bool
}

func (f *failingOnce) once(ctx context.Context, do func(context.Context) error) error {
	if !f.failed {
		f.failed = true
		return errors.New("disk full")
	}
	return do(ctx)
}

func (f *failingOnce) RestartRevocations(ctx context.Context) error {
	return f.once(ctx, f.Store.RestartRevocations)
}

func (f *failingOnce) PanelRestored(ctx context.Context) error {
	return f.once(ctx, f.Store.PanelRestored)
}

// If a restore cannot be stored, the session ends, and the next one notices the
// restore again, whatever shows it.
//
// Task: TASK-0717 AC-01, AC-02
func TestRestoreIsNoticedAgainAfterAFailure(t *testing.T) {
	for name, restore := range map[string]func(*testPanel){
		"the revision": func(p *testPanel) { p.revision = 5 },
		"the event":    func(p *testPanel) { p.events-- },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newTestPanel(t, true)
				defer p.close()
				broken := &failingOnce{Store: p.store}
				authority, err := revocation.New(t.Context(), broken, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer authority.Close()
				p.authority, p.client.Revocations = authority, authority
				u := ids.New(ids.User)
				p.connect(t)
				p.revoke(t, u, 4, true)
				p.disconnect(t)

				restore(p)
				p.users[u] = 3
				if err := p.client.session(t.Context()); err == nil || !broken.failed {
					t.Fatal("the session goes on without the restore:", err)
				}
				p.connect(t)
				p.disconnect(t)
				if err := p.check(u, 3); err != nil || p.snapshots != 1 || !p.stale(t) {
					t.Errorf("the user of the restored panel: %v; %d snapshots, the spec is marked: %t", err, p.snapshots, p.stale(t))
				}
			})
		})
	}
}
