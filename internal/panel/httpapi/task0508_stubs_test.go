package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

var task0508StubbedOperations = map[string]bool{
	"createConsoleLogToken":    false,
	"deleteAccountConsoleFont": false,
	"getAccountConsoleFont":    false,
	"listAdminWebhookEvents":   false,
	"listPermissions":          false,
	"listServerWebhookEvents":  false,
	"uploadAccountConsoleFont": false,
}

func (w *world) task0508StubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	substitute := strings.NewReplacer(
		"{server_id}", w.serverID,
		"{subuser_id}", ids.New(ids.Subuser),
	)
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if _, covered := task0508StubbedOperations[rule.OperationID]; covered {
			requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
				return paneltest.Request{Method: rule.Method, Path: substitute.Replace(rule.Path), Cookie: cookie}
			}
		}
	}
	w.task0533Requests(requests)
	return requests
}

// Task: TASK-0508 AC-02 AC-03
func TestTASK0508StubsReachTheRouter(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	w := &world{serverID: ids.New(ids.Server)}
	requests := w.task0508StubRequests()
	if len(requests) != len(task0508StubbedOperations)+4 {
		t.Fatalf("got %d TASK-0508 routes, want %d", len(requests), len(task0508StubbedOperations)+4)
	}
	for id := range task0508StubbedOperations {
		request := requests[id]
		if request == nil {
			t.Fatalf("%s has no stub request", id)
		}
		t.Run(id, func(t *testing.T) {
			res := p.Do(request(cookie, root))
			status, code := http.StatusNotImplemented, string(apierrors.NotImplemented)
			switch id {
			case "deleteAccountConsoleFont":
				status, code = http.StatusNoContent, ""
			case "listAdminWebhookEvents", "listPermissions":
				status, code = http.StatusOK, ""
			case "createConsoleLogToken", "getAccountConsoleFont", "listServerWebhookEvents":
				status, code = http.StatusNotFound, string(apierrors.NotFound)
			case "uploadAccountConsoleFont":
				status, code = http.StatusUnprocessableEntity, string(apierrors.ValidationFailed)
			}
			if res.Status != status || res.Code() != code || sessionCookie(res) != "" {
				t.Fatalf("route returned %d %s, want %d %s without a cookie", res.Status, res.Body, status, code)
			}
			res = p.Do(request("", root))
			if res.Status != http.StatusUnauthorized {
				t.Fatalf("anonymous request returned %d %s, want 401", res.Status, res.Body)
			}
		})
	}
	t.Run("getDatabase", func(t *testing.T) {
		path := "/api/client/servers/" + w.serverID + "/databases/" + ids.New(ids.Database)
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie})
		if res.Status != http.StatusNotFound || res.Code() != string(apierrors.NotFound) || sessionCookie(res) != "" {
			t.Fatalf("missing database returned %d %s, want 404 without a cookie", res.Status, res.Body)
		}
		res = p.Do(paneltest.Request{Method: http.MethodGet, Path: path})
		if res.Status != http.StatusUnauthorized {
			t.Fatalf("anonymous request returned %d %s, want 401", res.Status, res.Body)
		}
	})
}

