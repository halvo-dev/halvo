package httpapi_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/admin"
	adminhttp "github.com/halvo/halvo/internal/panel/admin/http"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/auth/totp"
	"github.com/halvo/halvo/internal/panel/auth/webauthntest"
	"github.com/halvo/halvo/internal/panel/authz"
	backupshttp "github.com/halvo/halvo/internal/panel/backups/http"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	platformhttp "github.com/halvo/halvo/internal/panel/platform/http"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	servershttp "github.com/halvo/halvo/internal/panel/servers/http"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// minusGrants is the M1 grant model with one permission removed (the fake
// grant sets of AC-35).
type minusGrants struct {
	mu      sync.Mutex
	removed permissions.Permission
}

func (g *minusGrants) set(p permissions.Permission) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.removed = p
}

func (g *minusGrants) Grants(ctx context.Context, s authz.Subject, r authz.Resource) ([]permissions.Permission, error) {
	held, err := authz.M1Grants{}.Grants(ctx, s, r)
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.DeleteFunc(held, func(p permissions.Permission) bool { return p == g.removed }), err
}

type world struct {
	p        *paneltest.Panel
	g        *minusGrants
	nodeID   string
	serverID string
	owner    paneltest.User
	root     paneltest.User
	eggID    string
	fetchURL string
	n        int
	// allocID is the matrix server's primary allocation (SPEC-0005,
	// TASK-0043); subuserID the membership of member2 that updateSubuser
	// changes, member the user whose fresh membership deleteSubuser
	// removes (TASK-0047).
	allocID, subuserID string
	allocPort          int
	member, member2    paneltest.User
	invites            int
	// victimID is the server deleteServer deletes (TASK-0048); every call
	// revives it, so the matrix server itself is never deleted.
	victimID string
	// authMail is the auth mail queue of the token flows (SPEC-0008,
	// TASK-0069): the matrix reads the mailed tokens from it.
	authMail *authfake.Mailer
	// SPEC-0009 (TASK-0150): after runs once an operation's request is
	// done (the factor rows a call left behind are removed again);
	// setupPolicy makes the next logins mfa_setup_required.
	after       map[string]func(paneltest.User)
	setupPolicy atomic.Bool
	// SPEC-0009 (TASK-0082): the software authenticator of the passkey
	// rows.
	pk *webauthntest.Authenticator
	// SPEC-0009 (TASK-0083): the providers of the identity rows (GitHub:
	// no outbound call at the start) and the providers the matrix created.
	idpLogin, idpUnlink, idpUpdate string
	idpFixtures                    map[string]bool
	// SPEC-0010 (TASK-0091): the role getRole and updateRole act on and
	// the counter of fresh role names and descriptions.
	roleID string
	roleN  int
	// powerNodeID is the node sendNodePowerAction acts on (TASK-0537): every
	// server of it must be ready and needs the caller's power grant. It speaks
	// v1.13 for the daemon settings (TASK-0539).
	powerNodeID string
}

// reviveVictim takes the victim out of its deletion state again (its open
// DeleteServer commands are dropped), so every deleteServer call starts
// from a normal server.
func (w *world) reviveVictim() {
	ctx := context.Background()
	if _, err := w.p.Pool.Exec(ctx, `UPDATE servers.servers SET deletion_state = NULL, deletion_error_code = NULL WHERE id = $1`, w.victimID); err != nil {
		w.p.T.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE servers.commands SET status = 'failed', error_code = 'command_expired'
		WHERE server_id = $1 AND action = 'delete' AND status IN ('pending', 'sent', 'accepted')`, w.victimID); err != nil {
		w.p.T.Fatal(err)
	}
}

// settleStarts resolves the matrix server's open starts and restarts and
// their holds (one unresolved start at a time, D59/D66, has its own tests).
func (w *world) settleStarts() {
	ctx := context.Background()
	if _, err := w.p.Pool.Exec(ctx, `UPDATE servers.commands SET status = 'failed', error_code = 'start_canceled'
		WHERE server_id = $1 AND action IN ('start', 'restart') AND status IN ('pending', 'sent', 'accepted')`, w.serverID); err != nil {
		w.p.T.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.allocations SET hold_server_id = NULL, hold_state = NULL, hold_command_id = NULL,
		hold_container_id = NULL, hold_generation = NULL WHERE hold_server_id = $1`, w.serverID); err != nil {
		w.p.T.Fatal(err)
	}
}

// resetRates clears the rate counters (the client update limits have their
// own tests).
func (w *world) resetRates() {
	if _, err := w.p.Pool.Exec(context.Background(), "DELETE FROM platform.rate_counters"); err != nil {
		w.p.T.Fatal(err)
	}
}

// keepMember2 makes sure the membership the matrix updates exists.
func (w *world) keepMember2() {
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
		VALUES ($1, $2, $3, '{server.console.read}', now(), now()) ON CONFLICT (server_id, user_id) DO NOTHING`,
		w.subuserID, w.serverID, w.member2.ID); err != nil {
		w.p.T.Fatal(err)
	}
}

// freshMembership gives member a new membership on the matrix server and
// returns its ID (deleteSubuser removes one per call).
func (w *world) freshMembership() string {
	id := ids.New(ids.Subuser)
	if _, err := w.p.Pool.Exec(context.Background(), `DELETE FROM authz.subusers WHERE server_id = $1 AND user_id = $2;`,
		w.serverID, w.member.ID); err != nil {
		w.p.T.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
		VALUES ($1, $2, $3, '{}', now(), now())`, id, w.serverID, w.member.ID); err != nil {
		w.p.T.Fatal(err)
	}
	return id
}

// freshInvite returns an email no account has and resets what limits a
// create (the budgets of D52 and the 50 memberships of D18 have their own
// tests).
func (w *world) freshInvite() string {
	w.invites++
	if _, err := w.p.Pool.Exec(context.Background(), `DELETE FROM platform.rate_buckets;
		DELETE FROM authz.subusers WHERE server_id = '`+w.serverID+`' AND user_id NOT IN ('`+w.member.ID+`', '`+w.member2.ID+`')`); err != nil {
		w.p.T.Fatal(err)
	}
	return fmt.Sprintf("friend-%d@example.com", w.invites)
}

// freeAlloc inserts a free allocation of the matrix node (fixtures of the
// node allocation operations); with server set it is assigned to it.
func (w *world) freeAlloc(server string) string {
	w.allocPort++
	id := ids.New(ids.Alloc)
	var srv *string
	if server != "" {
		srv = &server
	}
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO infra.allocations (id, node_id, ip, port, server_id, created_at)
		VALUES ($1, $2, '10.20.0.1', $3, $4, now())`, id, w.nodeID, 20000+w.allocPort, srv); err != nil {
		w.p.T.Fatal(err)
	}
	return id
}

// movableAlloc leaves exactly one free allocation on the address from and
// none on to, so moving the address always changes something.
func (w *world) movableAlloc(from, to string) {
	if _, err := w.p.Pool.Exec(context.Background(), `DELETE FROM infra.allocations WHERE node_id = $1 AND ip = ANY($2)`, w.nodeID, []string{from, to}); err != nil {
		w.p.T.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO infra.allocations (id, node_id, ip, port, created_at)
		VALUES ($1, $2, $3, 25565, now())`, ids.New(ids.Alloc), w.nodeID, from); err != nil {
		w.p.T.Fatal(err)
	}
}

// powerNode enrolls the node of sendNodePowerAction. With an owner it gets
// one ready server.
func (w *world) powerNode(rootCookie, owner string) {
	d := w.p.EnrollNode("matrix-power")
	d.Contract = infra.DaemonSettingsContractVersion
	d.MustHello(w.p.T)
	w.powerNodeID = d.NodeID
	if owner == "" {
		return
	}
	id, _ := w.p.CreateServer(rootCookie, d.NodeID, owner)
	if _, err := w.p.Pool.Exec(context.Background(), `UPDATE servers.servers SET provisioning = 'ready', install_state = 'succeeded',
		runtime_state = 'offline' WHERE id = $1`, id); err != nil {
		w.p.T.Fatal(err)
	}
}

// extras releases every allocation of the matrix server except its primary
// (so client additions stay below the limit) and resets the rate counters.
func (w *world) extras() []string {
	ctx := context.Background()
	rows, err := w.p.Pool.Query(ctx, "SELECT id FROM infra.allocations WHERE server_id = $1 AND id <> $2 ORDER BY id", w.serverID, w.allocID)
	if err != nil {
		w.p.T.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			w.p.T.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func (w *world) releaseExtras() {
	if _, err := w.p.Pool.Exec(context.Background(), `UPDATE infra.allocations SET server_id = NULL, notes = NULL,
		hold_server_id = NULL, hold_state = NULL, hold_command_id = NULL, hold_container_id = NULL, hold_generation = NULL
		WHERE server_id = $1 AND id <> $2`, w.serverID, w.allocID); err != nil {
		w.p.T.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(context.Background(), "DELETE FROM platform.rate_counters"); err != nil {
		w.p.T.Fatal(err)
	}
}

// fixture runs fn with the full grant set (fixtures are created as root
// even while the matrix removes a permission) and restores the removal.
func (w *world) fixture(fn func()) {
	w.g.mu.Lock()
	removed := w.g.removed
	w.g.removed = ""
	w.g.mu.Unlock()
	defer w.g.set(removed)
	fn()
}

// freshEgg creates an egg (with an update URL) for operations that change
// or delete it.
func (w *world) freshEgg() string {
	var id string
	w.fixture(func() {
		id = w.p.CreateEgg(w.root, format.TestServer()).ID
		if _, err := w.p.Pool.Exec(context.Background(), `UPDATE eggs.eggs SET source_format = 'PTDL_v2', source_sha256 = repeat('a', 64),
			source_imported_at = now(), source_update_url = $2 WHERE id = $1`, id, w.fetchURL); err != nil {
			w.p.T.Fatal(err)
		}
	})
	return id
}

// resetImports clears previews and rate counters so the matrix never hits
// the import limits (they have their own tests).
func (w *world) resetImports() {
	if _, err := w.p.Pool.Exec(context.Background(), "DELETE FROM eggs.import_previews; DELETE FROM platform.rate_counters"); err != nil {
		w.p.T.Fatal(err)
	}
}

// freshPreview creates an import preview of the root admin.
func (w *world) freshPreview() string {
	w.resetImports()
	var id string
	w.fixture(func() {
		canon, _ := format.Canonical(format.TestServer())
		pv, err := w.p.App.Eggs.ImportContent(context.Background(), paneltest.Subject(w.root), canon)
		if err != nil {
			w.p.T.Fatal(err)
		}
		id = pv.ID
	})
	return id
}

// openResources settles every resource update of the matrix server (so a
// new one is not fenced) and returns its generation.
func (w *world) openResources() int64 {
	ctx := context.Background()
	if _, err := w.p.Pool.Exec(ctx, `UPDATE servers.resource_updates SET state = 'applied' WHERE server_id = $1 AND state IN ('pending', 'uncertain')`, w.serverID); err != nil {
		w.p.T.Fatal(err)
	}
	var gen int64
	if err := w.p.Pool.QueryRow(ctx, "SELECT config_generation FROM servers.servers WHERE id = $1", w.serverID).Scan(&gen); err != nil {
		w.p.T.Fatal(err)
	}
	return gen
}

// installDone lets power and reinstall pass the install gate again.
func (w *world) installDone() {
	if _, err := w.p.Pool.Exec(context.Background(), "UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1", w.serverID); err != nil {
		w.p.T.Fatal(err)
	}
}

func eggBody() map[string]any {
	var def map[string]any
	canon, _ := format.Canonical(format.TestServer())
	_ = json.Unmarshal(canon, &def)
	return def
}

func ruleKey(r permissions.Rule) string {
	if r.WhenPresent {
		return r.OperationID + ":" + r.Field + ":present"
	}
	if r.Value != "" {
		return r.OperationID + ":" + r.Value
	}
	return r.OperationID
}

// requests builds one request per operation (by-field rows expanded); the
// matrix fails if an operation of the generated table has no entry.
func (w *world) requests() map[string]func(cookie string, u paneltest.User) paneltest.Request {
	srv := "/api/client/servers/" + w.serverID
	admin := "/api/application/servers/" + w.serverID
	node := "/api/application/nodes/" + w.nodeID
	alloc, sub := w.allocID, w.subuserID
	requests := map[string]func(string, paneltest.User) paneltest.Request{
		// SPEC-0004 operations (TASK-0033 replaced the TASK-0030 stubs).
		"updateServerResources": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + w.serverID + "/resources", Cookie: c,
				Body: map[string]any{"expected_generation": w.openResources(), "cpu": nil, "jvm": nil, "confirm_unlimited_cpu_contention": false,
					"limits": map[string]int{"memory_mib": 128, "cpu_percent": 10, "disk_mib": 256}}}
		},
		"updateNodeSettings": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + w.nodeID, Cookie: c,
				Body: map[string]any{"disk_overallocation_percent": 0, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil}}
		},
		"createConsoleToken": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: srv + "/console-token", Cookie: c}
		},
		"createEnrollmentToken": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + w.nodeID + "/enrollment-token", Cookie: c}
		},
		"createNode": func(c string, _ paneltest.User) paneltest.Request {
			w.n++
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: c,
				Body: map[string]string{"name": fmt.Sprintf("matrix-%d", w.n), "public_url": "https://n.example"}}
		},
		"createServer:from_backup_id:present": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: c, Body: map[string]any{"name": "from backup", "node_id": w.nodeID, "egg": "halvo-test-server", "from_backup_id": w.operationBackup(), "limits": map[string]int{"memory_mib": 128, "cpu_percent": 10, "disk_mib": 256}}}
		},
		"createServer": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: c, Body: map[string]any{
				"name": "m", "node_id": w.nodeID, "egg": "halvo-test-server", "owner_id": w.owner.ID,
				"limits": map[string]int{"memory_mib": 128, "cpu_percent": 10, "disk_mib": 256}}}
		},
		"getHealth": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/health", Cookie: c}
		},
		"getNode": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + w.nodeID, Cookie: c}
		},
		"getServer": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: srv, Cookie: c}
		},
		"getServerResourceHistory": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: srv + "/resources/history?range=1h", Cookie: c}
		},
		"getAdminServerResourceHistory": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + w.serverID + "/resources/history?range=1h", Cookie: c}
		},
		"getSession": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/session", Cookie: c}
		},
		"listDeployableNodes": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: "GET", Path: "/api/application/nodes/deployable", Cookie: c}
		},
		"listNodes": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes", Cookie: c}
		},
		"listServers": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers?limit=100", Cookie: c}
		},
		"login": func(_ string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login",
				Body: map[string]string{"identifier": u.Username, "password": u.Password}}
		},
		"logout": func(_ string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/logout", Cookie: w.p.Login(u)}
		},
		"powerServer:start": func(c string, _ paneltest.User) paneltest.Request {
			w.installDone()
			w.settleStarts()
			return paneltest.Request{Method: http.MethodPost, Path: srv + "/power", Cookie: c, Body: map[string]string{"action": "start"}}
		},
		"powerServer:stop": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: srv + "/power", Cookie: c, Body: map[string]string{"action": "stop"}}
		},
		// SPEC-0005 power values (D31, TASK-0048).
		"powerServer:restart": func(c string, _ paneltest.User) paneltest.Request {
			w.installDone()
			w.settleStarts()
			return paneltest.Request{Method: http.MethodPost, Path: srv + "/power", Cookie: c, Body: map[string]string{"action": "restart"}}
		},
		"powerServer:kill": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: srv + "/power", Cookie: c, Body: map[string]string{"action": "kill"}}
		},
		// SPEC-0005 node allocations (TASK-0043).
		"listNodeAllocations": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: node + "/allocations?limit=500", Cookie: c}
		},
		"createNodeAllocations": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: node + "/allocations", Cookie: c,
				Body: map[string]any{"ip": "127.0.0.2", "ports": []string{"25565-25570"}, "alias": nil}}
		},
		"updateNodeAllocation": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: node + "/allocations/" + alloc, Cookie: c, Body: map[string]any{"alias": "play"}}
		},
		"bulkUpdateNodeAllocationIP": func(c string, _ paneltest.User) paneltest.Request {
			w.movableAlloc("127.0.0.250", "127.0.0.251")
			return paneltest.Request{Method: http.MethodPatch, Path: node + "/allocations/ip", Cookie: c,
				Body: map[string]any{"old_ip": "127.0.0.250", "new_ip": "127.0.0.251"}}
		},
		"getNodeDaemonSettings": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + w.powerNodeID + "/daemon-settings", Cookie: c}
		},
		"updateNodeDaemonSettings": func(c string, _ paneltest.User) paneltest.Request {
			w.n++
			return paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + w.powerNodeID + "/daemon-settings", Cookie: c,
				Body: map[string]any{"log_max_file": w.n%10 + 1}}
		},
		"sendNodePowerAction": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + w.powerNodeID + "/power", Cookie: c, Body: map[string]any{"action": "stop"}}
		},
		"deleteNodeAllocation": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodDelete, Path: node + "/allocations/" + w.freeAlloc(""), Cookie: c}
		},
		"bulkDeleteNodeAllocations": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: node + "/allocations/delete", Cookie: c,
				Body: map[string]any{"ids": []string{w.freeAlloc("")}, "ip": nil}}
		},
		"listAdminServers": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers?query=m&limit=100", Cookie: c}
		},
		"updateServerDetails": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: admin + "/details", Cookie: c, Body: map[string]any{"name": "renamed"}}
		},
		"updateServerAllocations": func(c string, _ paneltest.User) paneltest.Request {
			remove := w.extras()
			if remove == nil {
				remove = []string{}
			}
			return paneltest.Request{Method: http.MethodPatch, Path: admin + "/allocations", Cookie: c,
				Body: map[string]any{"expected_generation": w.openResources(), "add_ids": []string{w.freeAlloc("")}, "remove_ids": remove}}
		},
		"updateAdminServerStartup": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: admin + "/startup", Cookie: c,
				Body: map[string]any{"expected_generation": w.openResources(), "variables": map[string]string{"HALVO_TEST_GREETING": "hi"}}}
		},
		"setServerSuspension": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: admin + "/suspension", Cookie: c, Body: map[string]any{"suspended": false}}
		},
		"setServerInstallState": func(c string, _ paneltest.User) paneltest.Request {
			w.installDone()
			return paneltest.Request{Method: http.MethodPost, Path: admin + "/install-state", Cookie: c, Body: map[string]any{"installed": true}}
		},
		"deleteServer": func(c string, _ paneltest.User) paneltest.Request {
			w.reviveVictim()
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/application/servers/" + w.victimID + "?force=false", Cookie: c}
		},
		"listUsers": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/users?query=ow&limit=100", Cookie: c}
		},
		"listServerAllocations": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: srv + "/allocations", Cookie: c}
		},
		"createServerAllocation": func(c string, _ paneltest.User) paneltest.Request {
			w.releaseExtras()
			return paneltest.Request{Method: http.MethodPost, Path: srv + "/allocations", Cookie: c}
		},
		"updateServerAllocation": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: srv + "/allocations/" + alloc, Cookie: c, Body: map[string]any{"notes": "lobby"}}
		},
		"setPrimaryServerAllocation": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: srv + "/allocations/" + alloc + "/primary", Cookie: c}
		},
		"deleteServerAllocation": func(c string, _ paneltest.User) paneltest.Request {
			w.releaseExtras()
			return paneltest.Request{Method: http.MethodDelete, Path: srv + "/allocations/" + w.freeAlloc(w.serverID), Cookie: c}
		},
		"listSubusers": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: srv + "/subusers", Cookie: c}
		},
		"createSubuser": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: srv + "/subusers", Cookie: c,
				Body: map[string]any{"email": w.freshInvite(), "permissions": []string{"server.console.read"}}}
		},
		"updateSubuser": func(c string, _ paneltest.User) paneltest.Request {
			w.keepMember2()
			return paneltest.Request{Method: http.MethodPatch, Path: srv + "/subusers/" + sub, Cookie: c,
				Body: map[string]any{"permissions": []string{"server.console.read"}}}
		},
		"deleteSubuser": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodDelete, Path: srv + "/subusers/" + w.freshMembership(), Cookie: c}
		},
		"getServerStartup": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: srv + "/startup", Cookie: c}
		},
		"updateServerStartup": func(c string, _ paneltest.User) paneltest.Request {
			w.resetRates()
			return paneltest.Request{Method: http.MethodPatch, Path: srv + "/startup", Cookie: c, Body: map[string]any{"variables": map[string]string{}}}
		},
		"updateServerSettings": func(c string, _ paneltest.User) paneltest.Request {
			w.resetRates()
			return paneltest.Request{Method: http.MethodPatch, Path: srv + "/settings", Cookie: c, Body: map[string]any{"name": "renamed"}}
		},
		"reinstallClientServer": func(c string, _ paneltest.User) paneltest.Request {
			w.installDone()
			return paneltest.Request{Method: http.MethodPost, Path: srv + "/reinstall", Cookie: c}
		},
		// SPEC-0002 operations (the TASK-0016 stubs are replaced, AC-15).
		"listEggs": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/eggs", Cookie: c}
		},
		"createEgg": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/eggs", Cookie: c, Body: map[string]any{"definition": eggBody()}}
		},
		"getEgg": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/eggs/" + w.eggID, Cookie: c}
		},
		"updateEgg": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPut, Path: "/api/application/eggs/" + w.freshEgg(), Cookie: c,
				Body: map[string]any{"expected_version": 1, "definition": eggBody()}}
		},
		"deleteEgg": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/application/eggs/" + w.freshEgg(), Cookie: c}
		},
		"refreshEgg": func(c string, _ paneltest.User) paneltest.Request {
			id := w.freshEgg()
			w.resetImports()
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/eggs/" + id + "/refresh", Cookie: c}
		},
		// TASK-0570: an egg that differs from its source, so it is updated.
		"applyEggUpdates": func(c string, _ paneltest.User) paneltest.Request {
			id := w.freshEgg()
			w.resetImports()
			w.exec(`UPDATE eggs.eggs SET definition = jsonb_set(definition, '{name}', '"Old"') WHERE id = $1`, id)
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/egg-updates", Cookie: c,
				Body: map[string]any{"egg_ids": []string{id}}}
		},
		"createEggImport": func(c string, _ paneltest.User) paneltest.Request {
			w.resetImports()
			canon, _ := format.Canonical(format.TestServer())
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/egg-imports", Cookie: c,
				Body: map[string]any{"source_kind": "content", "content": string(canon), "url": nil}}
		},
		"getEggImport": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/egg-imports/" + w.freshPreview(), Cookie: c}
		},
		"confirmEggImport": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/egg-imports/" + w.freshPreview() + "/confirm", Cookie: c,
				Body: map[string]any{"target_egg_id": nil, "expected_version": nil, "definition": nil}}
		},
		"getAdminServer": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + w.serverID, Cookie: c}
		},
		"reinstallServer": func(c string, _ paneltest.User) paneltest.Request {
			w.installDone()
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.serverID + "/reinstall", Cookie: c}
		},
		// SPEC-0003 operations (AC-35). The write rule of createFilesToken
		// (D18) has its own test (TestFilesTokenWriteRule): removing one write
		// permission leaves the others, so write is still allowed here.
		"createFilesToken": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: srv + "/files-token", Cookie: c, Body: map[string]string{"access": "write"}}
		},
		"getSftpDetails": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: srv + "/sftp", Cookie: c}
		},
		"changePassword": func(c string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: c,
				Body: map[string]string{"current_password": u.Password, "new_password": nextPassword(u.Password)}}
		},
	}
	for key, fn := range w.backupRequests() {
		requests[key] = fn
	}
	for key, fn := range w.scheduleRequests() {
		requests[key] = fn
	}
	for key, fn := range w.databaseRequests() {
		requests[key] = fn
	}
	for key, fn := range w.activityRequests() {
		requests[key] = fn
	}
	for key, fn := range w.mailRequests() {
		requests[key] = fn
	}
	for key, fn := range w.authFlowRequests() {
		requests[key] = fn
	}
	for key, fn := range w.webhookRequests() {
		requests[key] = fn
	}
	for key, fn := range w.spec0009StubRequests() {
		requests[key] = fn
	}
	for key, fn := range w.spec0010StubRequests() {
		requests[key] = fn
	}
	for key, fn := range w.spec0011StubRequests() {
		requests[key] = fn
	}
	// SPEC-0011 (TASK-0105): the transfer operations.
	for key, fn := range w.transferRequests() {
		requests[key] = fn
	}
	// SPEC-0011 (TASK-0106): the mount operations.
	for key, fn := range w.mountRequests() {
		requests[key] = fn
	}
	// SPEC-0012 (TASK-0114): the update operations.
	for key, fn := range w.updateRequests() {
		requests[key] = fn
	}
	for key, fn := range w.spec0012StubRequests() {
		requests[key] = fn
	}
	// SPEC-0012 (TASK-0116): setup, egg index and mail status.
	for key, fn := range w.task0116Requests() {
		requests[key] = fn
	}
	for key, fn := range w.spec0013StubRequests() {
		requests[key] = fn
	}
	// SPEC-0013 (TASK-0123): notifications and banners.
	for key, fn := range w.notificationRequests() {
		requests[key] = fn
	}
	// SPEC-0014 (TASK-0136): install-log token and node stats.
	for key, fn := range w.spec0014Requests() {
		requests[key] = fn
	}
	// SPEC-0015 D36–D41 (TASK-0450): the wow contract stubs.
	for key, fn := range w.safetyBackupRequests() {
		requests[key] = fn
	}
	for key, fn := range w.spec0015WowStubRequests() {
		requests[key] = fn
	}
	for key, fn := range w.task0508StubRequests() {
		requests[key] = fn
	}
	for key, fn := range w.task0509LookupRequests() {
		requests[key] = fn
	}
	for key, fn := range w.task0545Requests() {
		requests[key] = fn
	}
	w.exec("UPDATE auth.users SET external_id = 'billing-123' WHERE id = $1", w.owner.ID)
	w.exec("UPDATE servers.servers SET external_id = 'billing-123' WHERE id = $1", w.serverID)
	for key, fn := range w.integrationRequests() {
		requests[key] = fn
	}
	for key, fn := range w.avatarRequests() {
		requests[key] = fn
	}
	for key, fn := range w.nodeOperationRequests() {
		requests[key] = fn
	}
	for key, fn := range w.nodeIdentityRequests() {
		requests[key] = fn
	}
	// ADR-0048 §1 (TASK-0569): egg export and duplicate.
	for key, fn := range w.eggExportRequests() {
		requests[key] = fn
	}
	for key, fn := range w.iconRequests() {
		requests[key] = fn
	}
	for key, fn := range w.roleRequests() {
		requests[key] = fn
	}
	for key, fn := range w.healthLogRequests() {
		requests[key] = fn
	}
	for key, fn := range w.task0218Requests() {
		requests[key] = fn
	}
	for key, fn := range w.task0222Requests() {
		requests[key] = fn
	}
	for key, fn := range w.adminUserRequests() {
		requests[key] = fn
	}
	for key, fn := range w.loginStateRequests() {
		requests[key] = fn
	}
	for key, fn := range w.mfaRequests() {
		requests[key] = fn
	}
	for key, fn := range w.passkeyRequests() {
		requests[key] = fn
	}
	for key, fn := range w.identityRequests() {
		requests[key] = fn
	}
	for key, fn := range w.apiKeyRequests() {
		requests[key] = fn
	}
	for key, fn := range w.accountRequests() {
		requests[key] = fn
	}
	for key, fn := range w.sshKeyRequests() {
		requests[key] = fn
	}
	for key, fn := range w.captchaRequests() {
		requests[key] = fn
	}
	return requests

}

