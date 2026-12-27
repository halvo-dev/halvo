package servers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Task: TASK-0645. The row of an Idempotency-Key refers to its caller, so
// PostgreSQL locks the user FOR KEY SHARE when the key is inserted. The
// deletion of an account holds the servers of its memberships and then waits
// for the user. A request that inserts its key first and then waits for its
// server closes a cycle with the deletion of the caller's account.

const (
	lockNode       = "-- name: LockNode "
	lockEggShare   = "-- name: LockEggForShare "
	storeKeyAnswer = "-- name: SetIdempotencyResponse "
)

// keyedRequest is one kind of request that takes an Idempotency-Key.
type keyedRequest struct {
	name    string
	prepare func(w *tw) // makes the request possible
	run     func(ctx context.Context, w *tw, s *servers.Service, subj authz.Subject, key *string) (servers.CreateResult, error)
	effect  func(w *tw) int // rows the request adds
	want    int             // effect of one request
	refuse  func(w *tw)     // makes the next request fail; nil: the first one does
	code    apierrors.Code  // the refusal
	// onServer: the request locks a server (w.srv).
	onServer bool
	// noBody: the request answers without a body, and its replay locks the
	// server, too.
	noBody bool
}

func jsonID(id string) ([]byte, error) { return json.Marshal(id) }

func keyedDelete(force bool) func(context.Context, *tw, *servers.Service, authz.Subject, *string) (servers.CreateResult, error) {
	return func(ctx context.Context, w *tw, s *servers.Service, subj authz.Subject, key *string) (servers.CreateResult, error) {
		return s.DeleteServer(ctx, subj, w.srv, force, key, jsonID)
	}
}

func keyedCreate(change func(w *tw, in *servers.CreateInput)) func(context.Context, *tw, *servers.Service, authz.Subject, *string) (servers.CreateResult, error) {
	return func(ctx context.Context, w *tw, s *servers.Service, subj authz.Subject, key *string) (servers.CreateResult, error) {
		in := servers.CreateInput{Name: "keyed", NodeID: w.src.NodeID, Egg: "halvo-test-server", OwnerID: &w.owner.ID}
		in.Limits.MemoryMiB, in.Limits.CPUPercent, in.Limits.DiskMiB = 512, 50, 256
		if change != nil {
			change(w, &in)
		}
		return s.Create(ctx, subj, in, key, func(srv servers.Server) ([]byte, error) { return jsonID(srv.ID) })
	}
}

