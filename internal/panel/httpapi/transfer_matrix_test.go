package httpapi_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0011 (TASK-0105): the matrix requests of the eight transfer
// operations and the conflict matrix generated from x-halvo-transfer (D29).
//
// Every transfer request acts on its own fixture server (never the matrix
// server, which would enter the conflict state) and a second node that
// reports a data-path pin (D40). A request that needs a transfer in a given
// state recreates it right before the call, so every call changes something
// and records its event (SPEC-0008 D56).

type transferFixtures struct {
	target                            *paneltest.Daemon
	start, batch, cancel, revert, get string
	batchID                           string
	targetAlloc                       string
}

var (
	transferFixturesMu sync.Mutex
	transferFixtureSet = map[*world]*transferFixtures{}
)

func (w *world) transfers() *transferFixtures {
	transferFixturesMu.Lock()
	defer transferFixturesMu.Unlock()
	if f := transferFixtureSet[w]; f != nil {
		return f
	}
	f := &transferFixtures{}
	// Lazily built inside a matrix pass: with the removed permission
	// restored (the shard runner may first need it in any pass).
	w.fixture(func() { w.buildTransferFixtures(f) })
	transferFixtureSet[w] = f
	return f
}

func (w *world) buildTransferFixtures(f *transferFixtures) {
	f.target = w.p.EnrollNode("transfer-target")
	f.target.SPKI = bytes.Repeat([]byte{0x5a}, 32)
	f.target.MustHello(w.p.T)
	rootCookie := w.p.Login(w.root)
	mk := func() string {
		id, _ := w.p.CreateServer(rootCookie, w.nodeID, w.owner.ID)
		w.exec(`UPDATE servers.servers SET provisioning='ready', runtime_state='offline', install_state='skipped' WHERE id=$1`, id)
		return id
	}
	f.start, f.batch, f.cancel, f.revert, f.get = mk(), mk(), mk(), mk(), mk()
	for range 4 {
		f.targetAlloc = ids.New(ids.Alloc)
		w.allocPort++
		w.exec(`INSERT INTO infra.allocations (id, node_id, ip, port, created_at) VALUES ($1, $2, '10.20.0.2', $3, now())`,
			f.targetAlloc, f.target.NodeID, 20000+w.allocPort)
	}
	f.batchID = ids.New(ids.TransferBatch)
	w.exec(`INSERT INTO servers.transfer_batches (id, target_node_id, created_at) VALUES ($1, $2, now())`, f.batchID, f.target.NodeID)
	// A finished transfer of the get server (getServerTransfer).
	w.seedTransfer(f, f.get, "done", &f.batchID)
}

func (w *world) exec(sql string, args ...any) {
	if _, err := w.p.Pool.Exec(context.Background(), sql, args...); err != nil {
		w.p.T.Fatal(err)
	}
}

// resetTransfers removes every transfer of a fixture server with its holds
// and core reservations.
func (w *world) resetTransfers(server string) {
	w.exec(`UPDATE infra.allocations SET hold_server_id=NULL, hold_state=NULL, hold_command_id=NULL, hold_container_id=NULL,
		hold_generation=NULL, hold_transfer_id=NULL WHERE hold_transfer_id IN (SELECT id FROM servers.transfers WHERE server_id=$1)`, server)
	w.exec(`DELETE FROM servers.dedicated_cores WHERE transfer_id IN (SELECT id FROM servers.transfers WHERE server_id=$1)`, server)
	w.exec(`DELETE FROM servers.transfers WHERE server_id=$1`, server)
}

// seedTransfer stores a transfer of server from the matrix node to the
// fixture target in state.
func (w *world) seedTransfer(f *transferFixtures, server, state string, batch *string) string {
	id := ids.New(ids.Transfer)
	finished := "NULL"
	if state == "done" || state == "failed" || state == "canceled" || state == "reverted" {
		finished = "now()"
	}
	w.exec(`INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, batch_id, state, take_node_local_repository,
		start_on_completion, created_at, finished_at) VALUES ($1, $2, $3, $4, $5, $6, false, false, now(), `+finished+`)`,
		id, server, w.nodeID, f.target.NodeID, batch, state)
	return id
}

func (w *world) transferRequests() map[string]func(string, paneltest.User) paneltest.Request {
	path := func(server, suffix string) string { return "/api/application/servers/" + server + "/transfer" + suffix }
	auto := map[string]any{"ip": nil, "port_start": nil, "port_end": nil, "dedicated_ip": false}
	return map[string]func(string, paneltest.User) paneltest.Request{
		"getServerTransfer": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: path(w.transfers().get, ""), Cookie: c}
		},
		"startServerTransfer": func(c string, _ paneltest.User) paneltest.Request {
			f := w.transfers()
			w.resetTransfers(f.start)
			f.target.MustHello(w.p.T)
			return paneltest.Request{Method: http.MethodPost, Path: path(f.start, ""), Cookie: c,
				Body: map[string]any{"target_node_id": f.target.NodeID, "allocations": map[string]any{"auto": auto}}}
		},
		"cancelServerTransfer": func(c string, _ paneltest.User) paneltest.Request {
			f := w.transfers()
			w.resetTransfers(f.cancel)
			w.seedTransfer(f, f.cancel, "pending", nil)
			return paneltest.Request{Method: http.MethodPost, Path: path(f.cancel, "/cancel"), Cookie: c}
		},
		"revertServerTransfer": func(c string, _ paneltest.User) paneltest.Request {
			f := w.transfers()
			w.resetTransfers(f.revert)
			w.seedTransfer(f, f.revert, "commit_failed", nil)
			return paneltest.Request{Method: http.MethodPost, Path: path(f.revert, "/revert"), Cookie: c}
		},
		"listTransfers": func(c string, _ paneltest.User) paneltest.Request {
			w.transfers()
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/transfers?limit=10", Cookie: c}
		},
		"createTransferBatch": func(c string, _ paneltest.User) paneltest.Request {
			f := w.transfers()
			w.resetTransfers(f.batch)
			f.target.MustHello(w.p.T)
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/transfers/batch", Cookie: c,
				Body: map[string]any{"server_ids": []string{f.batch}, "target_node_id": f.target.NodeID,
					"allocation_strategy": map[string]any{"auto": auto}}}
		},
		"getTransferBatch": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/transfers/batches/" + w.transfers().batchID, Cookie: c}
		},
		"cancelTransferBatch": func(c string, _ paneltest.User) paneltest.Request {
			f := w.transfers()
			w.resetTransfers(f.batch)
			w.seedTransfer(f, f.batch, "pending", &f.batchID)
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/transfers/batches/" + f.batchID + "/cancel", Cookie: c}
		},
	}
}