// nextPassword alternates a user's password between two values, so the
// matrix can change it on every run without growing it.
func nextPassword(p string) string {
	if base, ok := strings.CutSuffix(p, " changed"); ok {
		return base
	}
	return p + " changed"
}

// sessionCookie returns the session cookie a response sets.
func sessionCookie(res paneltest.Response) string {
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == authhttp.CookieName {
			return c.Value
		}
	}
	return ""
}

// expect returns the expected outcome ("allow", 403 or 404) of rule for a
// subject (root, owner, stranger) with one permission removed.
func expect(rule permissions.Rule, who string, removed permissions.Permission) string {
	if old, pending := spec0010PendingReadOperations[rule.OperationID]; pending {
		rule.Permission = old // the handler still checks the manage key (TASK-0092)
	}
	if rule.WhenPresent {
		if who != "root" || removed == permissions.AdminServersCreate || removed == permissions.AdminBackupsManage {
			return "403"
		}
		return "allow"
	}
	if rule.OperationID == "restoreAdminBackup" && removed == permissions.AdminServersRead && who == "root" {
		return "403"
	}
	// SPEC-0011 (TASK-0106): setServerMounts needs admin.servers.read on the
	// server's node as well as admin.mounts.manage.
	if rule.OperationID == "setServerMounts" && removed == permissions.AdminServersRead && who == "root" {
		return "403"
	}
	// TASK-0537: sendNodePowerAction needs the action's grant on every server
	// of the node as well.
	if rule.OperationID == "sendNodePowerAction" && (removed == permissions.ServerPowerStop || removed == permissions.ServerDetailsRead) {
		return "403"
	}
	// TASK-0545: setAdminUserServersSuspension needs admin.servers.suspend on
	// the node of every server of the user as well.
	if rule.OperationID == "setAdminUserServersSuspension" && removed == permissions.AdminServersSuspend {
		return "403"
	}
	// SPEC-0012 (TASK-0114): startNodeUpdates needs admin.nodes.read on
	// every listed node (404 for the whole request otherwise).
	if rule.OperationID == "startNodeUpdates" && removed == permissions.AdminNodesRead && who == "root" {
		return "404"
	}
	if rule.OperationID == "getAdminDashboard" && who != "root" {
		return "403" // SPEC-0010 D31 (TASK-0093): no admin grant at all
	}
	if rule.OperationID == "createApplicationApiKey" && removed == matrixApplicationKeyScope {
		return "403"
	}
	// TASK-0546: the generated matrix sends an empty upload and runs GET
	// after DELETE. The font lifecycle has its own successful upload test.
	switch rule.OperationID {
	case "getAccountConsoleFont":
		return "404"
	case "uploadAccountConsoleFont":
		return "status 422"
	}
	if rule.None {
		return "allow"
	}
	// SPEC-0014 D60 (TASK-0136): createInstallLogToken is a client route
	// gated by an admin permission: a caller who cannot see the server gets
	// 404, one who sees it without admin.servers.install_log 403. The root
	// admin also sees it through admin.servers.read on the node.
	if rule.OperationID == "createInstallLogToken" {
		switch {
		case who == "stranger" || (who == "owner" && removed == permissions.ServerDetailsRead):
			return "404"
		case who == "root" && removed != rule.Permission:
			return "allow"
		}
		return "403"
	}
	d, _ := permissions.Describe(rule.Permission)
	if d.Scope == permissions.AdminScope {
		if who == "root" && removed != rule.Permission {
			return admitted(rule)
		}
		return "403"
	}
	if rule.OperationID == "listServers" {
		return "allow" // per item: the list answers 200 and filters
	}
	// Server scope: the owner and the root admin see the server.
	if who == "stranger" {
		return "404"
	}
	if removed == permissions.ServerDetailsRead {
		return "404"
	}
	if removed == rule.Permission {
		if rule.OperationID == "createConsoleToken" || rule.OperationID == "createConsoleLogToken" {
			return "404" // the contract: this operation never returns 403
		}
		return "403"
	}
	if rule.OperationID == "restoreBackupWithSafetyBackup" && removed == permissions.ServerBackupsCreate {
		return "403"
	}
	if (rule.OperationID == "createScheduleTask" || rule.OperationID == "updateScheduleTask") && removed == permissions.ServerPowerStop {
		return "403"
	}
	return "allow"
}

func outcome(status int) string {
	switch {
	case status >= 200 && status < 300:
		return "allow"
	case status == http.StatusForbidden:
		return "403"
	case status == http.StatusNotFound:
		return "404"
	default:
		return fmt.Sprintf("status %d", status)
	}
}