func keyedRequests() []keyedRequest {
	ofServer := func(sql string) func(w *tw) int {
		return func(w *tw) int { return w.n(sql, w.srv) }
	}
	created := func(w *tw) int { return w.n("SELECT count(*) FROM servers.servers WHERE name = 'keyed'") }
	transferring := func(w *tw) {
		w.exec(`INSERT INTO servers.transfers(id,server_id,source_node_id,target_node_id,state,take_node_local_repository,start_on_completion,created_at)
 VALUES($1,$2,$3,$4,'pending',false,false,now())`, ids.New(ids.Transfer), w.srv, w.src.NodeID, w.dst.NodeID)
	}
	deletions := ofServer("SELECT count(*) FROM servers.commands WHERE server_id = $1 AND action = 'delete'")
	return []keyedRequest{
		{
			name: "delete", run: keyedDelete(false), effect: deletions, want: 1,
			refuse: transferring, code: apierrors.ServerTransferring, onServer: true,
		},
		{
			name: "forced delete", run: keyedDelete(true), effect: deletions, want: 1,
			refuse: transferring, code: apierrors.ServerTransferring, onServer: true,
		},
		{
			name: "client allocation",
			prepare: func(w *tw) {
				w.exec("UPDATE infra.nodes SET auto_allocation_enabled = true, auto_allocation_port_start = 25565, auto_allocation_port_end = 25570 WHERE id = $1", w.src.NodeID)
				w.exec("UPDATE servers.servers SET allocation_limit = 2 WHERE id = $1", w.srv)
			},
			run: func(ctx context.Context, w *tw, s *servers.Service, subj authz.Subject, key *string) (servers.CreateResult, error) {
				if _, err := w.p.Pool.Exec(ctx, "DELETE FROM platform.rate_counters"); err != nil {
					return servers.CreateResult{}, err
				}
				return s.AddAllocation(ctx, subj, w.srv, key, func(a servers.AllocationView) ([]byte, error) { return jsonID(a.ID) })
			},
			effect: ofServer("SELECT count(*) - 1 FROM infra.allocations WHERE server_id = $1"), want: 1,
			code: apierrors.AllocationLimitReached, onServer: true,
		},
		{
			name:    "subuser",
			prepare: func(w *tw) { w.p.CreateUser("friend", false) },
			run: func(ctx context.Context, w *tw, s *servers.Service, subj authz.Subject, key *string) (servers.CreateResult, error) {
				srv, err := s.AdmitSubuserCreate(ctx, subj, w.srv)
				if err != nil {
					return servers.CreateResult{}, err
				}
				var email string
				if err := w.p.Pool.QueryRow(ctx, "SELECT email FROM auth.users WHERE username = 'friend'").Scan(&email); err != nil {
					return servers.CreateResult{}, err
				}
				return s.CreateSubuser(ctx, subj, srv, servers.SubuserCreateInput{Email: email, Permissions: []string{}}, key,
					func(u authz.Subuser) ([]byte, error) { return jsonID(u.ID) })
			},
			effect: ofServer("SELECT count(*) FROM authz.subusers u JOIN auth.users a ON a.id = u.user_id WHERE u.server_id = $1 AND a.username = 'friend'"), want: 1,
			code: apierrors.Conflict, onServer: true,
		},
		{
			name: "console command",
			prepare: func(w *tw) {
				w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1", w.srv)
				// The daemon confirms every command at once.
				w.exec(`CREATE FUNCTION servers.confirm_console() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.status := 'succeeded'; RETURN NEW; END $$`)
				w.exec(`CREATE TRIGGER confirm_console BEFORE INSERT ON servers.commands FOR EACH ROW WHEN (NEW.action = 'console') EXECUTE FUNCTION servers.confirm_console()`)
			},
			run: func(ctx context.Context, w *tw, s *servers.Service, subj authz.Subject, key *string) (servers.CreateResult, error) {
				return servers.CreateResult{}, s.SendConsole(ctx, subj, w.srv, "list", key)
			},
			effect: ofServer("SELECT count(*) FROM servers.commands WHERE server_id = $1 AND action = 'console'"), want: 1,
			refuse: func(w *tw) { w.exec("UPDATE servers.servers SET runtime_state = 'offline' WHERE id = $1", w.srv) },
			code:   apierrors.ServerNotRunning, onServer: true, noBody: true,
		},
		{
			name: "transfer",
			run: func(ctx context.Context, w *tw, s *servers.Service, subj authz.Subject, key *string) (servers.CreateResult, error) {
				res, err := s.StartTransfer(ctx, subj, w.srv,
					servers.TransferInput{TargetNodeID: w.dst.NodeID, Allocations: servers.AllocationSelection{Auto: &servers.AutoSelection{}}}, key,
					func(t servers.Transfer) ([]byte, error) { return jsonID(t.ID) })
				return servers.CreateResult(res), err
			},
			effect: ofServer("SELECT count(*) FROM servers.transfers WHERE server_id = $1"), want: 1,
			code: apierrors.ServerTransferring, onServer: true,
		},
		{
			name:    "transfer batch",
			prepare: func(w *tw) { w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25566)) },
			run:     startBatch,
			effect:  func(w *tw) int { return w.n("SELECT count(*) FROM servers.transfers WHERE batch_id IS NOT NULL") }, want: 2,
			code: apierrors.TransferExists, onServer: true,
		},
		{
			name: "node allocations",
			run: func(ctx context.Context, w *tw, s *servers.Service, subj authz.Subject, key *string) (servers.CreateResult, error) {
				return s.CreateNodeAllocations(ctx, subj, w.src.NodeID, servers.NodeAllocationInput{IP: "203.0.113.9", Ports: []string{"27000", "27001"}}, key)
			},
			effect: func(w *tw) int { return w.n("SELECT count(*) FROM infra.allocations WHERE ip = '203.0.113.9'") }, want: 2,
			refuse: func(w *tw) {
				w.exec("UPDATE infra.nodes SET macvlan_subnet = '203.0.113.0/24', macvlan_gateway = '203.0.113.1', macvlan_ip_range = '203.0.113.8/29' WHERE id = $1", w.src.NodeID)
			},
			code: apierrors.AllocationConflict,
		},
		{
			name: "create", run: keyedCreate(nil), effect: created, want: 1,
			refuse: func(w *tw) {
				w.exec("UPDATE infra.nodes SET decommissioned_at = now(), public_key = NULL WHERE id = $1", w.src.NodeID)
			},
			code: apierrors.Conflict,
		},
		{
			// The node has one free allocation, so it takes one server.
			name: "auto deploy",
			prepare: func(w *tw) {
				w.exec("INSERT INTO infra.node_tags (node_id, tag) VALUES ($1, 'keyed')", w.src.NodeID)
				w.exec("DELETE FROM infra.allocations WHERE server_id IS NULL AND node_id = $1 AND id <> $2", w.src.NodeID, w.allocID(w.src.NodeID, 25566))
			},
			run: keyedCreate(func(_ *tw, in *servers.CreateInput) {
				in.NodeID, in.Deploy = "", &servers.DeployInput{Tags: []string{"keyed"}}
			}),
			effect: created, want: 1,
			code: apierrors.NoDeployableNode,
		},
	}
}