// SPEC-0011 AC-03, D29: the conflict matrix generated from x-halvo-transfer.
// During a non-terminal transfer, implemented conflict operations answer
// 409 server_transferring for a root admin. Contract stubs stay closed
// with 501. Neither path may enqueue a command.
// AC: SPEC-0011 AC-03
func TestTransferConflictMatrix(t *testing.T) {
	g := &minusGrants{}
	p := paneltest.New(t, paneltest.Options{Grants: g})
	root := p.CreateUser("root", true)
	owner := p.CreateUser("owner", false)
	cookie := p.Login(root)
	d := p.EnrollNode("matrix")
	d.MustHello(t)
	w := &world{p: p, g: g, nodeID: d.NodeID, owner: owner, root: root,
		subuserID: ids.New(ids.Subuser), member: p.CreateUser("member", false), member2: p.CreateUser("member2", false),
		after: map[string]func(paneltest.User){}}
	_, w.authMail = authfake.Install(p)
	w.eggID = w.freshEgg()
	w.serverID, _ = p.CreateServer(cookie, d.NodeID, owner.ID)
	w.victimID, _ = p.CreateServer(cookie, d.NodeID, owner.ID)
	w.allocID = w.freeAlloc(w.serverID)
	w.exec(`UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline', primary_allocation_id = $2, allocation_limit = 100 WHERE id = $1`, w.serverID, w.allocID)
	w.exec(`UPDATE infra.nodes SET auto_allocation_enabled = true, auto_allocation_port_start = 30000, auto_allocation_port_end = 30100 WHERE id = $1`, d.NodeID)
	reqs := w.requests()
	f := w.transfers()
	conflict := permissions.TransferConflictOperations()
	if len(conflict) < 30 {
		t.Fatalf("only %d conflict operations", len(conflict))
	}
	for _, op := range conflict {
		rules := permissions.OperationRules(op)
		if len(rules) == 0 {
			t.Fatalf("%s has no rule", op)
		}
		for _, r := range rules {
			build := reqs[ruleKey(r)]
			if build == nil {
				t.Fatalf("%s: no matrix request", ruleKey(r))
			}
			touched := []string{w.serverID, w.victimID, f.start, f.batch}
			// The request's fixtures are built outside the conflict state.
			for _, srv := range touched {
				w.resetTransfers(srv)
			}
			requestCookie := cookie
			if op == "setAdminUserServersSuspension" {
				requestCookie = p.SudoLogin(root)
			}
			req := build(requestCookie, root)
			if op == "rotateBackupRepositoryCredential" {
				// The matrix fixture is an orphan repository; bind it to the
				// transferring server (an orphan has no transfer, D25).
				repo := strings.TrimSuffix(strings.TrimPrefix(req.Path, "/api/application/backup-repositories/"), "/rotate-credential")
				w.exec(`UPDATE backups.repositories SET server_id=$2 WHERE id=$1`, repo, w.serverID)
			}
			// Every server the request may touch gets a non-terminal transfer.
			for _, srv := range touched {
				w.resetTransfers(srv)
				w.seedTransfer(f, srv, "streaming", nil)
			}
			if op == "startServerTransfer" {
				req.Path = "/api/application/servers/" + w.serverID + "/transfer"
			}
			before := commandCount(t, p)
			res := p.Do(req)
			wantStatus, wantCode := http.StatusConflict, apierrors.ServerTransferring
			if (op == "sendServerCommand" && task0508StubbedOperations[op]) || task0509StubbedOperations[op] {
				// TASK-0508 and TASK-0509 AC-03: stubs cannot inspect transfer state.
				wantStatus, wantCode = http.StatusNotImplemented, apierrors.NotImplemented
			}
			if res.Status != wantStatus || res.Code() != string(wantCode) {
				t.Errorf("%s while transferring: %d %s, want %d %s", ruleKey(r), res.Status, strings.TrimSpace(string(res.Body)), wantStatus, wantCode)
			}
			if after := commandCount(t, p); after != before {
				t.Errorf("%s while transferring created %d commands", ruleKey(r), after-before)
			}
		}
	}
	// The allowed reads and the console read still work (D29).
	for _, op := range []string{"getServer", "createConsoleToken"} {
		res := p.Do(reqs[op](cookie, root))
		if res.Status >= 300 && res.Status != http.StatusServiceUnavailable {
			t.Errorf("%s while transferring: %d %s", op, res.Status, res.Body)
		}
	}
}

func commandCount(t *testing.T, p *paneltest.Panel) int {
	t.Helper()
	var n int
	if err := p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM servers.commands`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