// discardCreatedServer removes only the throwaway result of a matrix create.
// Otherwise adding permission rows eventually exhausts the node's 100 slots,
// making unrelated quota refusals obscure the authorization being tested.
func (w *world) discardCreatedServer(res paneltest.Response) {
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body, &created); err != nil || !ids.Valid(ids.Server, created.ID) || created.ID == w.serverID || created.ID == w.victimID {
		w.p.T.Fatalf("invalid throwaway server response: %s", res.Body)
	}
	ctx := context.Background()
	tx, err := w.p.Pool.Begin(ctx)
	if err != nil {
		w.p.T.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, query := range []string{
		`DELETE FROM backups.restores WHERE server_id=$1`,
		`UPDATE servers.servers SET last_command_id=NULL WHERE id=$1`,
		`DELETE FROM servers.commands WHERE server_id=$1`,
		`DELETE FROM servers.servers WHERE id=$1`,
	} {
		if _, err := tx.Exec(ctx, query, created.ID); err != nil {
			w.p.T.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		w.p.T.Fatal(err)
	}
}

// AC-35, S-01, P-PERM-04: a matrix generated from gen/permissions (by-field
// rows expanded) calls every operation as root admin, owner and unrelated
// user, with fake grant sets that remove one permission at a time.
//
// TASK-0182: the removal passes are split over permissionMatrixShards
// independent worlds (each its own panel, database and fixtures) that run
// at once; within a shard the passes and rows run serially in their original order,
// so a row only ever sees state of its own shard's earlier rows. The
// events every shard observed are checked together at the end.
// AC: SPEC-0001 AC-35
// AC: SPEC-0006 AC-27
// AC: SPEC-0006 AC-39
// The former schedule/database and activity/mail/webhook stubs now have real
// handlers. The generated matrix still reaches every route through app.New.
// AC: SPEC-0007 AC-27
// AC: SPEC-0008 AC-24
func TestPermissionMatrix(t *testing.T) {
	removals := append([]permissions.Permission{""}, permissions.All()...)
	observed := operationEvents{}
	var mu sync.Mutex
	runShards(t, removals, permissionMatrixShards, func(t *testing.T, shard int, passes []permissions.Permission) {
		local := operationEvents{}
		defer func() {
			mu.Lock()
			defer mu.Unlock()
			observed.merge(local)
		}()
		// The session-less pass runs once, in shard 0 after its passes.
		permissionMatrixShard(t, passes, shard == 0, local)
	})
	observed.check(t)
}

// permissionMatrixShard is one world of TestPermissionMatrix: it runs the
// removal passes in removals (and, with unauthenticated, the session-less
// pass) and records the observed events into observed.
func permissionMatrixShard(t *testing.T, removals []permissions.Permission, unauthenticated bool, observed operationEvents) {
	g := &minusGrants{}
	web := paneltest.NewFakeWeb(t, matrixWeb(t))
	host := web.PublicHost()
	// SetupTLS: the setup routes see every matrix request as TLS (TASK-0116).
	p := paneltest.New(t, paneltest.Options{Grants: g, EggFetch: web.Config, Integrations: web.Config, SetupTLS: func(*http.Request) bool { return true }})
	root := p.CreateUser("root", true)
	owner := p.CreateUser("owner", false)
	stranger := p.CreateUser("stranger", false)
	sessions := map[string]string{"root": p.Login(root), "owner": p.Login(owner), "stranger": p.Login(stranger)}
	users := map[string]paneltest.User{"root": root, "owner": owner, "stranger": stranger}

	d := p.EnrollNode("matrix")
	d.MustHello(t)
	w := &world{p: p, g: g, nodeID: d.NodeID, owner: owner, root: root, fetchURL: "https://" + host + "/egg.json",
		subuserID: ids.New(ids.Subuser), member: p.CreateUser("member", false), member2: p.CreateUser("member2", false)}
	_, w.authMail = authfake.Install(p)
	w.installMfa()
	w.installPasskeys()
	w.installIdentities(stranger)
	w.eggID = w.freshEgg()
	w.serverID, _ = p.CreateServer(sessions["root"], d.NodeID, owner.ID)
	w.victimID, _ = p.CreateServer(sessions["root"], d.NodeID, owner.ID)
	w.powerNode(sessions["root"], owner.ID)
	// SPEC-0005 (TASK-0043): the server's primary allocation, a client
	// limit and the node's auto-allocation range.
	w.allocID = w.freeAlloc(w.serverID)
	if _, err := p.Pool.Exec(context.Background(), `UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline',
		primary_allocation_id = $2, allocation_limit = 100 WHERE id = $1`, w.serverID, w.allocID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET auto_allocation_enabled = true,
		auto_allocation_port_start = 30000, auto_allocation_port_end = 30100 WHERE id = $1`, d.NodeID); err != nil {
		t.Fatal(err)
	}
	if removals[0] != "" {
		w.seedAfterFullPass() // TASK-0182: a shard that does not start with the full grant set
	}

	reqs := w.requests()
	rules := permissions.Rules()
	seen := map[string]bool{}
	for _, r := range rules {
		if reqs[ruleKey(r)] == nil {
			t.Fatalf("operation %s is missing from the matrix", ruleKey(r))
		}
		seen[ruleKey(r)] = true
	}
	for k := range reqs {
		if !seen[k] {
			t.Fatalf("matrix entry %s is not in the generated operation table", k)
		}
	}

	for _, removed := range removals {
		// Read/update target fixtures from the previous pass are no longer
		// needed. Keep every default, node-bound and repository-bound target;
		// the real 1000-target quota must not depend on the matrix's row count.
		if _, err := p.Pool.Exec(context.Background(), `DELETE FROM backups.targets t WHERE NOT t.is_default
			AND NOT EXISTS (SELECT 1 FROM backups.repositories r WHERE r.target_id=t.id)
			AND NOT EXISTS (SELECT 1 FROM backups.target_nodes n WHERE n.target_id=t.id)`); err != nil {
			t.Fatal(err)
		}
		g.set(removed)
		for _, r := range rules {
			for _, who := range []string{"root", "owner", "stranger"} {
				switch r.OperationID {
				case "createBackup", "createBackupDownload", "restoreBackup", "restoreAdminBackup", "createBackupComparison", "restoreBackupWithSafetyBackup":
					w.resetBackupConflicts()
				}
				req := reqs[ruleKey(r)](sessions[who], users[who])
				before := activitytest.LastID(t, p.Pool)
				res := p.Do(req)
				observed.since(t, p.Pool, r.OperationID, before)
				if c := sessionCookie(res); c != "" && r.Authenticated && res.Status < 300 {
					// SPEC-0009 D62 (TASK-0081): sudo entry and the session
					// revocations rotate the caller's session.
					sessions[who] = c
				}
				if after := w.after[r.OperationID]; after != nil {
					after(users[who])
				}
				if spec0009StubbedOperations[r.OperationID] || spec0010StubbedOperations[r.OperationID] || spec0011StubbedOperations[r.OperationID] || spec0012StubbedOperations[r.OperationID] || spec0013StubbedOperations[r.OperationID] || spec0014StubbedOperations[r.OperationID] || spec0015WowStubbedOperations[r.OperationID] || task0508StubbedOperations[r.OperationID] {
					// SPEC-0009 D32, D37: reachable through the generated router,
					// 501 for every caller until the owner replaces the stub —
					// after the access decision of the caller's session (D38,
					// D82: sudo_required or root_session_required first).
					wantStatus, wantCode := http.StatusNotImplemented, string(apierrors.NotImplemented)
					if class, ok := permissions.OperationClass(r.OperationID); ok && r.Authenticated {
						sess, _, err := p.App.Auth.Authenticate(context.Background(), secret.New(req.Cookie))
						if err != nil {
							t.Fatalf("%s as %s: the matrix session is gone: %v", r.OperationID, who, err)
						}
						if aerr := auth.Admit(class, sess, p.Clock.Now()); aerr != nil {
							wantStatus, wantCode = http.StatusForbidden, string(problem.CodeOf(aerr))
						}
					}
					if res.Status != wantStatus || res.Code() != wantCode {
						t.Errorf("%s stub as %s: %d %s, want %d %s", r.OperationID, who, res.Status, res.Body, wantStatus, wantCode)
					}
					continue
				}
				if r.OperationID == "createServer" && res.Status == http.StatusCreated {
					w.discardCreatedServer(res)
				}
				if r.OperationID == "restoreBackup" || r.OperationID == "restoreAdminBackup" || r.OperationID == "restoreBackupWithSafetyBackup" {
					w.resetBackupConflicts()
				}
				if res.Code() == string(apierrors.FeatureUnavailable) {
					t.Errorf("%s still answers feature_unavailable (AC-15)", ruleKey(r))
				}
				want, got := expect(r, who, removed), outcome(res.Status)
				if res.Status == http.StatusFound && oauthRedirectOperations[r.OperationID] {
					got = "allow" // SPEC-0009 D63 (TASK-0083): the OAuth starts and the callback answer 302
				}
				if got != want {
					t.Errorf("%s as %s without %q: %s (%s), want %s", ruleKey(r), who, removed, got, res.Body, want)
				}
				if res.Code() == string(apierrors.NotImplemented) {
					// SPEC-0005 AC-25: every contract stub is gone (D58).
					t.Errorf("%s still answers not_implemented: %s", ruleKey(r), res.Body)
				}
				if r.OperationID == "changePassword" && res.Status == http.StatusNoContent {
					// The change ended every session of the user; the response
					// carries the caller's new one (SPEC-0003 § Behavior 6.1).
					u := users[who]
					u.Password = nextPassword(u.Password)
					users[who] = u
					if sessions[who] = sessionCookie(res); sessions[who] == "" {
						t.Fatalf("changePassword as %s set no new session cookie", who)
					}
				}
				if res.Status >= 400 {
					codes, _ := apierrors.OperationErrors(r.OperationID)
					if !slices.Contains(codes, apierrors.Code(res.Code())) {
						t.Errorf("%s answered %q, which is not in its x-halvo-errors %v", ruleKey(r), res.Code(), codes)
					}
				}
				if r.OperationID == "listServers" && res.Status == http.StatusOK {
					visible := strings.Contains(string(res.Body), w.serverID)
					if wantVisible := who == "owner" && removed != permissions.ServerDetailsRead; visible != wantVisible {
						t.Errorf("listServers as %s without %q: server visible=%v", who, removed, visible)
					}
				}
			}
		}
	}

	if !unauthenticated {
		return
	}
	// Without a session every authenticated operation is 401.
	g.set("")
	for _, r := range rules {
		if !r.Authenticated {
			continue
		}
		req := reqs[ruleKey(r)]("", users["root"])
		req.Cookie = ""
		if res := p.Do(req); res.Status != http.StatusUnauthorized || res.Code() != "unauthorized" {
			t.Errorf("%s without a session: %d %s", ruleKey(r), res.Status, res.Body)
		}
	}
}

// A failing body and no domain services prove the stub cannot parse a body,
// touch a database, check server state or enqueue work.
type backupUnreadBody struct{ t *testing.T }

func (b backupUnreadBody) Read([]byte) (int, error) {
	b.t.Error("handler read an unauthorized request body")
	return 0, io.ErrUnexpectedEOF
}
func (backupUnreadBody) Close() error { return nil }

func TestBackupHandlersAuthorizeBeforeReadingBody(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	h := reflect.ValueOf(backupshttp.New(slog.Default()).WithService(p.App.Backups))
	for _, id := range []string{"listBackups", "createBackup", "getBackup", "updateBackup", "deleteBackup", "restoreBackup", "createBackupDownload", "getBackupDownload", "cancelBackupDownload", "getBackupDescription", "updateAdminBackup", "deleteAdminBackup", "restoreAdminBackup", "forceFailBackup", "updateServerFeatureLimits", "createBackupComparison", "getBackupComparison", "restoreBackupWithSafetyBackup"} {
		t.Run(id, func(t *testing.T) {
			m := h.MethodByName(strings.ToUpper(id[:1]) + id[1:])
			if !m.IsValid() {
				t.Fatal("missing stub")
			}
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
			r.Body = backupUnreadBody{t}
			args := []reflect.Value{reflect.ValueOf(w), reflect.ValueOf(r)}
			for i := 2; i < m.Type().NumIn(); i++ {
				args = append(args, reflect.Zero(m.Type().In(i)))
			}
			m.Call(args)
			if (w.Code != 403 && w.Code != 404) || w.Header().Get("Content-Type") != "application/problem+json" {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}

// Backup create fields reject invalid values without domain changes. Node
// settings accept and persist the infrastructure extensions from TASK-0056.
func TestBackupCreateValidationAndNodeSettingsExtensions(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	d := p.EnrollNode("contract-existing")
	d.MustHello(t)
	p.CreateServer(cookie, d.NodeID, root.ID)
	snapshot := func() string {
		t.Helper()
		var out string
		err := p.Pool.QueryRow(context.Background(), `SELECT jsonb_build_object(
		 'servers', (SELECT jsonb_agg(to_jsonb(s) ORDER BY id) FROM servers.servers s),
		 'nodes', (SELECT jsonb_agg(to_jsonb(n) ORDER BY id) FROM infra.nodes n),
		 'commands', (SELECT jsonb_agg(to_jsonb(c) ORDER BY id) FROM servers.commands c),
		 'jobs', (SELECT jsonb_agg(to_jsonb(j) ORDER BY id) FROM river_job j))::text`).Scan(&out)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := snapshot()
	for _, field := range []string{"backup_limit", "from_backup_id", "database_limit"} {
		body := map[string]any{"name": "contract server", "node_id": d.NodeID, "egg": "halvo-test-server", "limits": map[string]int{"memory_mib": 128, "cpu_percent": 10, "disk_mib": 256}}
		switch field {
		case "database_limit":
			// SPEC-0007 D18: 0–100 (TestDatabaseLimitFeatureLimits covers valid values).
			body[field] = 101
		case "backup_limit":
			body[field] = 1001
		default:
			body[field] = nil
		}
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: cookie, Body: body})
		if res.Status != 422 || res.Code() != "validation_failed" || !strings.Contains(string(res.Body), `"pointer":"/`+field+`"`) {
			t.Fatalf("%s: %d %s", field, res.Status, res.Body)
		}
		if after := snapshot(); after != before {
			t.Fatalf("%s changed domain state or jobs", field)
		}
	}
	for _, field := range []string{"backup_upload_limit_kib", "backup_download_limit_kib", "backup_local_max_bytes"} {
		value := int64(1234)
		if field == "backup_local_max_bytes" {
			value = 2 << 30
		}
		body := map[string]any{"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil, field: value}
		res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + d.NodeID, Cookie: cookie, Body: body})
		if res.Status != 200 {
			t.Fatalf("%s: %d %s", field, res.Status, res.Body)
		}
		var actual int64
		queries := map[string]string{"backup_upload_limit_kib": `SELECT backup_upload_limit_kib FROM infra.nodes WHERE id=$1`, "backup_download_limit_kib": `SELECT backup_download_limit_kib FROM infra.nodes WHERE id=$1`, "backup_local_max_bytes": `SELECT backup_local_max_bytes FROM infra.nodes WHERE id=$1`}
		if err := p.Pool.QueryRow(context.Background(), queries[field], d.NodeID).Scan(&actual); err != nil || actual != value {
			t.Fatalf("%s was not stored: %v", field, err)
		}
	}

}

// AC-35: manipulated create bodies are rejected with 422/404 and no side
// effects (no server, command, job or idempotency row).
// AC: SPEC-0001 AC-35
func TestManipulatedCreateBodies(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	d := p.EnrollNode("manip")
	ctx := context.Background()
	rows := func() string {
		var s string
		_ = p.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM servers.servers) || '/' || (SELECT count(*) FROM servers.commands) || '/' ||
			(SELECT count(*) FROM river_job) || '/' || (SELECT count(*) FROM servers.idempotency_keys)`).Scan(&s)
		return s
	}
	valid := func() map[string]any {
		return map[string]any{"name": "x", "node_id": d.NodeID, "egg": "halvo-test-server",
			"limits": map[string]any{"memory_mib": 128, "cpu_percent": 10, "disk_mib": 256}}
	}
	with := func(mut func(m map[string]any)) map[string]any { m := valid(); mut(m); return m }
	lim := func(k string, v any) map[string]any {
		return with(func(m map[string]any) { m["limits"].(map[string]any)[k] = v })
	}
	cases := []struct {
		name    string
		body    any
		status  int
		pointer string
	}{
		{"unknown top-level field", with(func(m map[string]any) { m["privileged"] = true }), 422, "/privileged"},
		{"unknown limits field", lim("swap", 1), 422, "/limits/swap"},
		{"swap too low", lim("swap_mib", -2), 422, "/limits/swap_mib"},
		{"owner does not exist", with(func(m map[string]any) { m["owner_id"] = "usr_01m834d12we2e8b2v8d8353hcz" }), 404, ""},
		{"node does not exist", with(func(m map[string]any) { m["node_id"] = "node_01m834d12we2e8b2v8d8353hcz" }), 404, ""},
		{"malformed owner", with(func(m map[string]any) { m["owner_id"] = "root" }), 422, "/owner_id"},
		{"malformed node", with(func(m map[string]any) { m["node_id"] = "../etc" }), 422, "/node_id"},
		{"memory too low", lim("memory_mib", 127), 422, "/limits/memory_mib"},
		{"memory too high", lim("memory_mib", 1048577), 422, "/limits/memory_mib"},
		{"memory zero (no unlimited)", lim("memory_mib", 0), 422, "/limits/memory_mib"},
		{"memory null", lim("memory_mib", nil), 422, "/limits/memory_mib"},
		{"memory fraction", lim("memory_mib", 128.5), 422, "/limits/memory_mib"},
		{"memory string", lim("memory_mib", "128"), 422, "/limits/memory_mib"},
		{"cpu too low", lim("cpu_percent", 9), 422, "/limits/cpu_percent"},
		{"cpu too high", lim("cpu_percent", 6401), 422, "/limits/cpu_percent"},
		{"disk too low", lim("disk_mib", 255), 422, "/limits/disk_mib"},
		{"disk too high", lim("disk_mib", 1048577), 422, "/limits/disk_mib"},
		{"limits missing", with(func(m map[string]any) { delete(m, "limits") }), 422, "/limits"},
		{"limits null", with(func(m map[string]any) { m["limits"] = nil }), 422, "/limits"},
		{"other egg", with(func(m map[string]any) { m["egg"] = "minecraft" }), 422, "/egg"},
		{"name too long", with(func(m map[string]any) { m["name"] = strings.Repeat("n", 65) }), 422, "/name"},
		{"name missing", with(func(m map[string]any) { delete(m, "name") }), 422, "/name"},
		{"not an object", []int{1}, 422, ""},
		{"malformed JSON", `{"name":`, 400, ""},
		{"duplicate member", `{"name":"a","name":"b"}`, 400, ""},
		{"trailing data", `{} {}`, 400, ""},
	}
	before := rows()
	for _, c := range cases {
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: admin, Body: c.body,
			Headers: map[string]string{"Idempotency-Key": "k-" + c.name}})
		if res.Status != c.status {
			t.Errorf("%s: %d %s, want %d", c.name, res.Status, res.Body, c.status)
		}
		if c.pointer != "" && !strings.Contains(string(res.Body), `"pointer":"`+c.pointer+`"`) {
			t.Errorf("%s: no field error at %s: %s", c.name, c.pointer, res.Body)
		}
		if after := rows(); after != before {
			t.Fatalf("%s had side effects: %s → %s", c.name, before, after)
		}
	}
	// Wrong content type and oversized bodies are bad_request.
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: admin, Body: "{}",
		Headers: map[string]string{"Content-Type": "text/plain"}})
	if res.Status != http.StatusBadRequest || res.Code() != "bad_request" {
		t.Errorf("text/plain: %d %s", res.Status, res.Body)
	}
	big := `{"name":"` + strings.Repeat("x", 70<<10) + `"}`
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: admin, Body: big}); res.Status != http.StatusBadRequest {
		t.Errorf("body over 64 KiB: %d", res.Status)
	}
	login := `{"identifier":"x","password":"` + strings.Repeat("p", 9<<10) + `"}`
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Body: login}); res.Status != http.StatusBadRequest {
		t.Errorf("login body over 8 KiB: %d", res.Status)
	}
	if after := rows(); after != before {
		t.Fatalf("side effects: %s → %s", before, after)
	}
}

// AC-15: the TASK-0016 stubs are gone. Contracted capability refusals are
// listed explicitly; the matrix exercises the implemented operations.
// AC: SPEC-0002 AC-15
func TestNoContractStubsLeft(t *testing.T) {
	t.Parallel()
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		data, err := os.ReadFile(path) //nolint:gosec // paths from walking the panel source tree
		if err != nil {
			return err
		}
		// SPEC-0012 (TASK-0111 decision 3, TASK-0114): startPanelUpdate's
		// contract answers 503 feature_unavailable for a disabled
		// self-update (HALVO_SELF_UPDATE=disabled, Compose); not a stub.
		if filepath.ToSlash(path) == "../platform/updates/service.go" {
			return nil
		}
		// SPEC-0014 D56, D60 (TASK-0136): createInstallLogToken's contract
		// answers 503 feature_unavailable for a server on a v1.9 node, which
		// knows neither install.read nor the install routes; not a stub.
		if filepath.ToSlash(path) == "../servers/install_token.go" {
			return nil
		}
		// SPEC-0015 D38: comparison admission and the exact pre-W3 daemon
		// result each use this contracted capability refusal once. Keep the
		// occurrence count closed so another stub cannot hide in either file.
		if p := filepath.ToSlash(path); p == "../backups/comparisons.go" || p == "../backups/operation_results.go" {
			if count := strings.Count(string(data), "apierrors.FeatureUnavailable"); count != 1 {
				t.Errorf("%s has %d capability refusals, want exactly one", path, count)
			}
			return nil
		}
		// TASK-0508: non-default container settings on a node older than
		// NodeLink v1.11 answer the contracted 503 feature_unavailable
		// (panel.yaml createServer/updateServerResources); not a stub. The
		// count stays closed so another stub cannot hide in the file.
		if filepath.ToSlash(path) == "../nodelink/service.go" {
			if count := strings.Count(string(data), "apierrors.FeatureUnavailable"); count != 1 {
				t.Errorf("%s has %d capability refusals, want exactly one", path, count)
			}
			return nil
		}
		// TASK-0622: the delete_files step of an existing schedule on a node
		// below NodeLink v1.13 fails with feature_unavailable and sends
		// nothing; not a stub. The count stays closed as above.
		if filepath.ToSlash(path) == "../servers/delete_files.go" {
			if count := strings.Count(string(data), "apierrors.FeatureUnavailable"); count != 1 {
				t.Errorf("%s has %d capability refusals, want exactly one", path, count)
			}
			return nil
		}
		// TASK-0538: the node settings contract answers 503 feature_unavailable
		// below NodeLink v1.12 or when the daemon reports the override unsupported.
		if filepath.ToSlash(path) == "../nodesettings/upload_sftp.go" {
			if count := strings.Count(string(data), "apierrors.FeatureUnavailable"); count != 2 {
				t.Errorf("%s has %d capability refusals, want exactly two", path, count)
			}
			return nil
		}
		// TASK-0560: createConsoleLogToken's contract answers 503
		// feature_unavailable below NodeLink v1.11; not a stub.
		if filepath.ToSlash(path) == "../servers/console_log_token.go" {
			if count := strings.Count(string(data), "apierrors.FeatureUnavailable"); count != 1 {
				t.Errorf("%s has %d capability refusals, want exactly one", path, count)
			}
			return nil
		}
		// TASK-0534: the panel side of that refusal at createServer and
		// updateServerResources, before a command is queued.
		if filepath.ToSlash(path) == "../servers/container.go" {
			if count := strings.Count(string(data), "apierrors.FeatureUnavailable"); count != 1 {
				t.Errorf("%s has %d capability refusals, want exactly one", path, count)
			}
			return nil
		}
		// SPEC-0002 D72 (TASK-0564): an egg in shell mode or with a writable
		// installer on a node below NodeLink v1.13 answers 503
		// feature_unavailable, and the start on completion gives up on that
		// answer; no stubs. The counts stay closed as above.
		if p := filepath.ToSlash(path); p == "../servers/spec_build_shell.go" || p == "../servers/completion_start.go" {
			if count := strings.Count(string(data), "apierrors.FeatureUnavailable"); count != 1 {
				t.Errorf("%s has %d uses of feature_unavailable, want exactly one", path, count)
			}
			return nil
		}
		// TASK-0581: the node operations on a node below NodeLink v1.13 answer
		// 503 feature_unavailable, as their contract says; not a stub.
		if filepath.ToSlash(path) == "../infra/diagnostics.go" {
			if count := strings.Count(string(data), "apierrors.FeatureUnavailable"); count != 1 {
				t.Errorf("%s has %d capability refusals, want exactly one", path, count)
			}
			return nil
		}
		// TASK-0535: a time zone, no autostart and other crash limits on a node
		// below NodeLink v1.13 answer 503 feature_unavailable, as the contracts
		// of createServer, updateServerDetails and updateNodeSettings say; not a
		// stub.
		if filepath.ToSlash(path) == "../servers/lifecycle_settings.go" {
			if count := strings.Count(string(data), "apierrors.FeatureUnavailable"); count != 1 {
				t.Errorf("%s has %d capability refusals, want exactly one", path, count)
			}
			return nil
		}
		// TASK-0535: the start of a server on the host network or a network of
		// the operator on such a node; not a stub.
		if filepath.ToSlash(path) == "../servers/network.go" {
			if count := strings.Count(string(data), "apierrors.FeatureUnavailable"); count != 1 {
				t.Errorf("%s has %d capability refusals, want exactly one", path, count)
			}
			return nil
		}
		// TASK-0615: a node below NodeLink v1.13 knows no links, and Mint answers
		// feature_unavailable for it; not a stub.
		if filepath.ToSlash(path) == "../linktokens/service.go" {
			if count := strings.Count(string(data), "apierrors.FeatureUnavailable"); count != 1 {
				t.Errorf("%s has %d capability refusals, want exactly one", path, count)
			}
			return nil
		}
		// TASK-0685: the update of a node that runs as a Docker image, asked for
		// alone or in a run over all nodes, answers feature_unavailable; not a
		// stub.
		if filepath.ToSlash(path) == "../platform/updates/nodes.go" {
			if count := strings.Count(string(data), "apierrors.FeatureUnavailable"); count != 2 {
				t.Errorf("%s has %d capability refusals, want exactly two", path, count)
			}
			return nil
		}
		if strings.Contains(string(data), "apierrors.FeatureUnavailable") {
			t.Errorf("%s still uses feature_unavailable", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// SPEC-0005 AC-25 (D58): every SPEC-0005 stub file and the stub set of the
// matrix are gone.
// AC: SPEC-0005 AC-25
func TestNoSPEC0005StubsLeft(t *testing.T) {
	t.Parallel()
	set := "spec0005" + "StubbedOperations"
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		if name := filepath.Base(path); strings.HasPrefix(name, "spec0005_") {
			t.Errorf("stub file %s is still there", path)
		}
		data, err := os.ReadFile(path) //nolint:gosec // paths from walking the panel source tree
		if err != nil {
			return err
		}
		if strings.Contains(string(data), set) {
			t.Errorf("%s still names %s", path, set)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// SPEC-0008 AC-12 (TASK-0072): the last SPEC-0008 contract stubs (the
// notification settings) are gone: no stub file and no stub set remain;
// the matrix walks both operations against their permission outcome.
// AC: SPEC-0008 AC-12
func TestNoSPEC0008StubsLeft(t *testing.T) {
	t.Parallel()
	set := "spec0008" + "StubbedOperations"
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		if name := filepath.Base(path); name == "notification_stubs.go" || strings.HasPrefix(name, "spec0008_") {
			t.Errorf("stub file %s is still there", path)
		}
		data, err := os.ReadFile(path) //nolint:gosec // paths from walking the panel source tree
		if err != nil {
			return err
		}
		if strings.Contains(string(data), set) {
			t.Errorf("%s still names %s", path, set)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// authFlowRequests are the password reset and account setup operations
// (SPEC-0008 D15, D16, D47; TASK-0069 replaced their stubs). The
// unauthenticated ones are sent without a session, like login; every call
// starts with fresh rate counters (the limits have their own tests in
// internal/panel/auth) and reads the token it redeems from the auth mail
// queue.
func (w *world) authFlowRequests() map[string]func(string, paneltest.User) paneltest.Request {
	ctx := context.Background()
	client := auth.Client{IP: netip.MustParseAddr("192.0.2.1")}
	var resetter paneltest.User
	var pending auth.User
	setups := 0
	passwordless := func() auth.User {
		setups++
		var u auth.User
		if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
			var err error
			u, err = w.p.App.Auth.CreateUserPasswordless(ctx, tx, auth.PasswordlessUser{
				Username: fmt.Sprintf("matrix-setup-%d", setups), Email: fmt.Sprintf("matrix-setup-%d@example.com", setups),
				Source: auth.SourceCLI, Actor: activity.Actor{Kind: activity.SystemActor},
			})
			return err
		}); err != nil {
			w.p.T.Fatal(err)
		}
		return u
	}
	const password = "a matrix passphrase set through a link"
	return map[string]func(string, paneltest.User) paneltest.Request{
		"requestPasswordReset": func(string, paneltest.User) paneltest.Request {
			w.resetRates()
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/password-reset", Body: map[string]string{"email": w.owner.Email}}
		},
		"resendAccountSetup": func(string, paneltest.User) paneltest.Request {
			w.resetRates()
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/account-setup/resend", Body: map[string]string{"email": "nobody@example.com"}}
		},
		"confirmPasswordReset": func(string, paneltest.User) paneltest.Request {
			w.resetRates()
			if resetter.ID == "" {
				resetter = w.p.CreateUser("resetter", false)
			}
			if err := w.p.App.Auth.RequestPasswordReset(ctx, resetter.Email, auth.CaptchaSolution{}, client); err != nil {
				w.p.T.Fatal(err)
			}
			tok := w.authMail.Last(w.p.T, auth.TemplatePasswordReset, resetter.ID).Token.Reveal()
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/password-reset/confirm", Body: map[string]string{"token": tok, "password": password}}
		},
		"setupAccount": func(string, paneltest.User) paneltest.Request {
			w.resetRates()
			u := passwordless()
			tok := w.authMail.Last(w.p.T, auth.TemplateAccountSetup, u.ID).Token.Reveal()
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/account-setup", Body: map[string]string{"token": tok, "password": password}}
		},
		"resendAdminAccountSetup": func(c string, _ paneltest.User) paneltest.Request {
			w.resetRates()
			if pending.ID == "" {
				pending = passwordless()
			}
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/users/" + pending.ID + "/account-setup/resend", Cookie: c}
		},
	}
}

// spec0009StubbedOperations are the SPEC-0009 contract stubs (TASK-0080,
// D32, D37), grouped by owner task; each owner removes its operations when
// it replaces the stubs inside auth/http (D76) and adds its matrix rows.
var spec0009StubbedOperations = map[string]bool{}

// loginStateRequests are the TASK-0081 operations (SPEC-0009 D9, D11, D41,
// D45, D63) and the sudo step the password change needs since then (D9,
// D62): an operation of the account_mutation class first enters sudo mode
// with the caller's password on its own request and uses the rotated
// cookie; the loop keeps the cookie the operation's response rotates to.
func (w *world) loginStateRequests() map[string]func(string, paneltest.User) paneltest.Request {
	ctx := context.Background()
	sudo := func(cookie string, u paneltest.User) string {
		if cookie == "" {
			return ""
		}
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: cookie,
			Body: map[string]string{"method": "password", "password": u.Password}})
		if res.Status != http.StatusOK {
			w.p.T.Fatalf("sudo for %s: %d %s", u.Username, res.Status, res.Body)
		}
		return sessionCookie(res)
	}
	recovered := 0
	return map[string]func(string, paneltest.User) paneltest.Request{
		"changePassword": func(c string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: sudo(c, u),
				Body: map[string]string{"current_password": u.Password, "new_password": nextPassword(u.Password)}}
		},
		"enterSudo": func(c string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: c,
				Body: map[string]string{"method": "password", "password": u.Password}}
		},
		"getAuthState": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/state", Cookie: c}
		},
		"listAccountSessions": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/sessions", Cookie: c}
		},
		// TASK-0148 FT-P1: the account export is account_mutation (sudo).
		"exportAccount": func(c string, u paneltest.User) paneltest.Request {
			if c != "" {
				// Use a separate sudo session so the export does not rotate the
				// matrix session. The shared export budget is tested separately.
				w.resetRates()
				c = w.mfaSudo(u)
			}
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/export", Cookie: c}
		},
		"deleteAccountSession": func(c string, u paneltest.User) paneltest.Request {
			// The target: a second session of the same user.
			target := ids.New(ids.Session)
			if c != "" {
				var list struct {
					Data []struct {
						ID      string `json:"id"`
						Current bool   `json:"current"`
					} `json:"data"`
				}
				w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/sessions", Cookie: w.p.Login(u)}).JSON(w.p.T, &list)
				for _, s := range list.Data {
					if s.Current {
						target = s.ID
					}
				}
			}
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account/sessions/" + target, Cookie: sudo(c, u)}
		},
		"revokeOtherSessions": func(c string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/sessions/revoke-others", Cookie: sudo(c, u)}
		},
		"redeemRecoveryTicket": func(string, paneltest.User) paneltest.Request {
			w.resetRates()
			recovered++
			u := w.p.CreateUser(fmt.Sprintf("matrix-recover-%d", recovered), false)
			ticket, err := w.p.App.Auth.Recover(ctx, u.Username, "matrix")
			if err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/recover",
				Body: map[string]string{"ticket": ticket.Reveal(), "new_password": "a matrix passphrase set by recovery"}}
		},
	}
}