// newKeyedWorld is a transfer world for tc and its caller, a second root
// admin who is a member of the world's server.
func newKeyedWorld(t *testing.T, tc keyedRequest) (*tw, paneltest.User, authz.Subject) {
	t.Helper()
	w := newTW(t)
	if tc.prepare != nil {
		tc.prepare(w)
	}
	user := w.p.CreateUser("second", true) // with the highest ID
	w.member(w.srv, user)
	return w, user, authz.Subject{UserID: user.ID, RootAdmin: true}
}

func (w *tw) keys() int {
	w.t.Helper()
	return w.n("SELECT count(*) FROM servers.idempotency_keys")
}

// The caller's account is deleted while the request is on its way to the
// server, or holds it already.
// Task: TASK-0645 AC-01
func TestIdempotencyKeyVersusAccountDeletionLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range keyedRequests() {
		if !tc.onServer {
			continue
		}
		for _, at := range []struct {
			name, pause string
			gone        bool // the deletion is first, so there is no caller any more
		}{
			{"before the server", lockServer, true},
			{"with the key", storeKeyAnswer, false},
		} {
			t.Run(tc.name+" "+at.name, func(t *testing.T) {
				t.Parallel()
				w, user, subj := newKeyedWorld(t, tc)
				s, ready, release := pausedService(t, w.p, at.pause)
				key := "key"
				errRequest, errDelete := raceNodeLock(t, w.p, ready, release,
					func() error {
						_, err := tc.run(context.Background(), w, s, subj, &key)
						return err
					},
					func() error { return deleteAccount(w.p, user) })
				if errDelete != nil {
					t.Fatalf("account deletion: %v (request: %v)", errDelete, errRequest)
				}
				want := tc.want
				if at.gone {
					want = 0
					if problem.CodeOf(errRequest) != apierrors.Unauthorized {
						t.Errorf("request without its caller: %v, want %s", errRequest, apierrors.Unauthorized)
					}
				} else if errRequest != nil {
					t.Errorf("request: %v", errRequest)
				}
				if n := tc.effect(w); n != want {
					t.Errorf("effect %d, want %d", n, want)
				}
				if n := w.keys(); n != 0 {
					t.Errorf("%d keys of the deleted account left", n)
				}
			})
		}
	}
}