// Task: TASK-0533 AC-01 AC-02 AC-04 AC-05
func TestTASK0533RoutesAndPermissions(t *testing.T) {
	parallelPanelTest(t)
	grants := &minusGrants{}
	p := paneltest.New(t, paneltest.Options{Grants: grants})
	root := p.CreateUser("root", true)
	owner := p.CreateUser("owner", false)
	node := p.EnrollNode("task-0533")
	node.MustHello(t)
	serverID, _ := p.CreateServer(p.Login(root), node.NodeID, owner.ID)
	cookie := p.Login(owner)
	w := &world{p: p, g: grants, nodeID: node.NodeID, serverID: serverID, owner: owner,
		subuserID: ids.New(ids.Subuser), member2: p.CreateUser("member", false),
		after: map[string]func(paneltest.User){}}
	requests := w.task0508StubRequests()
	for _, tc := range []struct {
		op     string
		status int
	}{
		{"sendServerCommand", http.StatusNoContent},
		{"getServerResources", http.StatusOK},
		{"getSubuser", http.StatusOK},
		{"updateServerDescription", http.StatusOK},
	} {
		t.Run(tc.op, func(t *testing.T) {
			rules := permissions.OperationRules(tc.op)
			if len(rules) != 1 {
				t.Fatalf("generated permission rules = %v, want one", rules)
			}
			grants.set(rules[0].Permission)
			if res := p.Do(requests[tc.op](cookie, owner)); res.Status != http.StatusForbidden || res.Code() != string(apierrors.Forbidden) {
				t.Fatalf("without %s: %d %s", rules[0].Permission, res.Status, res.Body)
			}
			grants.set("")
			req := requests[tc.op](cookie, owner)
			if tc.op == "sendServerCommand" {
				const line = "say task-0533 permission matrix"
				req.Body = map[string]string{"line": line}
				w.prepareConsoleMatrixResult(line)
				defer w.after[tc.op](owner)
			}
			if res := p.Do(req); res.Status != tc.status {
				t.Fatalf("with %s: %d %s, want %d", rules[0].Permission, res.Status, res.Body, tc.status)
			}
		})
	}
}

func (w *world) task0533Requests(requests map[string]func(string, paneltest.User) paneltest.Request) {
	path := "/api/client/servers/" + w.serverID
	requests["getServerResources"] = func(cookie string, _ paneltest.User) paneltest.Request {
		at := w.p.Clock.Now()
		w.exec(`INSERT INTO servers.resource_samples(server_id,sampled_at,sample)
			VALUES ($1,$2,jsonb_build_object('sampled_at',$2::timestamptz,'window_seconds',60,'disk_state','unknown','cpu_burst','unsupported'))
			ON CONFLICT (server_id) DO NOTHING`, w.serverID, at)
		return paneltest.Request{Method: http.MethodGet, Path: path + "/resources", Cookie: cookie}
	}
	requests["getSubuser"] = func(cookie string, _ paneltest.User) paneltest.Request {
		w.keepMember2()
		return paneltest.Request{Method: http.MethodGet, Path: path + "/subusers/" + w.subuserID, Cookie: cookie}
	}
	requests["updateServerDescription"] = func(cookie string, _ paneltest.User) paneltest.Request {
		w.resetRates()
		w.n++
		return paneltest.Request{Method: http.MethodPatch, Path: path + "/settings/description", Cookie: cookie,
			Body: map[string]string{"description": fmt.Sprintf("Matrix description %d", w.n)}}
	}
	requests["sendServerCommand"] = func(cookie string, _ paneltest.User) paneltest.Request {
		w.n++
		line := fmt.Sprintf("say matrix-%d", w.n)
		if w.fetchURL != "" && cookie != "" {
			w.prepareConsoleMatrixResult(line)
		}
		return paneltest.Request{Method: http.MethodPost, Path: path + "/command", Cookie: cookie,
			Body: map[string]string{"line": line}}
	}
}

// The permission matrix runs without queue workers. Supply a successful
// daemon result at the transaction boundary; the server HTTP test drives the
// actual outbox delivery over NodeLink.
func (w *world) prepareConsoleMatrixResult(line string) {
	w.resetBackupConflicts()
	w.installDone()
	w.exec(`UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1`, w.serverID)
	w.p.App.Servers.SetBeforeCommit(func(ctx context.Context, tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `SELECT id FROM servers.commands WHERE server_id=$1 AND console_line=$2`, w.serverID, line).Scan(&id); err != nil {
			return err
		}
		result := paneltest.ResultMsg(id, "")
		result.Console = &daemonv1.ConsoleCommandOutcome{State: daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN, BytesWritten: 1}
		_, err := w.p.App.Servers.ApplyResult(ctx, tx, w.nodeID, result)
		return err
	})
	w.after["sendServerCommand"] = func(paneltest.User) {
		w.p.App.Servers.SetBeforeCommit(nil)
		w.exec(`UPDATE servers.servers SET runtime_state = 'offline' WHERE id = $1`, w.serverID)
	}
}