// A stub records no event, so a mapped stub cannot satisfy the matrix's
// "recorded at least one event" direction of the closed write set; its
// OperationEvents entry is final (D75) and is checked again once the owner
// removes the stub from spec0009StubbedOperations.
func init() {
	for op := range spec0009StubbedOperations {
		if _, mapped := activitytest.OperationEvents[op]; mapped {
			matrixNoOp[op] = "SPEC-0009 contract stub (501 until its owner task)"
		}
	}
}

// spec0009StubRequests builds one request per SPEC-0009 stub: the path
// parameters are well-formed IDs of the right prefix and the required query
// parameter is set, so the generated router reaches the stub.
func (w *world) spec0009StubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	params := strings.NewReplacer("{idp_id}", ids.New(ids.IdentityProvider), "{identity_id}", ids.New(ids.Identity),
		"{passkey_id}", ids.New(ids.Passkey), "{session_id}", ids.New(ids.Session), "{key_id}", ids.New(ids.Key),
		"{ssh_key_id}", ids.New(ids.SSHKey))
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if !spec0009StubbedOperations[rule.OperationID] {
			continue
		}
		path := params.Replace(rule.Path)
		requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: rule.Method, Path: path, Cookie: cookie}
		}
	}
	return requests
}

// SPEC-0009 AC-01 (TASK-0080 AC-1): every stub is a method of the existing
// authhttp.Handlers (D76) and answers 501 problem+json without reading the
// body or touching a service (a handler without services and an unreadable
// body prove it).
// AC: SPEC-0009 AC-01
func TestSPEC0009StubsDoNotReadBodies(t *testing.T) {
	t.Parallel()
	if len(spec0009StubbedOperations) != 0 {
		t.Fatal("incomplete SPEC-0009 stub set")
	}
	h := reflect.ValueOf(authhttp.New(nil, slog.Default()))
	for id := range spec0009StubbedOperations {
		t.Run(id, func(t *testing.T) {
			if len(permissions.OperationRules(id)) != 1 {
				t.Fatal("stub without exactly one generated rule")
			}
			method := h.MethodByName(strings.ToUpper(id[:1]) + id[1:])
			if !method.IsValid() {
				t.Fatal("missing stub")
			}
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
			r.Body = backupUnreadBody{t}
			args := []reflect.Value{reflect.ValueOf(w), reflect.ValueOf(r)}
			for i := 2; i < method.Type().NumIn(); i++ {
				args = append(args, reflect.Zero(method.Type().In(i)))
			}
			method.Call(args)
			if w.Code != http.StatusNotImplemented || w.Header().Get("Content-Type") != "application/problem+json" || !strings.Contains(w.Body.String(), string(apierrors.NotImplemented)) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}

// spec0010StubbedOperations are the SPEC-0010 contract stubs (TASK-0090,
// D23, D48) in internal/panel/admin/http, grouped by owner task; each owner
// removes its operations when it replaces the stubs and adds its matrix rows.
var spec0010StubbedOperations = map[string]bool{}

// spec0010ImplementedOperations are the SPEC-0010 operations of
// adminhttp.Handlers whose owner replaced the stub, grouped by owner task.
var spec0010ImplementedOperations = map[string]bool{
	// TASK-0091 (roles.go)
	"createRole": true,
	"deleteRole": true,
	"getRole":    true,
	"listRoles":  true,
	"updateRole": true,
	// TASK-0093 (operations.go, logs.go, dashboard.go)
	"deletePanelLog":     true,
	"downloadPanelLog":   true,
	"getAdminDashboard":  true,
	"getAdminHealth":     true,
	"getClientDashboard": true,
	"getHealthLive":      true,
	"getHealthProbe":     true,
	"getPanelLogPage":    true,
	"listPanelLogs":      true,
	"refreshAdminHealth": true,
	"rotateHealthToken":  true,
	// TASK-0092 (users.go, branding.go)
	"createAdminUser":     true,
	"deleteAdminUser":     true,
	"deleteBrandingAsset": true,
	"getAdminUser":        true,
	"getBrandingFavicon":  true,
	"getBrandingLogo":     true,
	"resetAdminUserMfa":   true,
	"setAdminUserRoot":    true,
	"updateAdminUser":     true,
	"uploadBrandingAsset": true,
}

// adminHandlerExtras are the exported methods of adminhttp.Handlers that
// are no SPEC-0010 operation: wiring, listUsers (SPEC-0010 D50, TASK-0092),
// the external ID lookup (TASK-0544) and the admin actions on another user's
// preferences, keys, identities, reset mail and servers (TASK-0545).
var adminHandlerExtras = map[string]bool{
	"WithRoles": true, "WithUsers": true, "WithBranding": true, "ListUsers": true,
	"GetAdminUserByExternalID":   true,
	"UpdateAdminUserPreferences": true, "ListAdminUserApiKeys": true, "DeleteAdminUserApiKey": true,
	"ListAdminUserSshKeys": true, "DeleteAdminUserSshKey": true, "UnlinkAdminUserIdentity": true,
	"SendAdminUserPasswordReset": true, "SetAdminUserServersSuspension": true,
	"DeleteAdminUserAvatar": true, // TASK-0548
}

// spec0010PendingReadOperations are the earlier admin reads whose contract
// permission SPEC-0010 moved from a manage key to the read key it implies
// (D2, D3; TASK-0080 cross-review F8). Their handlers still check the manage
// key, which is stricter, until TASK-0092 converts every admin caller to the
// D27 APIs; the matrix expects the handler's key until the owner removes the
// entry. The SPEC-0009 stubs among the moved reads (listApplicationApiKeys,
// listIdentityProviders, getIdentityProvider) are implemented on the read
// key directly.
var spec0010PendingReadOperations = map[string]permissions.Permission{
	// Empty: TASK-0092 converted every one of these handlers to its read
	// key (SPEC-0010 D27).
}

func init() {
	for op := range spec0010StubbedOperations {
		if _, mapped := activitytest.OperationEvents[op]; mapped {
			matrixNoOp[op] = "SPEC-0010 contract stub (501 until its owner task)"
		}
	}
}

// freshRole inserts a role without holders and returns its ID (the
// fixtures of getRole, updateRole and deleteRole; TASK-0091).
func (w *world) freshRole() string {
	w.roleN++
	id := ids.New(ids.Role)
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO authz.roles (id, name, permissions, created_at, updated_at)
		VALUES ($1, $2, '{admin.health.read}', now(), now())`, id, fmt.Sprintf("matrix-fixture-%d", w.roleN)); err != nil {
		w.p.T.Fatal(err)
	}
	return id
}

// roleRequests are the role operations (SPEC-0010 D1, D5; TASK-0091): a
// create with a fresh name (the earlier matrix creations are removed first,
// so the 100-role limit never decides), an update that always changes the
// description, and a delete of a fresh role without holders. The role
// holds a key every root admin holds, so the grant rule always passes for
// root; its own refusals have their own tests in internal/panel/authz.
func (w *world) roleRequests() map[string]func(string, paneltest.User) paneltest.Request {
	return map[string]func(string, paneltest.User) paneltest.Request{
		"listRoles": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/roles", Cookie: c}
		},
		"getRole": func(c string, _ paneltest.User) paneltest.Request {
			if w.roleID == "" {
				w.roleID = w.freshRole()
			}
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/roles/" + w.roleID, Cookie: c}
		},
		"createRole": func(c string, _ paneltest.User) paneltest.Request {
			if _, err := w.p.Pool.Exec(context.Background(), `DELETE FROM authz.roles WHERE name LIKE 'matrix-new-%' OR name LIKE 'matrix-fixture-%' AND id <> $1`, w.roleID); err != nil {
				w.p.T.Fatal(err)
			}
			w.roleN++
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/roles", Cookie: c, Body: map[string]any{
				"name": fmt.Sprintf("matrix-new-%d", w.roleN), "permissions": []string{string(permissions.AdminHealthRead)},
			}}
		},
		"updateRole": func(c string, _ paneltest.User) paneltest.Request {
			if w.roleID == "" {
				w.roleID = w.freshRole()
			}
			w.roleN++
			return paneltest.Request{Method: http.MethodPatch, Path: "/api/application/roles/" + w.roleID, Cookie: c, Body: map[string]any{
				"description": fmt.Sprintf("matrix description %d", w.roleN),
			}}
		},
		"deleteRole": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/application/roles/" + w.freshRole(), Cookie: c}
		},
	}
}

// adminUserRequests are the TASK-0092 user and branding operations
// (SPEC-0010 D8, D17, D33): createAdminUser creates a fresh account with
// a password (auth.Admin.Create, TASK-0181); getAdminUser reads the member; updateAdminUser
// toggles the suspension of a fixed target (admin:user.suspend or
// unsuspend); setAdminUserRoot toggles the root flag of another fixed
// target in a fresh sudo session of the caller (auth_trust); deleteAdminUser
// deletes a fresh user; resetAdminUserMfa resets a target in a fresh sudo
// session; the branding writes upload and remove the logo, whose reads
// find it stored (it is stored again before each read and delete, outside
// the activity window). Every refusal of the auth owner beyond the
// operation permission has its own tests (internal/panel/auth,
// internal/panel/admin).
func (w *world) adminUserRequests() map[string]func(string, paneltest.User) paneltest.Request {
	ctx := context.Background()
	n := 0
	var suspendee, rootee, mfaTarget paneltest.User
	sudo := func(u paneltest.User) string {
		w.resetRates()
		return w.mfaSudo(u)
	}
	logo := matrixPNG(w.p.T)
	ensure := func(a admin.Asset) {
		if _, err := w.p.App.Branding.Get(ctx, a); err == nil {
			return
		}
		ev := activity.Event{Actor: activity.Actor{Kind: activity.UserActor, ID: w.root.ID}}
		if _, _, err := w.p.App.Branding.Put(ctx, ev, a, logo); err != nil {
			w.p.T.Fatal(err)
		}
	}
	return map[string]func(string, paneltest.User) paneltest.Request{
		"getAdminUser": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/users/" + w.member.ID, Cookie: c}
		},
		"exportAdminUser": func(c string, u paneltest.User) paneltest.Request {
			if c != "" {
				w.resetRates() // The shared export budget is tested separately.
				c = sudo(u)
			}
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/users/" + w.member.ID + "/export", Cookie: c}
		},
		"createAdminUser": func(c string, _ paneltest.User) paneltest.Request {
			n++
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/users", Cookie: c, Body: map[string]any{ //nolint:gosec // a test password
				"username": fmt.Sprintf("created%d", n), "email": fmt.Sprintf("created%d@example.test", n), "password": "a created account password",
				"external_id": fmt.Sprintf("created-%d", n)}}
		},
		"updateAdminUser": func(c string, _ paneltest.User) paneltest.Request {
			if suspendee.ID == "" {
				suspendee = w.p.CreateUser("suspendee", false)
			}
			var suspended bool
			if err := w.p.Pool.QueryRow(ctx, `SELECT suspended_at IS NOT NULL FROM auth.users WHERE id = $1`, suspendee.ID).Scan(&suspended); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: http.MethodPatch, Path: "/api/application/users/" + suspendee.ID, Cookie: c,
				Body: map[string]any{"suspended": !suspended}}
		},
		"setAdminUserRoot": func(_ string, u paneltest.User) paneltest.Request {
			if rootee.ID == "" {
				rootee = w.p.CreateUser("rootee", false)
			}
			var root bool
			if err := w.p.Pool.QueryRow(ctx, `SELECT root_admin FROM auth.users WHERE id = $1`, rootee.ID).Scan(&root); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: http.MethodPut, Path: "/api/application/users/" + rootee.ID + "/root", Cookie: sudo(u),
				Body: map[string]any{"root_admin": !root}}
		},
		"deleteAdminUser": func(c string, _ paneltest.User) paneltest.Request {
			n++
			doomed := w.p.CreateUser(fmt.Sprintf("doomed%d", n), false)
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/application/users/" + doomed.ID, Cookie: c}
		},
		"resetAdminUserMfa": func(_ string, u paneltest.User) paneltest.Request {
			if mfaTarget.ID == "" {
				mfaTarget = w.p.CreateUser("mfatarget", false)
			}
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/users/" + mfaTarget.ID + "/mfa/reset", Cookie: sudo(u)}
		},
		"uploadBrandingAsset": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPut, Path: "/api/application/settings/branding/favicon", Cookie: c, Body: logo,
				Headers: map[string]string{"Content-Type": "application/octet-stream"}}
		},
		"deleteBrandingAsset": func(c string, _ paneltest.User) paneltest.Request {
			ensure(admin.AssetLogo)
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/application/settings/branding/logo", Cookie: c}
		},
		"getBrandingLogo": func(c string, _ paneltest.User) paneltest.Request {
			ensure(admin.AssetLogo)
			return paneltest.Request{Method: http.MethodGet, Path: "/branding/logo.png", Cookie: c}
		},
		"getBrandingFavicon": func(c string, _ paneltest.User) paneltest.Request {
			ensure(admin.AssetFavicon)
			return paneltest.Request{Method: http.MethodGet, Path: "/branding/favicon.png", Cookie: c}
		},
	}
}

// matrixPNG is a small valid PNG (the branding fixture).
func matrixPNG(t testing.TB) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// spec0010StubRequests builds one request per SPEC-0010 stub with
// well-formed path parameters, so the generated router reaches the stub.
func (w *world) spec0010StubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	params := strings.NewReplacer("{role_id}", ids.New(ids.Role), "{user_id}", ids.New(ids.User), "{date}", "2026-11-24", "{asset}", "logo")
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if !spec0010StubbedOperations[rule.OperationID] {
			continue
		}
		path := params.Replace(rule.Path)
		requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: rule.Method, Path: path, Cookie: cookie}
		}
	}
	return requests
}

// SPEC-0010 AC-01 (TASK-0090): every stub is a method of adminhttp.Handlers,
// answers 501 problem+json without reading the body or touching a service,
// and is the whole SPEC-0010 operation set of the generated table.
// AC: SPEC-0010 AC-01
func TestSPEC0010StubsDoNotReadBodies(t *testing.T) {
	t.Parallel()
	if len(spec0010StubbedOperations)+len(spec0010ImplementedOperations) != 26 {
		t.Fatal("incomplete SPEC-0010 stub set")
	}
	h := reflect.ValueOf(adminhttp.New(nil))
	ops := 0
	for i := range h.Type().NumMethod() {
		if !adminHandlerExtras[h.Type().Method(i).Name] {
			ops++
		}
	}
	if ops != len(spec0010StubbedOperations)+len(spec0010ImplementedOperations) {
		t.Fatalf("adminhttp.Handlers has %d operation methods, want exactly the %d stubs and %d implemented operations", ops, len(spec0010StubbedOperations), len(spec0010ImplementedOperations))
	}
	for id := range spec0010ImplementedOperations {
		if spec0010StubbedOperations[id] || !h.MethodByName(strings.ToUpper(id[:1])+id[1:]).IsValid() {
			t.Fatalf("%s: implemented operation still stubbed or missing", id)
		}
	}
	for id := range spec0010StubbedOperations {
		t.Run(id, func(t *testing.T) {
			if len(permissions.OperationRules(id)) != 1 {
				t.Fatal("stub without exactly one generated rule")
			}
			method := h.MethodByName(strings.ToUpper(id[:1]) + id[1:])
			if !method.IsValid() {
				t.Fatal("missing stub")
			}
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
			r.Body = backupUnreadBody{t}
			args := []reflect.Value{reflect.ValueOf(w), reflect.ValueOf(r)}
			for i := 2; i < method.Type().NumIn(); i++ {
				args = append(args, reflect.Zero(method.Type().In(i)))
			}
			method.Call(args)
			if w.Code != http.StatusNotImplemented || w.Header().Get("Content-Type") != "application/problem+json" || !strings.Contains(w.Body.String(), string(apierrors.NotImplemented)) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}

// SPEC-0010 D2, D3: every pending read moved from a manage key to a key that
// manage key implies, and the expected handler key is that manage key.
func TestSPEC0010PendingReadOperations(t *testing.T) {
	t.Parallel()
	for id, old := range spec0010PendingReadOperations {
		rules := permissions.OperationRules(id)
		if len(rules) != 1 || rules[0].Method != http.MethodGet || !slices.Contains(permissions.Implied(old), rules[0].Permission) {
			t.Errorf("%s: %+v is not a read implied by %s", id, rules, old)
		}
	}
}

// SPEC-0010 D11, D17: the public routes outside /api/ reach the generated
// router (the 501 stub), not the SPA, with and without credentials.
func TestSPEC0010RootRoutesReachTheRouter(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	for _, path := range []string{"/branding/logo.png", "/branding/favicon.png"} {
		for _, c := range []string{"", cookie} {
			res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: c})
			want, code := http.StatusNotImplemented, string(apierrors.NotImplemented)
			if strings.HasPrefix(path, "/branding/") {
				// TASK-0092: the branding handlers answer 404 while unset.
				want, code = http.StatusNotFound, string(apierrors.NotFound)
			}
			if res.Status != want || res.Code() != code {
				t.Errorf("GET %s (cookie %t): %d %s", path, c != "", res.Status, res.Body)
			}
		}
	}
	// TASK-0093: the health probes are implemented (D11, D35): /health is
	// 404 while no token exists, /health/live 200; credentials change
	// nothing.
	for _, c := range []string{"", cookie} {
		if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/health", Cookie: c}); res.Status != http.StatusNotFound || res.Code() != string(apierrors.NotFound) {
			t.Errorf("GET /health (cookie %t): %d %s", c != "", res.Status, res.Body)
		}
		if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/health/live", Cookie: c}); res.Status != http.StatusOK {
			t.Errorf("GET /health/live (cookie %t): %d %s", c != "", res.Status, res.Body)
		}
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/branding/other.png"}); res.Status == http.StatusNotImplemented {
		t.Errorf("an unknown branding path reached a stub: %d", res.Status)
	}
}

// installMfa wires the TASK-0150 rows (SPEC-0009 D2–D5, D38, D64): the
// policy of the settings store (as app.go) that setupPolicy can switch to
// auth.mfa_required = all for the logins that need mfa_setup_required, and
// the after step of every factor operation, which removes the factor rows
// the call left the caller with (so later rows log in without a second
// factor).
func (w *world) installMfa() {
	w.p.App.Auth.SetPolicy(func(ctx context.Context, q db.DBTX) (auth.Policy, error) {
		mfa, err := w.p.App.Settings.String(ctx, q, gensettings.AuthMfaRequired)
		if err != nil {
			return auth.Policy{}, err
		}
		pw, err := w.p.App.Settings.String(ctx, q, gensettings.AuthPasswordLogin)
		if err != nil {
			return auth.Policy{}, err
		}
		if w.setupPolicy.Load() {
			mfa = auth.MfaRequiredAll
		}
		return auth.Policy{MfaRequired: mfa, PasswordLogin: pw != "disabled"}, nil
	})
	w.after = map[string]func(paneltest.User){}
	for op := range w.mfaRequests() {
		w.after[op] = w.clearMfa
	}
}

// clearMfa removes every factor, code and attempt counter of u.
func (w *world) clearMfa(u paneltest.User) {
	// One batch is one round trip; the matrix clears after hundreds of rows.
	b := &pgx.Batch{}
	for _, q := range []string{
		"DELETE FROM auth.totp_factors WHERE user_id = $1", "DELETE FROM auth.totp_enrollments WHERE user_id = $1",
		"DELETE FROM auth.email_mfa WHERE user_id = $1", "DELETE FROM auth.recovery_codes WHERE user_id = $1",
		"DELETE FROM auth.email_codes WHERE user_id = $1", "DELETE FROM auth.email_code_sends WHERE user_id = $1",
		"DELETE FROM auth.tickets WHERE user_id = $1 AND purpose = 'first_factor'",
	} {
		b.Queue(q, u.ID)
	}
	b.Queue("DELETE FROM auth.mfa_counters")
	if err := w.p.Pool.SendBatch(context.Background(), b).Close(); err != nil {
		w.p.T.Fatal(err)
	}
}

// giveTotp enrolls a TOTP factor for u directly (no step used yet) and
// returns its secret.
func (w *world) giveTotp(u paneltest.User) []byte {
	master, err := keys.LoadMasterKey(w.p.KeyPath)
	if err != nil {
		w.p.T.Fatal(err)
	}
	raw := totp.NewSecret()
	env, err := keys.Seal(master, "auth.totp/"+u.ID, secret.FromBytes(raw))
	if err != nil {
		w.p.T.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO auth.totp_factors (user_id, secret_envelope, last_step, created_at)
		VALUES ($1, $2, 0, now())`, u.ID, env); err != nil {
		w.p.T.Fatal(err)
	}
	return raw
}

// giveEmail verifies u's address and, with factor, enables email MFA.
func (w *world) giveEmail(u paneltest.User, factor bool) {
	ctx := context.Background()
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET email_verified = true WHERE id = $1", u.ID); err != nil {
		w.p.T.Fatal(err)
	}
	if factor {
		if _, err := w.p.Pool.Exec(ctx, "INSERT INTO auth.email_mfa (user_id, created_at) VALUES ($1, now())", u.ID); err != nil {
			w.p.T.Fatal(err)
		}
	}
}

func (w *world) totpCode(raw []byte) string { return totp.Code(raw, totp.Step(w.p.Clock.Now())) }

// mfaSudo is a second, sudo session of u (the factor operations answer
// without a cookie, so the caller's own session stays as it is).
func (w *world) mfaSudo(u paneltest.User) string {
	c := w.p.Login(u)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: c,
		Body: map[string]string{"method": "password", "password": u.Password}})
	if res.Status != http.StatusOK {
		w.p.T.Fatalf("sudo for %s: %d %s", u.Username, res.Status, res.Body)
	}
	return sessionCookie(res)
}