// A client allocation locks its server before the allocations, which only the
// lock of their node allows. A server that has moved since the request read it
// is refused: the request holds the row of the old node.
// Task: TASK-0645 AC-01
func TestClientAllocationOfAMovedServer(t *testing.T) {
	t.Parallel()
	i := slices.IndexFunc(keyedRequests(), func(tc keyedRequest) bool { return tc.name == "client allocation" })
	tc := keyedRequests()[i]
	w, _, subj := newKeyedWorld(t, tc)
	s, ready, release := pausedService(t, w.p, lockNode)
	key := "key"
	out := make(chan error, 1)
	go func() {
		_, err := tc.run(context.Background(), w, s, subj, &key)
		out <- err
	}()
	paneltest.Wait(t, ready)
	w.exec("UPDATE servers.servers SET node_id = $2 WHERE id = $1", w.srv, w.dst.NodeID)
	close(release)
	if err := paneltest.Outcome(t, out); problem.CodeOf(err) != apierrors.ServerTransferring {
		t.Errorf("allocation for a moved server: %v, want %s", err, apierrors.ServerTransferring)
	}
	if n := tc.effect(w) + w.keys(); n != 0 {
		t.Errorf("%d allocations and keys, want 0", n)
	}
}

// A request without a server of its own waits for its node or its egg. The
// transaction that holds this row can wait for a server that the deletion of
// the caller's account holds.
// Task: TASK-0645 AC-01
func TestIdempotencyKeyVersusNodeAndEggHolderLockOrder(t *testing.T) {
	t.Parallel()
	forced := func(w *tw) error {
		return forceDelete(w.p.App.Servers, authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.srv)
	}
	egg := func(w *tw) error { return updateServersEgg(w.p, w.root) }
	for _, race := range []struct {
		request, name, pause string
		holder               func(w *tw) error
	}{
		{"node allocations", "forced delete", lockNode, forced},
		{"create", "forced delete", lockNode, forced},
		{"create", "egg update", lockEggShare, egg},
		{"auto deploy", "forced delete", lockNode, forced},
		{"auto deploy", "egg update", lockEggShare, egg},
	} {
		for _, tc := range keyedRequests() {
			if tc.name != race.request {
				continue
			}
			t.Run(tc.name+" versus "+race.name, func(t *testing.T) {
				t.Parallel()
				w, user, subj := newKeyedWorld(t, tc)
				s, ready, release := pausedService(t, w.p, race.pause)
				key := "key"
				requested := make(chan error, 1)
				go func() {
					_, err := tc.run(context.Background(), w, s, subj, &key)
					requested <- err
				}()
				paneltest.Wait(t, ready)
				deleted := untilBlocked(t, w.p, 1, func() error { return deleteAccount(w.p, user) })
				held := untilBlocked(t, w.p, 2, func() error { return race.holder(w) })
				close(release)
				errRequest, errDelete, errHolder := paneltest.Outcome(t, requested), paneltest.Outcome(t, deleted), paneltest.Outcome(t, held)
				for what, err := range map[string]error{"request": errRequest, "account deletion": errDelete, race.name: errHolder} {
					var pe *pgconn.PgError
					if errors.As(err, &pe) && pe.Code == "40P01" {
						t.Errorf("%s: deadlock detected (%s): %s", what, pe.Where, pe.Detail)
					}
				}
				if errDelete != nil || errHolder != nil || problem.CodeOf(errRequest) != apierrors.Unauthorized {
					t.Errorf("request: %v, account deletion: %v, %s: %v", errRequest, errDelete, race.name, errHolder)
				}
				if n := tc.effect(w); n != 0 {
					t.Errorf("effect %d, want 0", n)
				}
			})
		}
	}
}