// setupLogin is an mfa_setup_required session of u (D38).
func (w *world) setupLogin(u paneltest.User) string {
	w.setupPolicy.Store(true)
	defer w.setupPolicy.Store(false)
	return w.p.Login(u)
}

// emailCodeFor asks for an email code on the session of cookie with the
// service (the requests record nothing) and returns it from the mail fake.
func (w *world) emailCodeFor(cookie string, u paneltest.User, sudo bool) string {
	if cookie == "" {
		return "00000000" // the no-session pass: refused before the code matters
	}
	ctx := context.Background()
	sess, _, err := w.p.App.Auth.Authenticate(ctx, secret.New(cookie))
	if err != nil {
		w.p.T.Fatal(err)
	}
	c := auth.Client{IP: netip.MustParseAddr("192.0.2.1")}
	if sudo {
		err = w.p.App.Auth.RequestSudoEmailCode(ctx, sess, c)
	} else {
		err = w.p.App.Auth.RequestMfaEmailCode(ctx, sess, c)
	}
	if err != nil {
		w.p.T.Fatal(err)
	}
	return w.authMail.Last(w.p.T, auth.TemplateEmailMfaCode, u.ID).Token.Reveal()
}

// mfaRequests are the TASK-0150 operations (SPEC-0009 D2–D5, D9, D38,
// D64). Each starts from a caller without factors (the after step of the
// previous call removed them); the challenge and setup completions answer
// with the caller's new authenticated session, which the loop keeps.
func (w *world) mfaRequests() map[string]func(string, paneltest.User) paneltest.Request {
	post := func(path, cookie string, body any) paneltest.Request {
		return paneltest.Request{Method: http.MethodPost, Path: path, Cookie: cookie, Body: body}
	}
	return map[string]func(string, paneltest.User) paneltest.Request{
		"getMfaStatus": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/mfa", Cookie: c}
		},
		"beginTotpSetup": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			return post("/api/client/account/mfa/totp/setup", w.mfaSudo(u), nil)
		},
		"confirmTotpSetup": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			s := w.mfaSudo(u)
			var setup struct {
				Secret string `json:"secret"`
			}
			w.p.Do(post("/api/client/account/mfa/totp/setup", s, nil)).JSON(w.p.T, &setup)
			raw, err := totp.Encoding.DecodeString(setup.Secret)
			if err != nil {
				w.p.T.Fatal(err)
			}
			return post("/api/client/account/mfa/totp/confirm", s, map[string]string{"code": w.totpCode(raw)})
		},
		"disableTotp": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			s := w.mfaSudo(u)
			w.giveTotp(u)
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account/mfa/totp", Cookie: s}
		},
		"enableEmailMfa": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			w.giveEmail(u, false)
			return post("/api/client/account/mfa/email", w.mfaSudo(u), nil)
		},
		"disableEmailMfa": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			s := w.mfaSudo(u)
			w.giveEmail(u, true)
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account/mfa/email", Cookie: s}
		},
		"regenerateRecoveryCodes": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			s := w.mfaSudo(u)
			w.giveTotp(u)
			return post("/api/client/account/mfa/recovery-codes", s, nil)
		},
		"requestMfaEmailCode": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			w.giveEmail(u, true)
			return post("/api/client/auth/mfa/email/request", w.p.Login(u), nil)
		},
		"verifyMfaEmailCode": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			w.giveEmail(u, true)
			pending := w.p.Login(u)
			return post("/api/client/auth/mfa/email/verify", pending, map[string]string{"code": w.emailCodeFor(pending, u, false)})
		},
		"verifyMfaTotp": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			raw := w.giveTotp(u)
			return post("/api/client/auth/mfa/totp", w.p.Login(u), map[string]string{"code": w.totpCode(raw)})
		},
		"verifyMfaRecoveryCode": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			w.giveTotp(u)
			code := "abcde-fghij"
			master, err := keys.LoadMasterKey(w.p.KeyPath)
			if err != nil {
				w.p.T.Fatal(err)
			}
			k := hmac.New(sha256.New, master.RevealBytes())
			k.Write([]byte("halvo/auth/recovery-code/v1")) // SPEC-0009 D95: keyed recovery codes
			m := hmac.New(sha256.New, k.Sum(nil))
			m.Write([]byte(u.ID + "\x00abcdefghij"))
			if _, err := w.p.Pool.Exec(context.Background(), "INSERT INTO auth.recovery_codes (user_id, code_hmac, created_at) VALUES ($1, $2, now())", u.ID, m.Sum(nil)); err != nil {
				w.p.T.Fatal(err)
			}
			return post("/api/client/auth/mfa/recovery", w.p.Login(u), map[string]string{"code": code})
		},
		"requestSudoEmailCode": func(c string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			w.giveEmail(u, false)
			return post("/api/client/auth/sudo/email/request", c, nil)
		},
		"verifySudoEmailCode": func(c string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			w.giveEmail(u, false)
			return post("/api/client/auth/sudo/email/verify", c, map[string]string{"code": w.emailCodeFor(c, u, true)})
		},
		"beginSetupTotp": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			return post("/api/client/auth/setup/totp", w.setupLogin(u), nil)
		},
		"confirmSetupTotp": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			s := w.setupLogin(u)
			var setup struct {
				Secret string `json:"secret"`
			}
			w.p.Do(post("/api/client/auth/setup/totp", s, nil)).JSON(w.p.T, &setup)
			raw, err := totp.Encoding.DecodeString(setup.Secret)
			if err != nil {
				w.p.T.Fatal(err)
			}
			return post("/api/client/auth/setup/totp/confirm", s, map[string]string{"code": w.totpCode(raw)})
		},
		"beginSetupEmail": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			w.giveEmail(u, false)
			return post("/api/client/auth/setup/email", w.setupLogin(u), nil)
		},
		"confirmSetupEmail": func(_ string, u paneltest.User) paneltest.Request {
			w.clearMfa(u)
			w.giveEmail(u, false)
			s := w.setupLogin(u)
			if res := w.p.Do(post("/api/client/auth/setup/email", s, nil)); res.Status != http.StatusAccepted {
				w.p.T.Fatalf("setup email: %d %s", res.Status, res.Body)
			}
			code := w.authMail.Last(w.p.T, auth.TemplateEmailMfaCode, u.ID).Token.Reveal()
			return post("/api/client/auth/setup/email/confirm", s, map[string]string{"code": code})
		},
	}
}

// The relying party of the passkey rows: the test panel listens on
// 127.0.0.1 (no RP ID), so the service is pointed at an HTTPS public URL
// the software authenticator answers for (TASK-0082).
const (
	matrixWebAuthnRP     = "panel.halvo.test"
	matrixWebAuthnOrigin = "https://panel.halvo.test"
)

// installPasskeys wires the TASK-0082 rows (SPEC-0009 D6, D9, D38, D47):
// the relying party, the software authenticator and the after step of
// every passkey operation, which removes the passkeys and challenges the
// call left the caller with (so later rows log in with the password
// alone). It runs after installMfa.
func (w *world) installPasskeys() {
	u, err := url.Parse(matrixWebAuthnOrigin)
	if err != nil {
		w.p.T.Fatal(err)
	}
	w.p.App.Auth.SetPublicURL(u)
	w.pk = webauthntest.New(matrixWebAuthnRP, matrixWebAuthnOrigin)
	for op := range w.passkeyRequests() {
		w.after[op] = w.clearPasskeys
	}
}

// clearPasskeys removes every factor of u (clearMfa), u's passkeys and
// every open passkey challenge.
func (w *world) clearPasskeys(u paneltest.User) {
	w.clearMfa(u)
	ctx := context.Background()
	for _, q := range []string{"DELETE FROM auth.passkeys WHERE user_id = $1", "DELETE FROM auth.webauthn_challenges WHERE user_id = $1 OR user_id IS NULL"} {
		if _, err := w.p.Pool.Exec(ctx, q, u.ID); err != nil {
			w.p.T.Fatal(err)
		}
	}
}

// passkeyReq is a request with the session cookie and the browser cookie
// of a passkey ceremony (D47).
func passkeyReq(method, path, session string, browser secret.Secret, body any) paneltest.Request {
	cookies := []string{authhttp.BrowserCookieName + "=" + browser.Reveal()}
	if session != "" {
		cookies = append(cookies, authhttp.CookieName+"="+session)
	}
	return paneltest.Request{Method: method, Path: path, Body: body, Headers: map[string]string{"Cookie": strings.Join(cookies, "; ")}}
}

// passkeyOptions begins a ceremony over HTTP and returns its challenge ID
// and public-key options.
func (w *world) passkeyOptions(path, session string, browser secret.Secret) (string, json.RawMessage) {
	res := w.p.Do(passkeyReq(http.MethodPost, path, session, browser, nil))
	if res.Status != http.StatusOK {
		w.p.T.Fatalf("%s: %d %s", path, res.Status, res.Body)
	}
	var o struct {
		ChallengeID string          `json:"challenge_id"`
		PublicKey   json.RawMessage `json:"public_key"`
	}
	res.JSON(w.p.T, &o)
	return o.ChallengeID, o.PublicKey
}

// givePasskey registers a passkey (UV, counter 0 step 1) on the sudo
// session cookie and returns its credential and ID.
func (w *world) givePasskey(sudoCookie string) (*webauthntest.Credential, string) {
	browser := auth.NewBrowserBinding()
	id, opts := w.passkeyOptions("/api/client/account/passkeys/options", sudoCookie, browser)
	resp, cred, err := w.pk.Create(opts, true, true, false, 0, 1, webauthntest.Tweak{})
	if err != nil {
		w.p.T.Fatal(err)
	}
	res := w.p.Do(passkeyReq(http.MethodPost, "/api/client/account/passkeys", sudoCookie, browser,
		map[string]any{"challenge_id": id, "credential": resp, "name": "Matrix key"}))
	if res.Status != http.StatusCreated {
		w.p.T.Fatalf("register: %d %s", res.Status, res.Body)
	}
	var reg struct {
		Passkey struct {
			ID string `json:"id"`
		} `json:"passkey"`
	}
	res.JSON(w.p.T, &reg)
	return cred, reg.Passkey.ID
}

// passkeyRequests are the TASK-0082 operations (SPEC-0009 D6, D9, D38,
// D47). Each starts from a caller without factors or passkeys (the after
// step of the previous call removed them); the MFA and setup completions
// answer with the caller's new authenticated session, which the loop
// keeps.
func (w *world) passkeyRequests() map[string]func(string, paneltest.User) paneltest.Request {
	assertion := func(opts json.RawMessage, cred *webauthntest.Credential) map[string]any {
		a, err := w.pk.Get(opts, cred, webauthntest.Tweak{})
		if err != nil {
			w.p.T.Fatal(err)
		}
		return a
	}
	requests := map[string]func(string, paneltest.User) paneltest.Request{
		"listPasskeys": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/passkeys", Cookie: c}
		},
		"beginPasskeyRegistration": func(_ string, u paneltest.User) paneltest.Request {
			w.clearPasskeys(u)
			return passkeyReq(http.MethodPost, "/api/client/account/passkeys/options", w.mfaSudo(u), auth.NewBrowserBinding(), nil)
		},
		"registerPasskey": func(_ string, u paneltest.User) paneltest.Request {
			w.clearPasskeys(u)
			s, browser := w.mfaSudo(u), auth.NewBrowserBinding()
			id, opts := w.passkeyOptions("/api/client/account/passkeys/options", s, browser)
			resp, _, err := w.pk.Create(opts, true, true, false, 0, 1, webauthntest.Tweak{})
			if err != nil {
				w.p.T.Fatal(err)
			}
			return passkeyReq(http.MethodPost, "/api/client/account/passkeys", s, browser,
				map[string]any{"challenge_id": id, "credential": resp, "name": "Matrix key"})
		},
		"renamePasskey": func(_ string, u paneltest.User) paneltest.Request {
			w.clearPasskeys(u)
			s := w.mfaSudo(u)
			_, id := w.givePasskey(s)
			return paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account/passkeys/" + id, Cookie: s,
				Body: map[string]string{"name": "Renamed"}}
		},
		"deletePasskey": func(_ string, u paneltest.User) paneltest.Request {
			w.clearPasskeys(u)
			s := w.mfaSudo(u)
			_, id := w.givePasskey(s)
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account/passkeys/" + id, Cookie: s}
		},
		"beginPasskeyLogin": func(string, paneltest.User) paneltest.Request {
			w.resetRates()
			return passkeyReq(http.MethodPost, "/api/client/auth/passkey/options", "", auth.NewBrowserBinding(), nil)
		},
		"finishPasskeyLogin": func(_ string, u paneltest.User) paneltest.Request {
			w.clearPasskeys(u)
			w.resetRates()
			cred, _ := w.givePasskey(w.mfaSudo(u))
			browser := auth.NewBrowserBinding()
			id, opts := w.passkeyOptions("/api/client/auth/passkey/options", "", browser)
			return passkeyReq(http.MethodPost, "/api/client/auth/passkey/verify", "", browser,
				map[string]any{"challenge_id": id, "credential": assertion(opts, cred)})
		},
		"beginMfaPasskey": func(_ string, u paneltest.User) paneltest.Request {
			w.clearPasskeys(u)
			w.givePasskey(w.mfaSudo(u))
			return passkeyReq(http.MethodPost, "/api/client/auth/mfa/passkey/options", w.p.Login(u), auth.NewBrowserBinding(), nil)
		},
		"verifyMfaPasskey": func(_ string, u paneltest.User) paneltest.Request {
			w.clearPasskeys(u)
			cred, _ := w.givePasskey(w.mfaSudo(u))
			pending, browser := w.p.Login(u), auth.NewBrowserBinding()
			id, opts := w.passkeyOptions("/api/client/auth/mfa/passkey/options", pending, browser)
			return passkeyReq(http.MethodPost, "/api/client/auth/mfa/passkey/verify", pending, browser,
				map[string]any{"challenge_id": id, "credential": assertion(opts, cred)})
		},
		"beginSudoPasskey": func(_ string, u paneltest.User) paneltest.Request {
			w.clearPasskeys(u)
			s := w.mfaSudo(u)
			w.givePasskey(s)
			return passkeyReq(http.MethodPost, "/api/client/auth/sudo/passkey/options", s, auth.NewBrowserBinding(), nil)
		},
		"beginSetupPasskey": func(_ string, u paneltest.User) paneltest.Request {
			w.clearPasskeys(u)
			return passkeyReq(http.MethodPost, "/api/client/auth/setup/passkey/options", w.setupLogin(u), auth.NewBrowserBinding(), nil)
		},
		"finishSetupPasskey": func(_ string, u paneltest.User) paneltest.Request {
			w.clearPasskeys(u)
			s, browser := w.setupLogin(u), auth.NewBrowserBinding()
			id, opts := w.passkeyOptions("/api/client/auth/setup/passkey/options", s, browser)
			resp, _, err := w.pk.Create(opts, true, true, false, 0, 1, webauthntest.Tweak{})
			if err != nil {
				w.p.T.Fatal(err)
			}
			return passkeyReq(http.MethodPost, "/api/client/auth/setup/passkey", s, browser,
				map[string]any{"challenge_id": id, "credential": resp, "name": "Matrix key"})
		},
	}
	// The pass without a session (cookie "") gets the bare route: no
	// passkey is set up for it, and the request carries no session cookie.
	params := strings.NewReplacer("{passkey_id}", ids.New(ids.Passkey))
	for _, rule := range permissions.Rules() {
		build, ok := requests[rule.OperationID]
		if !ok || !rule.Authenticated {
			continue
		}
		path := params.Replace(rule.Path)
		requests[rule.OperationID] = func(c string, u paneltest.User) paneltest.Request {
			if c == "" {
				return passkeyReq(rule.Method, path, "", auth.NewBrowserBinding(), nil)
			}
			return build(c, u)
		}
	}
	return requests
}

// oauthRedirectOperations answer 302 on success (TASK-0083): the OAuth
// starts redirect to the provider and the callback to the SPA.
var oauthRedirectOperations = map[string]bool{
	"startOAuthLogin": true, "startIdentityLink": true, "startSudoOAuth": true, "oauthCallback": true,
}

// installIdentities wires the TASK-0083 rows (SPEC-0009 D13, D43, D63,
// D64, D89): a GitHub login provider (its start makes no outbound call)
// to which root, owner and stranger are linked (the IdP sudo start needs
// a linked identity), a Discord provider for the unlink row and a
// provider for the update row. Redirects are not followed (the starts
// point at github.com), and the callback's response floor is not slept.
// It runs after installPasskeys.
func (w *world) installIdentities(stranger paneltest.User) {
	w.p.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	w.p.App.Auth.SetWait(func(context.Context, time.Duration) error { return nil })
	ctx := context.Background()
	w.idpFixtures = map[string]bool{}
	mk := func(kind, name string) string {
		id := ids.New(ids.IdentityProvider)
		clientID := "matrix-client"
		if kind == "steam" {
			clientID = ""
		}
		if _, err := w.p.Pool.Exec(ctx, `INSERT INTO auth.identity_providers (id, kind, name, client_id, enabled, created_at, updated_at)
			VALUES ($1, $2, $3, $4, true, now(), now())`, id, kind, name, clientID); err != nil {
			w.p.T.Fatal(err)
		}
		w.idpFixtures[id] = true
		return id
	}
	w.idpLogin, w.idpUnlink, w.idpUpdate = mk("github", "Matrix GitHub"), mk("discord", "Matrix Discord"), mk("steam", "Matrix Steam")
	for _, u := range []paneltest.User{w.root, w.owner, stranger} {
		w.linkIdentity(u.ID, w.idpLogin)
	}
	for op := range w.identityRequests() {
		w.after[op] = w.clearIdentities
	}
}

// linkIdentity links an identity of idpID to userID in the database.
func (w *world) linkIdentity(userID, idpID string) string {
	id := ids.New(ids.Identity)
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO auth.identities (id, user_id, idp_id, issuer, subject, created_at)
		VALUES ($1, $2, $3, 'github.com', $4, now())`, id, userID, idpID, idpID+"/"+userID); err != nil {
		w.p.T.Fatal(err)
	}
	return id
}

// clearIdentities removes the providers the matrix created (and with them
// their identities), the unlink row's leftovers and the OAuth state rows.
func (w *world) clearIdentities(paneltest.User) {
	ctx := context.Background()
	keep := make([]string, 0, len(w.idpFixtures))
	for id := range w.idpFixtures {
		keep = append(keep, id)
	}
	if _, err := w.p.Pool.Exec(ctx, "DELETE FROM auth.identity_providers WHERE NOT (id = ANY($1))", keep); err != nil {
		w.p.T.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, "DELETE FROM auth.identities WHERE idp_id = $1", w.idpUnlink); err != nil {
		w.p.T.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, "DELETE FROM auth.tickets WHERE purpose IN ('oauth_login', 'oauth_link', 'oauth_sudo')"); err != nil {
		w.p.T.Fatal(err)
	}
}

// navigation is a same-origin top-level GET (the Sec-Fetch-Site rule of
// the state-writing starts).
func navigation(path, cookie string) paneltest.Request {
	return paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie, Headers: map[string]string{"Sec-Fetch-Site": "same-origin"}}
}

func (w *world) identityRequests() map[string]func(string, paneltest.User) paneltest.Request {
	provider := "/api/application/identity-providers"
	requests := map[string]func(string, paneltest.User) paneltest.Request{
		"listOAuthProviders": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/oauth/providers", Cookie: c}
		},
		"startOAuthLogin": func(c string, _ paneltest.User) paneltest.Request {
			w.resetRates()
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/oauth/" + w.idpLogin + "/start", Cookie: c}
		},
		"oauthCallback": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/oauth/" + w.idpLogin + "/callback?state=matrix&code=x", Cookie: c}
		},
		"listIdentities": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/identities", Cookie: c}
		},
		"startIdentityLink": func(_ string, u paneltest.User) paneltest.Request {
			return navigation("/api/client/account/identities/"+w.idpUpdate+"/link", w.mfaSudo(u))
		},
		"startSudoOAuth": func(c string, _ paneltest.User) paneltest.Request {
			return navigation("/api/client/auth/sudo/oauth/"+w.idpLogin+"/start", c)
		},
		"unlinkIdentity": func(_ string, u paneltest.User) paneltest.Request {
			id := w.linkIdentity(u.ID, w.idpUnlink)
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account/identities/" + id, Cookie: w.mfaSudo(u)}
		},
		"listIdentityProviders": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: provider, Cookie: c}
		},
		"getIdentityProvider": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: provider + "/" + w.idpLogin, Cookie: c}
		},
		"createIdentityProvider": func(_ string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: provider, Cookie: w.mfaSudo(u),
				Body: map[string]any{"kind": "steam", "name": "Matrix created"}}
		},
		"updateIdentityProvider": func(c string, _ paneltest.User) paneltest.Request {
			w.n++
			return paneltest.Request{Method: http.MethodPatch, Path: provider + "/" + w.idpUpdate, Cookie: c,
				Body: map[string]any{"name": fmt.Sprintf("Matrix Steam %d", w.n)}}
		},
		"deleteIdentityProvider": func(c string, _ paneltest.User) paneltest.Request {
			id := ids.New(ids.IdentityProvider)
			if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO auth.identity_providers (id, kind, name, created_at, updated_at)
				VALUES ($1, 'steam', 'Matrix doomed', now(), now())`, id); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: http.MethodDelete, Path: provider + "/" + id, Cookie: c}
		},
	}
	// The pass without a session gets the bare route (nothing set up, no
	// session cookie).
	params := strings.NewReplacer("{idp_id}", w.idpLogin, "{identity_id}", ids.New(ids.Identity))
	for _, rule := range permissions.Rules() {
		build, ok := requests[rule.OperationID]
		if !ok || !rule.Authenticated {
			continue
		}
		path := params.Replace(rule.Path)
		requests[rule.OperationID] = func(c string, u paneltest.User) paneltest.Request {
			if c == "" {
				return paneltest.Request{Method: rule.Method, Path: path}
			}
			return build(c, u)
		}
	}
	return requests
}

const matrixApplicationKeyScope = permissions.AdminAuditRead

// apiKeyRequests are the TASK-0084 rows (SPEC-0009 D9, D16, D17, D41,
// D56): the creations and deletions run in sudo mode on a fresh session
// (mfaSudo); a deletion targets a key inserted for the row (an account key
// of the caller, an application key of the root admin); after each row
// every key is removed again, so the D56 limits never decide a row.
// Creating an application key requires the route grant and the requested
// key-grantable scope.
func (w *world) apiKeyRequests() map[string]func(string, paneltest.User) paneltest.Request {
	insert := func(kind, userID string) string {
		id := ids.New(ids.Key)
		var scopes []string
		if kind == "application" {
			scopes = []string{string(matrixApplicationKeyScope)}
		}
		if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO auth.api_keys (id, kind, user_id, prefix, key_sha256, description, scopes, created_at)
			VALUES ($1, $2, $3, translate(substr(md5($1), 1, 8), '0189', 'wxyz'), sha256(convert_to($1, 'UTF8')), 'matrix', $4, now())`, id, kind, userID, scopes); err != nil {
			w.p.T.Fatal(err)
		}
		return id
	}
	clear := func(paneltest.User) {
		if _, err := w.p.Pool.Exec(context.Background(), "DELETE FROM auth.api_keys"); err != nil {
			w.p.T.Fatal(err)
		}
	}
	const account, application = "/api/client/account/api-keys", "/api/application/api-keys"
	requests := map[string]func(string, paneltest.User) paneltest.Request{
		"listAccountApiKeys": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: account, Cookie: c}
		},
		"createAccountApiKey": func(_ string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: account, Cookie: w.mfaSudo(u), Body: map[string]any{"description": "matrix"}}
		},
		"deleteAccountApiKey": func(_ string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodDelete, Path: account + "/" + insert("account", u.ID), Cookie: w.mfaSudo(u)}
		},
		"listApplicationApiKeys": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: application, Cookie: c}
		},
		"createApplicationApiKey": func(_ string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: application, Cookie: w.mfaSudo(u),
				Body: map[string]any{"description": "matrix", "scopes": []string{string(matrixApplicationKeyScope)}}}
		},
		"deleteApplicationApiKey": func(_ string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodDelete, Path: application + "/" + insert("application", w.root.ID), Cookie: w.mfaSudo(u)}
		},
	}
	params := strings.NewReplacer("{key_id}", ids.New(ids.Key))
	for _, rule := range permissions.Rules() {
		build, ok := requests[rule.OperationID]
		if !ok {
			continue
		}
		w.after[rule.OperationID] = clear
		path := params.Replace(rule.Path)
		requests[rule.OperationID] = func(c string, u paneltest.User) paneltest.Request {
			if c == "" {
				return paneltest.Request{Method: rule.Method, Path: path}
			}
			return build(c, u)
		}
	}
	return requests
}

// TASK-0090 F6 (SPEC-0010 D25, D33): an application key on
// resetAdminUserMfa is refused with 403 api_key_not_allowed although the
// route's class (application) admits application keys: the operation needs
// a session in sudo mode, which a key never has. The same key reaches
// another application route of its scopes.
func TestApplicationKeyRefusedOnResetAdminUserMfa(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("f6root", true)
	target := p.CreateUser("f6target", false)
	sudo := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: p.Login(root),
		Body: map[string]string{"method": "password", "password": root.Password}})
	if sudo.Status != http.StatusOK {
		t.Fatalf("sudo: %d %s", sudo.Status, sudo.Body)
	}
	created := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: sessionCookie(sudo),
		Body: map[string]any{"description": "f6", "scopes": []string{string(permissions.AdminUsersManage), string(permissions.AdminNodesRead)}}})
	var key struct {
		Key string `json:"key"`
	}
	created.JSON(t, &key)
	if created.Status != http.StatusCreated || key.Key == "" {
		t.Fatalf("create: %d %s", created.Status, created.Body)
	}
	bearer := map[string]string{"Authorization": "Bearer " + key.Key}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/users/" + target.ID + "/mfa/reset", Headers: bearer})
	if res.Status != http.StatusForbidden || res.Code() != string(apierrors.ApiKeyNotAllowed) {
		t.Fatalf("resetAdminUserMfa with an application key: %d %s", res.Status, res.Body)
	}
	if codes, _ := apierrors.OperationErrors("resetAdminUserMfa"); !slices.Contains(codes, apierrors.ApiKeyNotAllowed) {
		t.Fatal("api_key_not_allowed is not in resetAdminUserMfa's x-halvo-errors")
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes", Headers: bearer}); res.Status != http.StatusOK {
		t.Fatalf("listNodes with the same key: %d %s", res.Status, res.Body)
	}
}

// accountRequests are the TASK-0085 operations (SPEC-0009 D25, D26, D33,
// D46): updateAccount changes the scrollback to a new value on every call
// (so it records account:profile.update); requestEmailChange asks for a
// fresh address in a fresh sudo session of the caller (its factors and
// its 24 h window are cleared first); confirmEmailChange and deleteAccount act on a fresh
// throwaway user each, whose request and sudo login happen before the
// matrix reads the activity cursor.
func (w *world) accountRequests() map[string]func(string, paneltest.User) paneltest.Request {
	ctx := context.Background()
	n := 0
	fresh := func(prefix string) paneltest.User {
		n++
		w.resetRates()
		return w.p.CreateUser(fmt.Sprintf("matrix-%s-%d", prefix, n), false)
	}
	return map[string]func(string, paneltest.User) paneltest.Request{
		"getAccount": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: c}
		},
		"markDashboardSeen": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/dashboard-seen", Cookie: c}
		},
		"getActivitySummary": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/activity/summary?since=" + w.p.Clock.Now().Add(-time.Hour).UTC().Format(time.RFC3339), Cookie: c}
		},
		// TASK-0179 (SPEC-0010 D53).
		"getAccountAdminGrants": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/admin-grants", Cookie: c}
		},
		"updateAccount": func(c string, _ paneltest.User) paneltest.Request {
			n++
			return paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account", Cookie: c,
				Body: map[string]any{"preferences": map[string]any{"console_scrollback": 500 + n%99000}}}
		},
		"requestEmailChange": func(_ string, u paneltest.User) paneltest.Request {
			n++
			// A factor left by an earlier row would make the fresh password
			// login mfa_pending.
			w.clearMfa(u)
			w.clearPasskeys(u)
			if _, err := w.p.Pool.Exec(ctx, "DELETE FROM auth.account_changes WHERE user_id = $1", u.ID); err != nil {
				w.p.T.Fatal(err)
			}
			w.authMail.SetConfigured(true)
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/email", Cookie: w.mfaSudo(u),
				Body: map[string]string{"email": fmt.Sprintf("matrix-change-%d@example.test", n)}}
		},
		"confirmEmailChange": func(string, paneltest.User) paneltest.Request {
			v := fresh("confirm")
			w.authMail.SetConfigured(true)
			sess, _, err := w.p.App.Auth.Authenticate(ctx, secret.New(w.mfaSudo(v)))
			if err != nil {
				w.p.T.Fatal(err)
			}
			if err := w.p.App.Auth.RequestEmailChange(ctx, sess, fmt.Sprintf("matrix-confirmed-%d@example.test", n), auth.Client{}); err != nil {
				w.p.T.Fatal(err)
			}
			tok := w.authMail.Last(w.p.T, auth.TemplateEmailChangeConfirm, v.ID).Token
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/email/confirm",
				Body: map[string]string{"token": tok.Reveal()}}
		},
		"deleteAccount": func(string, paneltest.User) paneltest.Request {
			v := fresh("delete")
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account", Cookie: w.mfaSudo(v),
				Body: map[string]string{"password": v.Password}}
		},
	}
}

// sshKeyRequests are the TASK-0151 rows (SPEC-0009 D9, D21, D23, D42): the
// creation and the removal run in sudo mode on a fresh session (mfaSudo);
// a removal targets a key inserted for the row; after each row every SSH
// key is removed again (the 50-key limit never decides a row) and the SFTP
// switch is reset, so every updateAccountSftp changes it (and records
// account:sftp.update).
func (w *world) sshKeyRequests() map[string]func(string, paneltest.User) paneltest.Request {
	ctx := context.Background()
	line := func() (string, ssh.PublicKey) {
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			w.p.T.Fatal(err)
		}
		k, err := ssh.NewPublicKey(pub)
		if err != nil {
			w.p.T.Fatal(err)
		}
		return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))) + " matrix@example.test", k
	}
	insert := func(userID string) string {
		_, k := line()
		id := ids.New(ids.SSHKey)
		if _, err := w.p.Pool.Exec(ctx, `INSERT INTO auth.ssh_keys (id, user_id, name, key_type, public_key, fingerprint, created_at)
			VALUES ($1, $2, 'matrix', $3, $4, $5, now())`, id, userID, k.Type(), k.Marshal(), ssh.FingerprintSHA256(k)); err != nil {
			w.p.T.Fatal(err)
		}
		return id
	}
	clear := func(paneltest.User) {
		if _, err := w.p.Pool.Exec(ctx, "DELETE FROM auth.ssh_keys"); err != nil {
			w.p.T.Fatal(err)
		}
		if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.account_preferences SET sftp_password_login = true"); err != nil {
			w.p.T.Fatal(err)
		}
	}
	const base = "/api/client/account/ssh-keys"
	requests := map[string]func(string, paneltest.User) paneltest.Request{
		"listSshKeys": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: base, Cookie: c}
		},
		"createSshKey": func(_ string, u paneltest.User) paneltest.Request {
			l, _ := line()
			return paneltest.Request{Method: http.MethodPost, Path: base, Cookie: w.mfaSudo(u), Body: map[string]any{"name": "matrix", "public_key": l}}
		},
		"deleteSshKey": func(_ string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodDelete, Path: base + "/" + insert(u.ID), Cookie: w.mfaSudo(u)}
		},
		"updateAccountSftp": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account/sftp", Cookie: c, Body: map[string]any{"password_login": false}}
		},
	}
	params := strings.NewReplacer("{ssh_key_id}", ids.New(ids.SSHKey))
	for _, rule := range permissions.Rules() {
		build, ok := requests[rule.OperationID]
		if !ok {
			continue
		}
		w.after[rule.OperationID] = clear
		path := params.Replace(rule.Path)
		requests[rule.OperationID] = func(c string, u paneltest.User) paneltest.Request {
			if c == "" {
				return paneltest.Request{Method: rule.Method, Path: path}
			}
			return build(c, u)
		}
	}
	return requests
}

// captchaRequests are the TASK-0152 rows (SPEC-0009 D15, D38, D48): the
// challenge route is primary_login (no session and every session state
// admitted, keys refused); the matrix runs with the product default
// auth.captcha = off (D59), so the row answers kind off and charges no
// issuance limit.
func (w *world) captchaRequests() map[string]func(string, paneltest.User) paneltest.Request {
	return map[string]func(string, paneltest.User) paneltest.Request{
		"getCaptchaChallenge": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/captcha?purpose=login", Cookie: c}
		},
	}
}

// SPEC-0010 AC-02 (TASK-0091): role-based fake grants. roleMatrixGrants is
// minusGrants with one delegated admin, a non-root user whose admin grants
// are those of an unrestricted role holding every key grantable to roles
// except the removed one, expanded under the catalog implications
// (§ Permission implications); roles grant nothing in the server scope.
type roleMatrixGrants struct {
	*minusGrants
	delegate string
}

func (g *roleMatrixGrants) Grants(ctx context.Context, s authz.Subject, r authz.Resource) ([]permissions.Permission, error) {
	if s.UserID != g.delegate {
		return g.minusGrants.Grants(ctx, s, r)
	}
	if r.Scope != permissions.AdminScope {
		return nil, nil
	}
	return g.delegated(), nil
}

// delegated is the delegate's grant set under the current removal.
func (g *roleMatrixGrants) delegated() []permissions.Permission {
	g.mu.Lock()
	removed := g.removed
	g.mu.Unlock()
	var keys []permissions.Permission
	for _, p := range permissions.All() {
		if authz.GrantableToAdminRoles(p) && p != removed {
			keys = append(keys, p)
		}
	}
	return permissions.Expand(keys...)
}

// expectDelegate is the expected outcome of an admin rule for the
// delegate holding held: its permission (the handler's key for a pending
// read) held through the role or an implying key, except the operations a
// role never reaches (the auth-trust class needs a human root session,
// SPEC-0010 D25, SPEC-0009 D49).
func expectDelegate(rule permissions.Rule, held []permissions.Permission) string {
	if old, pending := spec0010PendingReadOperations[rule.OperationID]; pending {
		rule.Permission = old
	}
	if class, _ := permissions.OperationClass(rule.OperationID); class == permissions.ClassAuthTrust {
		return "403"
	}
	need := []permissions.Permission{rule.Permission}
	if rule.WhenPresent {
		need = append(need, permissions.AdminServersCreate)
	}
	if rule.OperationID == "restoreAdminBackup" || rule.OperationID == "setServerMounts" {
		need = append(need, permissions.AdminServersRead)
	}
	if rule.OperationID == "setAdminUserServersSuspension" {
		need = append(need, permissions.AdminServersSuspend)
	}
	if rule.OperationID == "createApplicationApiKey" {
		need = append(need, matrixApplicationKeyScope)
	}
	for _, p := range need {
		if !slices.Contains(held, p) {
			return "403"
		}
	}
	if rule.OperationID == "getEggImport" || rule.OperationID == "confirmEggImport" {
		return "404" // the matrix's previews are the root admin's; a preview is its creator's alone
	}
	// SPEC-0012 (TASK-0114): the listed node must be readable.
	if rule.OperationID == "startNodeUpdates" && !slices.Contains(held, permissions.AdminNodesRead) {
		return "404"
	}
	return admitted(rule)
}

// SPEC-0010 AC-02 (D1, D3, D30, S-01, P-PERM-02; TASK-0091): every admin
// operation of the generated table, called by a delegated admin (a role
// holder without the root flag) with role-based fake grants that remove one
// role key at a time: the operation is allowed exactly when the role still
// grants its permission, directly or through an implication (a role
// without admin.servers.read but with a fine-grained server key still
// reads servers), and refused with 403 otherwise; no handler requires the
// root flag where the contract names a permission.
//
// TASK-0182: like TestPermissionMatrix, the removal passes run on
// adminRoleMatrixShards independent worlds at once, serially within a shard.
// AC: SPEC-0010 AC-02
func TestAdminRoleMatrix(t *testing.T) {
	removals := []permissions.Permission{""}
	for _, p := range permissions.All() {
		if authz.GrantableToAdminRoles(p) {
			removals = append(removals, p)
		}
	}
	runShards(t, removals, adminRoleMatrixShards, func(t *testing.T, _ int, passes []permissions.Permission) {
		adminRoleMatrixShard(t, passes)
	})
}

// adminRoleMatrixShard is one world of TestAdminRoleMatrix running the
// removal passes in removals.
func adminRoleMatrixShard(t *testing.T, removals []permissions.Permission) {
	g := &roleMatrixGrants{minusGrants: &minusGrants{}}
	web := paneltest.NewFakeWeb(t, matrixWeb(t))
	host := web.PublicHost()
	p := paneltest.New(t, paneltest.Options{Grants: g, EggFetch: web.Config, Integrations: web.Config})
	root := p.CreateUser("root", true)
	owner := p.CreateUser("owner", false)
	delegate := p.CreateUser("delegate", false)
	g.delegate = delegate.ID
	d := p.EnrollNode("matrix")
	d.MustHello(t)
	w := &world{p: p, g: g.minusGrants, nodeID: d.NodeID, owner: owner, root: root, fetchURL: "https://" + host + "/egg.json",
		subuserID: ids.New(ids.Subuser), member: p.CreateUser("member", false), member2: p.CreateUser("member2", false)}
	_, w.authMail = authfake.Install(p)
	w.installMfa()
	w.installPasskeys()
	w.installIdentities(p.CreateUser("stranger", false))
	rootCookie := p.Login(root)
	w.eggID = w.freshEgg()
	w.serverID, _ = p.CreateServer(rootCookie, d.NodeID, owner.ID)
	w.victimID, _ = p.CreateServer(rootCookie, d.NodeID, owner.ID)
	// A role holds no server grants, so its node has no servers;
	// TestNodePowerPermissions covers them.
	w.powerNode(rootCookie, "")
	w.allocID = w.freeAlloc(w.serverID)
	if _, err := p.Pool.Exec(context.Background(), `UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline',
		primary_allocation_id = $2, allocation_limit = 100 WHERE id = $1`, w.serverID, w.allocID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET auto_allocation_enabled = true,
		auto_allocation_port_start = 30000, auto_allocation_port_end = 30100 WHERE id = $1`, d.NodeID); err != nil {
		t.Fatal(err)
	}
	// The role writer re-checks the grant rule with the stored grants under
	// its locks: the delegate also holds a stored unrestricted role with
	// every key grantable to roles, so the fake grants decide every
	// operation's permission.
	var all []string
	for _, p := range permissions.All() {
		if authz.GrantableToAdminRoles(p) {
			all = append(all, string(p))
		}
	}
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	roleName := "matrix delegate"
	full, err := p.App.Roles.Create(context.Background(), rootSubj, authz.RoleInput{Name: &roleName, Permissions: &all})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.App.Roles.AssignRoles(context.Background(), rootSubj, delegate.ID, []string{full.ID}); err != nil {
		t.Fatal(err)
	}
	reqs := w.requests()
	cookie := p.Login(delegate)
	var adminRules []permissions.Rule
	for _, r := range permissions.Rules() {
		if d, _ := permissions.Describe(r.Permission); d.Scope == permissions.AdminScope && !spec0010StubbedOperations[r.OperationID] && !spec0009StubbedOperations[r.OperationID] && !spec0011StubbedOperations[r.OperationID] && !spec0012StubbedOperations[r.OperationID] && !spec0013StubbedOperations[r.OperationID] && !spec0014StubbedOperations[r.OperationID] && !spec0015WowStubbedOperations[r.OperationID] && !task0508StubbedOperations[r.OperationID] {
			adminRules = append(adminRules, r)
		}
	}
	if len(adminRules) < 80 {
		t.Fatalf("only %d admin rules", len(adminRules))
	}
	for _, removed := range removals {
		if _, err := p.Pool.Exec(context.Background(), `DELETE FROM backups.targets t WHERE NOT t.is_default
			AND NOT EXISTS (SELECT 1 FROM backups.repositories r WHERE r.target_id=t.id)
			AND NOT EXISTS (SELECT 1 FROM backups.target_nodes n WHERE n.target_id=t.id)`); err != nil {
			t.Fatal(err)
		}
		g.set(removed)
		held := g.delegated()
		for _, r := range adminRules {
			switch r.OperationID {
			case "createBackup", "createBackupDownload", "restoreBackup", "restoreAdminBackup", "createBackupComparison", "restoreBackupWithSafetyBackup":
				w.resetBackupConflicts()
			}
			res := p.Do(reqs[ruleKey(r)](cookie, delegate))
			if c := sessionCookie(res); c != "" && res.Status < 300 {
				cookie = c
			}
			if after := w.after[r.OperationID]; after != nil {
				after(delegate)
			}
			if r.OperationID == "createServer" && res.Status == http.StatusCreated {
				w.discardCreatedServer(res)
			}
			if r.OperationID == "restoreAdminBackup" {
				w.resetBackupConflicts()
			}
			want, got := expectDelegate(r, held), outcome(res.Status)
			if got != want {
				t.Errorf("%s as a delegated admin without %q: %s (%s), want %s", ruleKey(r), removed, got, res.Body, want)
			}
		}
	}
}