// Two parallel requests with one key run once. The second one waits for the
// locks of the first and then finds the server changed: the answer of the key
// comes before the checks of the new state.
// Task: TASK-0645 AC-02
func TestIdempotencyKeyParallelRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range keyedRequests() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _, subj := newKeyedWorld(t, tc)
			s, ready, release := pausedService(t, w.p, storeKeyAnswer)
			key := "key"
			var first, second servers.CreateResult
			errFirst, errSecond := raceNodeLock(t, w.p, ready, release,
				func() (err error) { first, err = tc.run(context.Background(), w, s, subj, &key); return err },
				func() (err error) {
					second, err = tc.run(context.Background(), w, w.p.App.Servers, subj, &key)
					return err
				})
			if errFirst != nil || errSecond != nil {
				t.Fatalf("first: %v, second: %v", errFirst, errSecond)
			}
			if !bytes.Equal(first.Body, second.Body) || first.Replayed || second.Replayed == tc.noBody {
				t.Errorf("first %s (replayed %t), second %s (replayed %t)", first.Body, first.Replayed, second.Body, second.Replayed)
			}
			if n := tc.effect(w); n != tc.want {
				t.Errorf("effect %d, want %d", n, tc.want)
			}
			if n := w.keys(); n != 1 {
				t.Errorf("%d keys, want 1", n)
			}
		})
	}
}

// A stored key answers although a new request would be refused by now, and it
// waits for no lock. The refused request leaves no key behind.
// Task: TASK-0645 AC-02
func TestIdempotencyKeyReplayAndRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range keyedRequests() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _, subj := newKeyedWorld(t, tc)
			s := w.p.App.Servers
			key, other := "key", "other"
			first, err := tc.run(t.Context(), w, s, subj, &key)
			if err != nil {
				t.Fatal(err)
			}
			if tc.refuse != nil {
				tc.refuse(w)
			}
			for range 2 { // the refusal does not become the answer of the key
				if _, err := tc.run(t.Context(), w, s, subj, &other); problem.CodeOf(err) != tc.code {
					t.Fatalf("second request: %v, want %s", err, tc.code)
				}
			}
			if n := w.keys(); n != 1 {
				t.Errorf("%d keys after a refused request, want 1", n)
			}
			tx, err := w.p.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			locks := []string{"SELECT id FROM infra.nodes ORDER BY id FOR UPDATE", "SELECT id FROM eggs.eggs ORDER BY id FOR UPDATE"}
			if !tc.noBody {
				locks = append(locks, "SELECT id FROM servers.servers ORDER BY id FOR UPDATE", "SELECT id FROM auth.users ORDER BY id FOR UPDATE")
			}
			for _, sql := range locks {
				if _, err := tx.Exec(t.Context(), sql); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			again, err := tc.run(ctx, w, s, subj, &key)
			if err != nil {
				t.Fatalf("replay: %v", err)
			}
			if !bytes.Equal(again.Body, first.Body) || again.Replayed == tc.noBody {
				t.Errorf("replay %s (replayed %t), want %s", again.Body, again.Replayed, first.Body)
			}
			if n := tc.effect(w); n != tc.want {
				t.Errorf("effect %d, want %d", n, tc.want)
			}
		})
	}
}

// The first request of a key deletes the server for good while the second one
// is on its way to the locks: the second one still answers like the first.
// Task: TASK-0645 AC-02
func TestIdempotencyKeyAnswersForAServerThatIsGone(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	s, ready, release := pausedService(t, w.p, "-- name: NodeEpochForShare ")
	key := "key"
	type outcome struct {
		res servers.CreateResult
		err error
	}
	second := make(chan outcome, 1)
	go func() {
		res, err := s.DeleteServer(context.Background(), subj, srv, false, &key, jsonID)
		second <- outcome{res, err}
	}()
	paneltest.Wait(t, ready)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first, err := w.p.App.Servers.DeleteServer(ctx, subj, srv, false, &key, jsonID)
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	var cmd string
	if err := json.Unmarshal(first.Body, &cmd); err != nil {
		t.Fatal(err)
	}
	w.accept(cmd)
	w.mustProcess(paneltest.Result(cmd, ""))
	if w.exists(srv) {
		t.Fatal("the server is still there")
	}
	close(release)
	select {
	case got := <-second:
		if got.err != nil || !got.res.Replayed || !bytes.Equal(got.res.Body, first.Body) {
			t.Errorf("second request: %s (replayed %t), %v; want %s", got.res.Body, got.res.Replayed, got.err, first.Body)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the second request did not finish")
	}
}