// spec0011StubbedOperations are the SPEC-0011 contract stubs (TASK-0103,
// D21) in internal/panel/servers/http/spec0011_stubs.go, grouped by owner
// task; each owner removes its operations when it replaces the stubs and
// adds its matrix rows (TASK-0105: also the x-halvo-transfer conflict rows,
// D29).
var spec0011StubbedOperations = map[string]bool{
	// TASK-0105 replaced the transfer stubs (transfer_matrix_test.go) and
	// TASK-0106 the mount stubs (mount_matrix_test.go).
}

// A SPEC-0011 stub records no event either; its OperationEvents entry is
// final (D42) and is checked again once the owner removes the stub.
func init() {
	for op := range spec0011StubbedOperations {
		if _, mapped := activitytest.OperationEvents[op]; mapped {
			matrixNoOp[op] = "SPEC-0011 contract stub (501 until its owner task)"
		}
	}
}

// spec0011StubRequests builds one request per SPEC-0011 stub with
// well-formed path parameters, so the generated router reaches the stub.
func (w *world) spec0011StubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	params := strings.NewReplacer("{server_id}", ids.New(ids.Server), "{batch_id}", ids.New(ids.TransferBatch), "{mount_id}", ids.New(ids.Mount))
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if !spec0011StubbedOperations[rule.OperationID] {
			continue
		}
		path := params.Replace(rule.Path)
		requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: rule.Method, Path: path, Cookie: cookie}
		}
	}
	return requests
}

// SPEC-0011 AC-01 (TASK-0103): every stub is a method of servershttp.Handlers
// with exactly one generated rule, answers 501 problem+json without reading
// the body or touching a service (a handler without services and an
// unreadable body prove it), and the stub set is the whole SPEC-0011
// operation delta of the generated table.
// AC: SPEC-0011 AC-01
func TestSPEC0011StubsDoNotReadBodies(t *testing.T) {
	t.Parallel()
	// TASK-0106 AC-2: TASK-0105 and TASK-0106 replaced every stub.
	if len(spec0011StubbedOperations) != 0 {
		t.Fatal("SPEC-0011 stubs left")
	}
	h := reflect.ValueOf(servershttp.New(nil, nil, nil))
	for id := range spec0011StubbedOperations {
		t.Run(id, func(t *testing.T) {
			if len(permissions.OperationRules(id)) != 1 {
				t.Fatal("stub without exactly one generated rule")
			}
			if _, ok := permissions.OperationClass(id); !ok {
				t.Fatal("stub without an access class")
			}
			method := h.MethodByName(strings.ToUpper(id[:1]) + id[1:])
			if !method.IsValid() {
				t.Fatal("missing stub")
			}
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
			r.Body = backupUnreadBody{t}
			args := []reflect.Value{reflect.ValueOf(w), reflect.ValueOf(r)}
			for i := 2; i < method.Type().NumIn(); i++ {
				args = append(args, reflect.Zero(method.Type().In(i)))
			}
			method.Call(args)
			if w.Code != http.StatusNotImplemented || w.Header().Get("Content-Type") != "application/problem+json" || !strings.Contains(w.Body.String(), string(apierrors.NotImplemented)) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}

// SPEC-0011 AC-01, D21: through the wiring, every stub route reaches the
// generated router and its stub (501), never the 404 fallback, for a root
// session.
// AC: SPEC-0011 AC-01
func TestSPEC0011StubsReachTheRouter(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	w := &world{p: p}
	for id, request := range w.spec0011StubRequests() {
		res := p.Do(request(cookie, root))
		if res.Status != http.StatusNotImplemented || res.Code() != string(apierrors.NotImplemented) {
			t.Errorf("%s: %d %s, want 501 not_implemented", id, res.Status, res.Body)
		}
	}
}

// spec0012StubbedOperations are the SPEC-0012 contract stubs (TASK-0111,
// D27) in internal/panel/platform/http/spec0012_stubs.go, grouped by owner
// task; each owner removes its operations when it replaces the stubs and adds
// its matrix rows.
var spec0012StubbedOperations = map[string]bool{
	// TASK-0114 (updates) replaced its five stubs (update_matrix_test.go),
	// TASK-0116 (setup, egg index, mail delivery status) its eleven
	// (task0116Operations, task0116_matrix_test.go): none is left.
}

// A SPEC-0012 stub records no event either; its OperationEvents entry is
// final (D47(5)) and is checked again once the owner removes the stub.
func init() {
	for op := range spec0012StubbedOperations {
		if _, mapped := activitytest.OperationEvents[op]; mapped {
			matrixNoOp[op] = "SPEC-0012 contract stub (501 until its owner task)"
		}
	}
}

// spec0012StubRequests builds one request per SPEC-0012 stub with
// well-formed path parameters, so the generated router reaches the stub.
func (w *world) spec0012StubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	params := strings.NewReplacer("{run_id}", ids.New(ids.UpdateRun), "{source_id}", ids.New(ids.EggIndexSource), "{index_egg_id}", "paper", "{step}", "language")
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if !spec0012StubbedOperations[rule.OperationID] {
			continue
		}
		path := params.Replace(rule.Path)
		requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: rule.Method, Path: path, Cookie: cookie}
		}
	}
	return requests
}

// SPEC-0012 AC-01 (TASK-0111): every stub is a method of
// platformhttp.Handlers with exactly one generated rule and an access class,
// answers 501 problem+json without reading the body, setting a cookie or
// touching a service (a handler without services and an unreadable body
// prove it), and the stub set is the whole SPEC-0012 operation delta.
// AC: SPEC-0012 AC-01
func TestSPEC0012StubsDoNotReadBodies(t *testing.T) {
	t.Parallel()
	// Every stub is replaced: TASK-0114's five update operations and
	// TASK-0116's eleven.
	if len(spec0012StubbedOperations) != 0 || len(task0116Operations) != 11 {
		t.Fatal("incomplete SPEC-0012 operation set")
	}
	h := reflect.ValueOf(platformhttp.New(nil))
	for _, id := range task0116Operations {
		if !h.MethodByName(strings.ToUpper(id[:1]) + id[1:]).IsValid() {
			t.Fatalf("%s: implemented by TASK-0116, but no method", id)
		}
	}
	for id := range spec0012StubbedOperations {
		t.Run(id, func(t *testing.T) {
			if len(permissions.OperationRules(id)) != 1 {
				t.Fatal("stub without exactly one generated rule")
			}
			if _, ok := permissions.OperationClass(id); !ok {
				t.Fatal("stub without an access class")
			}
			method := h.MethodByName(strings.ToUpper(id[:1]) + id[1:])
			if !method.IsValid() {
				t.Fatal("missing stub")
			}
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
			r.Body = backupUnreadBody{t}
			args := []reflect.Value{reflect.ValueOf(w), reflect.ValueOf(r)}
			for i := 2; i < method.Type().NumIn(); i++ {
				args = append(args, reflect.Zero(method.Type().In(i)))
			}
			method.Call(args)
			if w.Code != http.StatusNotImplemented || w.Header().Get("Content-Type") != "application/problem+json" || !strings.Contains(w.Body.String(), string(apierrors.NotImplemented)) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if c := w.Header().Values("Set-Cookie"); len(c) != 0 {
				t.Fatalf("stub sets a cookie: %v", c)
			}
		})
	}
}

// SPEC-0012 AC-01, D27: through the wiring, every stub route reaches the
// generated router and its stub (501), never the 404 fallback: the
// application routes for a root session, the setup routes (setup_session
// class, security: []) without any session.
// AC: SPEC-0012 AC-01
func TestSPEC0012StubsReachTheRouter(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	w := &world{p: p}
	for id, request := range w.spec0012StubRequests() {
		rules := permissions.OperationRules(id)
		as := cookie
		if !rules[0].Authenticated {
			as = ""
		}
		res := p.Do(request(as, root))
		if res.Status != http.StatusNotImplemented || res.Code() != string(apierrors.NotImplemented) {
			t.Errorf("%s: %d %s, want 501 not_implemented", id, res.Status, res.Body)
		}
	}
}

// SPEC-0012 D45(9), SPEC-0009 D38: no API key reaches a setup route; a Bearer
// header in any spelling is refused with 403 api_key_not_allowed before the
// handler, without reading the key; a proxy's Basic header reaches the
// handler (TASK-0116: the implemented setup routes).
func TestSPEC0012SetupRoutesRefuseKeys(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{SetupTLS: func(*http.Request) bool { return true }})
	w := &world{p: p}
	setup := 0
	requests := w.task0116Requests()
	for id, request := range requests {
		if class, _ := permissions.OperationClass(id); class != permissions.ClassSetupSession {
			continue
		}
		setup++
		for _, header := range []string{"Bearer halvo_a_not-a-real-key", "bearer x", "BEARER", "  Bearer\tx"} {
			req := request("", paneltest.User{})
			req.Headers = map[string]string{"Authorization": header}
			for k, v := range request("", paneltest.User{}).Headers {
				req.Headers[k] = v
			}
			res := p.Do(req)
			if res.Status != http.StatusForbidden || res.Code() != string(apierrors.ApiKeyNotAllowed) {
				t.Errorf("%s with %q: %d %s, want 403 api_key_not_allowed", id, header, res.Status, res.Body)
			}
		}
		req := request("", paneltest.User{})
		if req.Headers == nil {
			req.Headers = map[string]string{}
		}
		req.Headers["Authorization"] = "Basic dXNlcjpwdw=="
		if res := p.Do(req); res.Status >= 300 {
			t.Errorf("%s with a proxy's Basic header: %d %s, want the handler", id, res.Status, res.Body)
		}
	}
	if setup != 5 {
		t.Fatalf("%d setup routes, want 5", setup)
	}
}

// spec0013StubbedOperations were the SPEC-0013 contract stubs (TASK-0120,
// D20), all owned by TASK-0123 (notifications and banners), which replaced
// them (task0123Operations, notification_matrix_test.go): none is left.
var spec0013StubbedOperations = map[string]bool{}

// A SPEC-0013 stub records no event either; its OperationEvents entry is
// final (D30(1)) and is checked again once the owner removes the stub.
func init() {
	for op := range spec0013StubbedOperations {
		if _, mapped := activitytest.OperationEvents[op]; mapped {
			matrixNoOp[op] = "SPEC-0013 contract stub (501 until its owner task)"
		}
	}
}

// spec0013StubRequests builds one request per SPEC-0013 stub with
// well-formed path parameters, so the generated router reaches the stub.
func (w *world) spec0013StubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	params := strings.NewReplacer("{banner_id}", ids.New(ids.Banner))
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if !spec0013StubbedOperations[rule.OperationID] {
			continue
		}
		path := params.Replace(rule.Path)
		requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: rule.Method, Path: path, Cookie: cookie}
		}
	}
	return requests
}

// SPEC-0013 AC-01 (TASK-0120): every stub is a method of servershttp.Handlers
// with exactly one generated rule and an access class, answers 501
// problem+json without reading the body, setting a cookie or touching a
// service (a handler without services and an unreadable body prove it), and
// the stub set is the whole SPEC-0013 operation delta of the generated table.
// AC: SPEC-0013 AC-01
func TestSPEC0013StubsDoNotReadBodies(t *testing.T) {
	t.Parallel()
	// Every stub is replaced: TASK-0123's seven operations.
	if len(spec0013StubbedOperations) != 0 || len(task0123Operations) != 7 {
		t.Fatal("incomplete SPEC-0013 operation set")
	}
	h := reflect.ValueOf(servershttp.New(nil, nil, nil))
	for id := range spec0013StubbedOperations {
		t.Run(id, func(t *testing.T) {
			if len(permissions.OperationRules(id)) != 1 {
				t.Fatal("stub without exactly one generated rule")
			}
			if _, ok := permissions.OperationClass(id); !ok {
				t.Fatal("stub without an access class")
			}
			method := h.MethodByName(strings.ToUpper(id[:1]) + id[1:])
			if !method.IsValid() {
				t.Fatal("missing stub")
			}
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
			r.Body = backupUnreadBody{t}
			args := []reflect.Value{reflect.ValueOf(w), reflect.ValueOf(r)}
			for i := 2; i < method.Type().NumIn(); i++ {
				args = append(args, reflect.Zero(method.Type().In(i)))
			}
			method.Call(args)
			if w.Code != http.StatusNotImplemented || w.Header().Get("Content-Type") != "application/problem+json" || !strings.Contains(w.Body.String(), string(apierrors.NotImplemented)) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if c := w.Header().Values("Set-Cookie"); len(c) != 0 {
				t.Fatalf("stub sets a cookie: %v", c)
			}
		})
	}
}

// SPEC-0013 AC-01, D20: through the wiring, every stub route reaches the
// generated router and its stub (501), never the 404 fallback, for a root
// session.
// AC: SPEC-0013 AC-01
func TestSPEC0013StubsReachTheRouter(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	w := &world{p: p}
	reached := 0
	for id, request := range w.spec0013StubRequests() {
		reached++
		res := p.Do(request(cookie, root))
		if res.Status != http.StatusNotImplemented || res.Code() != string(apierrors.NotImplemented) {
			t.Errorf("%s: %d %s, want 501 not_implemented", id, res.Status, res.Body)
		}
	}
	if reached != len(spec0013StubbedOperations) {
		t.Fatalf("%d stub routes, want %d", reached, len(spec0013StubbedOperations))
	}
}

// spec0014StubbedOperations were the SPEC-0014 contract stubs (TASK-0128,
// D29), both owned by TASK-0136 (createInstallLogToken, getNodeStats),
// which replaced them (spec0014Requests): none is left. Neither is a
// recorded write operation (createInstallLogToken is not_recorded,
// getNodeStats a read, D64), so no matrixNoOp entry is needed.
var spec0014StubbedOperations = map[string]bool{}

// spec0014Requests are the matrix requests of the SPEC-0014 panel
// operations TASK-0136 implements.
func (w *world) spec0014Requests() map[string]func(string, paneltest.User) paneltest.Request {
	return map[string]func(string, paneltest.User) paneltest.Request{
		"createInstallLogToken": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.serverID + "/install-log-token", Cookie: c}
		},
		"getNodeStats": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + w.nodeID + "/stats", Cookie: c}
		},
	}
}

// SPEC-0014 AC-01, AC-09 (TASK-0136): every panel stub is replaced.
// AC: SPEC-0014 AC-01
// AC: SPEC-0014 AC-09
func TestSPEC0014StubsAreGone(t *testing.T) {
	t.Parallel()
	if len(spec0014StubbedOperations) != 0 {
		t.Fatal("SPEC-0014 panel stubs left")
	}
	for _, id := range []string{"createInstallLogToken", "getNodeStats"} {
		if len(permissions.OperationRules(id)) != 1 {
			t.Fatalf("%s: not exactly one generated rule", id)
		}
	}
}

// All SPEC-0015 wow operations are implemented by W2 and W4.
var spec0015WowStubbedOperations = map[string]bool{}

// Any remaining recorded stub must record no event until implemented.
func init() {
	for op := range spec0015WowStubbedOperations {
		if _, mapped := activitytest.OperationEvents[op]; mapped {
			matrixNoOp[op] = "SPEC-0015 wow contract stub (501 until its implementation task)"
		}
	}
}

// spec0015WowStubRequests builds one request per stub with well-formed
// path and query parameters, so the generated router reaches the stub.
func (w *world) spec0015WowStubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	server := w.serverID
	if server == "" {
		server = ids.New(ids.Server) // a well-formed ID reaches the stub
	}
	params := strings.NewReplacer("{server_id}", server, "{backup_id}", ids.New(ids.Backup))
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if !spec0015WowStubbedOperations[rule.OperationID] {
			continue
		}
		path := params.Replace(rule.Path)
		requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: rule.Method, Path: path, Cookie: cookie}
		}
	}
	return requests
}

// TASK-0450 AC-05: every wow stub has exactly one generated rule and an
// access class and, through the wiring, reaches the generated router and
// its stub (501 problem+json, no cookie), never the 404 fallback, for a
// root session. A stub never reads a request body (spec0015_wow_stubs.go).
// AC: SPEC-0015 AC-13
func TestSPEC0015WowStubsReachTheRouter(t *testing.T) {
	parallelPanelTest(t)
	for id := range spec0015WowStubbedOperations {
		if len(permissions.OperationRules(id)) != 1 {
			t.Fatalf("%s: stub without exactly one generated rule", id)
		}
		if _, ok := permissions.OperationClass(id); !ok {
			t.Fatalf("%s: stub without an access class", id)
		}
	}
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	w := &world{p: p}
	reached := 0
	for id, request := range w.spec0015WowStubRequests() {
		reached++
		res := p.Do(request(cookie, root))
		if res.Status != http.StatusNotImplemented || res.Code() != string(apierrors.NotImplemented) {
			t.Errorf("%s: %d %s, want 501 not_implemented", id, res.Status, res.Body)
		}
		if c := sessionCookie(res); c != "" {
			t.Errorf("%s: stub sets a session cookie", id)
		}
	}
	if reached != len(spec0015WowStubbedOperations) {
		t.Fatalf("%d stub routes, want %d", reached, len(spec0015WowStubbedOperations))
	}
}

// safetyBackupRequests exercise the implemented D38/D39 routes with bounded,
// independent fixtures. Rate history is aged only by the matrix fixture.
func (w *world) safetyBackupRequests() map[string]func(string, paneltest.User) paneltest.Request {
	return map[string]func(string, paneltest.User) paneltest.Request{
		"createBackupComparison": func(c string, _ paneltest.User) paneltest.Request {
			w.installDone()
			if _, err := w.p.Pool.Exec(context.Background(), `UPDATE backups.comparisons SET state='failed',created_at=$2 WHERE server_id=$1`, w.serverID, w.p.Clock.Now().Add(-2*time.Hour)); err != nil {
				w.p.T.Fatal(err)
			}
			if _, err := w.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET last_seen_at=$2,daemon_version='0.92.0' WHERE id=$1`, w.nodeID, w.p.Clock.Now()); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: "POST", Path: w.operationBackupPath() + "/comparison", Cookie: c}
		},
		"getBackupComparison": func(c string, _ paneltest.User) paneltest.Request {
			backup := w.operationBackup()
			if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO backups.comparisons(id,server_id,backup_id,node_id,hello_session,state,created_at) VALUES($1,$2,$3,$4,1,'failed',$5)`, ids.New(ids.BackupComparison), w.serverID, backup, w.nodeID, w.p.Clock.Now()); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: "GET", Path: "/api/client/servers/" + w.serverID + "/backups/" + backup + "/comparison", Cookie: c}
		},
		"restoreBackupWithSafetyBackup": func(c string, _ paneltest.User) paneltest.Request {
			w.installDone()
			if _, err := w.p.Pool.Exec(context.Background(), `UPDATE servers.servers SET backup_limit=1000 WHERE id=$1`, w.serverID); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: "POST", Path: w.operationBackupPath() + "/restore-with-backup", Cookie: c, Body: map[string]any{"mode": "replace"}}
		},
	}
}

// Task: TASK-0452 AC-02
// Task: TASK-0452 AC-03
func TestTASK0452BackupPermissionMatrix(t *testing.T) {
	parallelPanelTest(t)
	g := &minusGrants{}
	p := paneltest.New(t, paneltest.Options{Grants: g})
	root := p.CreateUser("safety-matrix-root", true)
	owner := p.CreateUser("safety-matrix-owner", false)
	stranger := p.CreateUser("safety-matrix-stranger", false)
	cookies := map[string]string{"root": p.Login(root), "owner": p.Login(owner), "stranger": p.Login(stranger)}
	users := map[string]paneltest.User{"root": root, "owner": owner, "stranger": stranger}
	d := p.EnrollNode("safety-matrix")
	d.MustHello(t)
	server, _ := p.CreateServer(cookies["root"], d.NodeID, owner.ID)
	if _, err := p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning='ready',runtime_state='offline' WHERE id=$1`, server); err != nil {
		t.Fatal(err)
	}
	w := &world{p: p, g: g, nodeID: d.NodeID, serverID: server, root: root, owner: owner}
	_ = w.backupRequests()
	requests := w.safetyBackupRequests()
	observed := operationEvents{}
	for _, removed := range []permissions.Permission{"", permissions.ServerDetailsRead, permissions.ServerBackupsRead, permissions.ServerBackupsRestore, permissions.ServerBackupsCreate, permissions.ServerBackupsDelete} {
		g.set(removed)
		for op, request := range requests {
			for who, cookie := range cookies {
				w.resetBackupConflicts()
				req := request(cookie, users[who])
				for _, locked := range []bool{false, true} {
					if locked && op != "restoreBackupWithSafetyBackup" {
						continue
					}
					if op == "restoreBackupWithSafetyBackup" {
						req.Body = map[string]any{"mode": "replace", "pre_backup_locked": locked}
					}
					before := activitytest.LastID(t, p.Pool)
					res := p.Do(req)
					observed.since(t, p.Pool, op, before)
					want := http.StatusAccepted
					if op == "getBackupComparison" {
						want = http.StatusOK
					}
					if who == "stranger" || removed == permissions.ServerDetailsRead {
						want = http.StatusNotFound
					} else if removed == permissions.ServerBackupsRestore || op == "restoreBackupWithSafetyBackup" && (removed == permissions.ServerBackupsCreate || locked && removed == permissions.ServerBackupsDelete) {
						want = http.StatusForbidden
					}
					if res.Status != want {
						t.Errorf("%s as %s without %q locked=%t: %d %s, want %d", op, who, removed, locked, res.Status, res.Body, want)
					}
					if op == "restoreBackupWithSafetyBackup" && !locked {
						w.resetBackupConflicts()
						req = request(cookie, users[who])
					}
				}
			}
		}
	}
	if !observed["restoreBackupWithSafetyBackup"][activity.ServerBackupStart] {
		t.Fatal("safety route recorded no backup start")
	}
}

// Task: TASK-0452 AC-03
func TestTASK0452BackupSubuserPermissionMatrix(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("safety-subuser-root", true)
	owner := p.CreateUser("safety-subuser-owner", false)
	d := p.EnrollNode("safety-subuser")
	d.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), d.NodeID, owner.ID)
	if _, err := p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning='ready',runtime_state='offline' WHERE id=$1`, server); err != nil {
		t.Fatal(err)
	}
	w := &world{p: p, nodeID: d.NodeID, serverID: server, root: root, owner: owner}
	_ = w.backupRequests()
	request := w.safetyBackupRequests()["restoreBackupWithSafetyBackup"]
	for _, tc := range []struct {
		name   string
		grants []string
		locked bool
		want   int
	}{
		{"restore-only", []string{"server.backups.restore"}, false, http.StatusForbidden},
		{"locked-without-delete", []string{"server.backups.restore", "server.backups.create"}, true, http.StatusForbidden},
		{"unlocked-without-delete", []string{"server.backups.restore", "server.backups.create"}, false, http.StatusAccepted},
		{"locked-with-delete", []string{"server.backups.restore", "server.backups.create", "server.backups.delete"}, true, http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			member := p.CreateUser("safety-"+tc.name, false)
			if _, err := p.Pool.Exec(t.Context(), `INSERT INTO authz.subusers(id,server_id,user_id,permissions,created_at,updated_at)
 VALUES($1,$2,$3,$4,$5,$5)`, ids.New(ids.Subuser), server, member.ID, append([]string{"server.details.read"}, tc.grants...), p.Clock.Now()); err != nil {
				t.Fatal(err)
			}
			w.resetBackupConflicts()
			req := request(p.Login(member), member)
			req.Body = map[string]any{"mode": "replace", "pre_backup_locked": tc.locked}
			res := p.Do(req)
			if res.Status != tc.want || tc.want == http.StatusForbidden && res.Code() != string(apierrors.Forbidden) {
				t.Fatalf("subuser grants %v locked=%t: %d %s, want %d", tc.grants, tc.locked, res.Status, res.Body, tc.want)
			}
		})
	}
}

// Task: TASK-0451 AC-03
// Task: TASK-0459 AC-01
// AC: SPEC-0015 AC-13
func TestNodeOutageReadMatrix(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("outage-root", true)
	reader := p.CreateUser("outage-reader", false)
	viewer := p.CreateUser("outage-viewer", false)
	a, b := p.EnrollNode("outage-a"), p.EnrollNode("outage-b")
	a.MustHello(t)
	b.MustHello(t)
	serverID, _ := p.CreateServer(p.Login(root), a.NodeID, viewer.ID)
	start := p.Clock.Now()
	p.Clock.Advance(time.Minute)
	end := p.Clock.Now()
	for _, d := range []*paneltest.Daemon{a, b} {
		if err := p.App.Infra.Touch(t.Context(), d.NodeID, 1); err != nil {
			t.Fatal(err)
		}
	}
	name, keys, scope := "outages on node a", []string{string(permissions.AdminNodesRead)}, authz.OnNodes(a.NodeID)
	subject := authz.Subject{UserID: root.ID, RootAdmin: true}
	role, err := p.App.Roles.Create(t.Context(), subject, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &scope})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.App.Roles.AssignRoles(t.Context(), subject, reader.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	rootCookie, readerCookie, viewerCookie := p.Login(root), p.Login(reader), p.Login(viewer)
	_, readKey := applicationKey(t, p, root, permissions.AdminNodesRead)
	_, manageKey := applicationKey(t, p, root, permissions.AdminNodesManage)
	_, otherKey := applicationKey(t, p, root, permissions.AdminUsersRead)
	_, viewerKey := accountKey(t, p, viewer)
	type node struct {
		ID     string     `json:"id"`
		Start  *time.Time `json:"last_outage_started_at"`
		End    *time.Time `json:"last_outage_ended_at"`
		Status string     `json:"status"`
	}
	const base = "/api/application/nodes"
	for _, tt := range []struct {
		name    string
		path    string
		cookie  string
		headers map[string]string
		status  int
		count   int
	}{
		{"root detail", base + "/" + a.NodeID, rootCookie, nil, 200, 1},
		{"root list", base, rootCookie, nil, 200, 2},
		{"scoped detail", base + "/" + a.NodeID, readerCookie, nil, 200, 1},
		{"scoped other node", base + "/" + b.NodeID, readerCookie, nil, 404, 0},
		{"scoped list", base, readerCookie, nil, 200, 1},
		{"viewer detail", base + "/" + a.NodeID, viewerCookie, nil, 403, 0},
		{"viewer list", base, viewerCookie, nil, 403, 0},
		{"anonymous detail", base + "/" + a.NodeID, "", nil, 401, 0},
		{"anonymous list", base, "", nil, 401, 0},
		{"read key detail", base + "/" + a.NodeID, "", readKey, 200, 1},
		{"read key list", base, "", readKey, 200, 2},
		{"manage key detail", base + "/" + a.NodeID, "", manageKey, 200, 1},
		{"manage key list", base, "", manageKey, 200, 2},
		{"unrelated key detail", base + "/" + a.NodeID, "", otherKey, 403, 0},
		{"unrelated key list", base, "", otherKey, 403, 0},
		{"account key detail", base + "/" + a.NodeID, "", viewerKey, 403, 0},
		{"account key list", base, "", viewerKey, 403, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res := p.Do(paneltest.Request{Method: http.MethodGet, Path: tt.path, Cookie: tt.cookie, Headers: tt.headers})
			if res.Status != tt.status {
				t.Fatalf("%d %s, want %d", res.Status, res.Body, tt.status)
			}
			if tt.status != http.StatusOK {
				if bytes.Contains(res.Body, []byte("last_outage_")) {
					t.Fatal("denied response exposed outage fields")
				}
				return
			}
			var nodes []node
			if tt.path == base {
				var list struct {
					Data []node `json:"data"`
				}
				res.JSON(t, &list)
				nodes = list.Data
			} else {
				var one node
				res.JSON(t, &one)
				nodes = []node{one}
			}
			if len(nodes) != tt.count {
				t.Fatalf("got %d nodes, want %d", len(nodes), tt.count)
			}
			for _, n := range nodes {
				if n.Start == nil || !n.Start.Equal(start) || n.End == nil || !n.End.Equal(end) {
					t.Fatalf("outage fields missing: %+v", n)
				}
				if tt.cookie == readerCookie && n.ID != a.NodeID {
					t.Fatal("scoped list exposed another node")
				}
			}
		})
	}
	// An ongoing outage replaces the completed pair only in the response.
	p.Clock.Advance(infra.OnlineWindow)
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: base + "/" + a.NodeID, Cookie: readerCookie})
	var ongoing node
	res.JSON(t, &ongoing)
	if res.Status != http.StatusOK || ongoing.Status != infra.StatusOffline || ongoing.Start == nil || !ongoing.Start.Equal(end) || ongoing.End != nil {
		t.Fatalf("ongoing outage: %d %s", res.Status, res.Body)
	}
	stored, err := p.App.Infra.GetNode(t.Context(), nil, a.NodeID)
	if err != nil || stored.LastOutageStartedAt == nil || !stored.LastOutageStartedAt.Equal(start) || stored.LastOutageEndedAt == nil || !stored.LastOutageEndedAt.Equal(end) {
		t.Fatalf("read changed stored outage: %+v %v", stored, err)
	}
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + serverID, Cookie: viewerCookie})
	var server struct {
		Online   bool       `json:"node_online"`
		LastSeen *time.Time `json:"node_last_seen_at"`
	}
	res.JSON(t, &server)
	if res.Status != http.StatusOK || server.Online || server.LastSeen == nil || !server.LastSeen.Equal(end) || bytes.Contains(res.Body, []byte("last_outage_")) {
		t.Fatalf("server viewer's node state: %d %s", res.Status, res.Body)
	}

	t.Run("last contact before panel start", func(t *testing.T) {
		// Seed the state read after a restart. Both last contacts predate the
		// test panel, and only node a has a previously recorded outage.
		lastSeen := paneltest.Epoch.Add(-time.Minute)
		previousEnd := lastSeen.Add(-time.Minute)
		previousStart := previousEnd.Add(-time.Minute)
		if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET last_seen_at=$3,
			last_outage_started_at=CASE WHEN id=$1 THEN $4::timestamptz END,
			last_outage_ended_at=CASE WHEN id=$1 THEN $5::timestamptz END
			WHERE id IN ($1, $2)`, a.NodeID, b.NodeID, lastSeen, previousStart, previousEnd); err != nil {
			t.Fatal(err)
		}
		check := func(n node) {
			t.Helper()
			if n.Status != infra.StatusOffline {
				t.Fatalf("node %s status = %s, want offline", n.ID, n.Status)
			}
			if n.ID == a.NodeID {
				if n.Start == nil || !n.Start.Equal(previousStart) || n.End == nil || !n.End.Equal(previousEnd) {
					t.Fatalf("node %s outage = %v / %v, want %v / %v", n.ID, n.Start, n.End, previousStart, previousEnd)
				}
			} else if n.ID != b.NodeID || n.Start != nil || n.End != nil {
				t.Fatalf("unexpected node or outage: %+v", n)
			}
		}
		for _, id := range []string{a.NodeID, b.NodeID} {
			res := p.Do(paneltest.Request{Method: http.MethodGet, Path: base + "/" + id, Cookie: rootCookie})
			if res.Status != http.StatusOK {
				t.Fatalf("get node %s: %d %s", id, res.Status, res.Body)
			}
			var one node
			res.JSON(t, &one)
			if one.ID != id {
				t.Fatalf("get node %s returned %s", id, one.ID)
			}
			check(one)
		}
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: base, Cookie: rootCookie})
		if res.Status != http.StatusOK {
			t.Fatalf("list nodes: %d %s", res.Status, res.Body)
		}
		var list struct {
			Data []node `json:"data"`
		}
		res.JSON(t, &list)
		if len(list.Data) != 2 || list.Data[0].ID == list.Data[1].ID {
			t.Fatalf("want both nodes, got %+v", list.Data)
		}
		for _, n := range list.Data {
			check(n)
		}
	})
}
