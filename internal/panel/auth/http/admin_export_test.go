package http_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/totp"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

func grantExportRole(t *testing.T, p *paneltest.Panel, root, user paneltest.User, perms ...permissions.Permission) {
	t.Helper()
	sub := authz.Subject{UserID: root.ID, RootAdmin: true}
	role := createExportRole(t, p, sub, user.Username, nil, perms...)
	if _, err := p.App.Roles.AssignRoles(t.Context(), sub, user.ID, []string{role}); err != nil {
		t.Fatal(err)
	}
}

func createExportRole(t *testing.T, p *paneltest.Panel, root authz.Subject, name string, nodes *authz.NodeScope, perms ...permissions.Permission) string {
	t.Helper()
	keys := make([]string, len(perms))
	for i, perm := range perms {
		keys[i] = string(perm)
	}
	r, err := p.App.Roles.Create(t.Context(), root, authz.RoleInput{Name: &name, Nodes: nodes, Permissions: &keys})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// TASK-0490 AC-06: the actor must cover the target's role grants and
// hold the deletion grants where the target owns or can access servers.
func TestAttackAdminAccountExportDominance(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("exportroot", true)
	rootSub := authz.Subject{UserID: root.ID, RootAdmin: true}
	rootCookie := p.Login(root)
	covered, uncovered := p.EnrollNode("covered"), p.EnrollNode("uncovered")
	covered.MustHello(t)
	uncovered.MustHello(t)

	scoped := p.CreateUser("exportscoped", false)
	exportRole := createExportRole(t, p, rootSub, "export", nil, permissions.AdminUsersExport)
	nodes := authz.OnNodes(covered.NodeID)
	serverRole := createExportRole(t, p, rootSub, "delete covered servers", &nodes, permissions.AdminServersRead, permissions.AdminServersDelete)
	if _, err := p.App.Roles.AssignRoles(t.Context(), rootSub, scoped.ID, []string{exportRole, serverRole}); err != nil {
		t.Fatal(err)
	}

	ownerA, ownerB := p.CreateUser("exportownera", false), p.CreateUser("exportownerb", false)
	serverA, _ := p.CreateServer(rootCookie, covered.NodeID, ownerA.ID)
	serverB, _ := p.CreateServer(rootCookie, uncovered.NodeID, ownerB.ID)
	subuserA, subuserB := p.CreateUser("exportsuba", false), p.CreateUser("exportsubb", false)
	for id, u := range map[string]paneltest.User{serverA: subuserA, serverB: subuserB} {
		if _, err := p.Pool.Exec(t.Context(), `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
			VALUES ($1, $2, $3, '{server.console.read}', now(), now())`, ids.New(ids.Subuser), id, u.ID); err != nil {
			t.Fatal(err)
		}
	}

	delegate := p.CreateUser("exportdelegate", false)
	grantExportRole(t, p, root, delegate, permissions.AdminUsersExport)
	peer := p.CreateUser("exportpeer", false)
	grantExportRole(t, p, root, peer, permissions.AdminUsersExport)
	withAudit := p.CreateUser("exportaudit", false)
	grantExportRole(t, p, root, withAudit, permissions.AdminUsersExport, permissions.AdminAuditRead)
	withIPs := p.CreateUser("exportips", false)
	grantExportRole(t, p, root, withIPs, permissions.AdminUsersExport, permissions.AdminActivityIps)

	scopedCookie, delegateCookie := sudoLogin(t, p, scoped), sudoLogin(t, p, delegate)
	for _, tc := range []struct {
		name   string
		cookie string
		target paneltest.User
		allow  bool
	}{
		{"owner on covered node", scopedCookie, ownerA, true},
		{"subuser on covered node", scopedCookie, subuserA, true},
		{"owner on uncovered node", scopedCookie, ownerB, false},
		{"subuser on uncovered node", scopedCookie, subuserB, false},
		{"root target", scopedCookie, root, false},
		{"peer with equal grants", delegateCookie, peer, true},
		{"peer with additional audit grant", delegateCookie, withAudit, false},
		{"peer with additional IP grant", delegateCookie, withIPs, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := p.Do(adminExportRequest(tc.target.ID, tc.cookie))
			if tc.allow {
				if res.Status != http.StatusOK {
					t.Fatalf("export returned %d %s, want 200", res.Status, res.Code())
				}
				var doc openapi.AccountExport
				res.JSON(t, &doc)
				if doc.Account.Id != tc.target.ID {
					t.Fatal("export returned the wrong account")
				}
				return
			}
			if res.Status != http.StatusForbidden || res.Code() != "target_not_dominated" || res.Header.Get("Content-Disposition") != "" {
				t.Fatalf("export returned %d %s, want 403 target_not_dominated", res.Status, res.Code())
			}
			activitytest.AssertNotRecorded(t, p.Pool, genactivity.AdminUserDataExport, activitytest.HasSubject("user", tc.target.ID))
		})
	}
}

func adminExportRequest(target, cookie string) paneltest.Request {
	return paneltest.Request{Method: http.MethodGet, Path: "/api/application/users/" + target + "/export", Cookie: cookie}
}

// TASK-0490 AC-02 and AC-06: authorization, dominance and budget order.
func TestAttackAdminAccountExportRefusals(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("exportroot", true)
	delegate := p.CreateUser("exportdelegate", false)
	manager := p.CreateUser("exportmanager", false)
	target := p.CreateUser("exporttarget", false)
	owner := p.CreateUser("exportowner", false)
	grantExportRole(t, p, root, delegate, permissions.AdminUsersExport)
	grantExportRole(t, p, root, manager, permissions.AdminUsersManage)
	d := p.EnrollNode("export")
	d.MustHello(t)
	p.CreateServer(p.Login(root), d.NodeID, owner.ID)

	// A stale sudo session still has an authenticated session cookie.
	stale := sudoLogin(t, p, delegate)
	p.Clock.Advance(auth.SudoLifetime)
	delegateCookie := sudoLogin(t, p, delegate)
	managerCookie := sudoLogin(t, p, manager)
	targetCookie := sudoLogin(t, p, target)
	key := createKey(t, p, root, "/api/application/api-keys", map[string]any{
		"description": "export refusal", "scopes": []string{string(permissions.AdminUsersManage)},
	})
	unknown := ids.New(ids.User)
	withKey := adminExportRequest(target.ID, "")
	withKey.Headers = bearerHeader(key.Key)

	check := func(req paneltest.Request, status int, code string) paneltest.Response {
		t.Helper()
		res := p.Do(req)
		if res.Status != status || res.Code() != code || res.Header.Get("Content-Disposition") != "" {
			t.Fatalf("%s: got %d %v %s, want %d %s", req.Path, res.Status, res.Header, res.Body, status, code)
		}
		return res
	}
	check(adminExportRequest(unknown, ""), http.StatusUnauthorized, "unauthorized")
	check(withKey, http.StatusForbidden, "api_key_not_allowed")
	check(adminExportRequest(target.ID, targetCookie), http.StatusForbidden, "forbidden")
	check(adminExportRequest(unknown, managerCookie), http.StatusForbidden, "forbidden")
	check(adminExportRequest(unknown, stale), http.StatusForbidden, "sudo_required")
	check(adminExportRequest(unknown, p.Login(manager)), http.StatusForbidden, "sudo_required")

	check(adminExportRequest(unknown, delegateCookie), http.StatusNotFound, "not_found")
	for _, id := range []string{root.ID, manager.ID, owner.ID} {
		check(adminExportRequest(id, delegateCookie), http.StatusForbidden, "target_not_dominated")
	}
	// Four refused attempts reached the limiter. The fifth uses the
	// same budget through the own-export operation.
	if res, _ := exportAccount(t, p, delegateCookie); res.Status != http.StatusOK {
		t.Fatalf("shared budget rejected attempt %d: %d %s", auth.ExportsPerUser, res.Status, res.Body)
	}
	for _, id := range []string{unknown, root.ID, target.ID} {
		res := check(adminExportRequest(id, delegateCookie), http.StatusTooManyRequests, "rate_limited")
		if res.Header.Get("Retry-After") == "" {
			t.Fatal("rate limit response lacks Retry-After")
		}
	}
	check(adminExportRequest(unknown, stale), http.StatusForbidden, "sudo_required")
	activitytest.AssertNotRecorded(t, p.Pool, genactivity.AdminUserDataExport)

	// Neither being a target nor requesting without permission charges
	// that user's own export budget.
	for range auth.ExportsPerUser {
		if res, _ := exportAccount(t, p, targetCookie); res.Status != http.StatusOK {
			t.Fatalf("target's own budget: %d %s", res.Status, res.Body)
		}
	}
	if res := p.Do(adminExportRequest(root.ID, sudoLogin(t, p, p.CreateUser("exportsecondroot", true)))); res.Status != http.StatusOK {
		t.Fatalf("human root exporting root: %d %s", res.Status, res.Body)
	}
}

// TASK-0490 AC-02, AC-03 and AC-06: audit, content and IP redaction.
func TestAdminAccountExportHTTP(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("exportroot", true)
	target := p.CreateUser("exporttarget", false)
	full := p.CreateUser("exportfull", false)
	redacted := p.CreateUser("exportredacted", false)
	grantExportRole(t, p, root, full, permissions.AdminUsersExport, permissions.AdminServersDelete, permissions.AdminActivityIps)
	grantExportRole(t, p, root, redacted, permissions.AdminUsersExport, permissions.AdminServersDelete)

	d := p.EnrollNode("export")
	d.MustHello(t)
	serverID, _ := p.CreateServer(p.Login(root), d.NodeID, target.ID)
	recordExportAllocation(t, p, target.ID, serverID)
	key := createKey(t, p, target, "/api/client/account/api-keys", map[string]any{
		"description": "Export key", "allowed_ips": []string{"127.0.0.0/8", "::1"},
	})
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Headers: bearerHeader(key.Key)}); res.Status != http.StatusOK {
		t.Fatalf("use account key: %d %s", res.Status, res.Body)
	}
	targetCookie := sudoLogin(t, p, target)
	sshLine, _ := sshKeyLine(t, "account export test")
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/ssh-keys", Cookie: targetCookie,
		Body: map[string]string{"name": "Laptop", "public_key": sshLine}}); res.Status != http.StatusCreated {
		t.Fatalf("create SSH key: %d %s", res.Status, res.Body)
	} else {
		targetCookie = sessionCookieOr(res, targetCookie)
	}
	totpSecret, recoveryCodes := enrollExportTOTP(t, p, targetCookie)

	fullRes := p.Do(adminExportRequest(target.ID, sudoLogin(t, p, full)))
	redactedRes := p.Do(adminExportRequest(target.ID, sudoLogin(t, p, redacted)))
	ownRes, _ := exportAccount(t, p, targetCookie)
	if ownRes.Status != http.StatusOK {
		t.Fatalf("own export: %d %s", ownRes.Status, ownRes.Body)
	}
	var want openapi.AccountExport
	ownRes.JSON(t, &want)
	if want.Account.Id != target.ID || !slices.Contains(want.Mfa.Factors, openapi.MfaFactorKindTotp) ||
		len(want.SshKeys) != 1 || len(want.Sessions) == 0 || len(want.ApiKeys) != 1 || len(want.ApiKeys[0].AllowedIps) != 2 || want.ApiKeys[0].LastUsedIp == nil ||
		len(want.Servers) != 1 || want.Servers[0].ServerId != serverID {
		t.Fatal("own export lacks the fixture data")
	}
	for i := range want.Sessions {
		if want.Sessions[i].Ip == nil {
			t.Fatal("fixture session lacks its IP")
		}
		want.Sessions[i].Current = false // No target session made the admin request.
	}
	if !slices.ContainsFunc(want.Activity, func(e openapi.ActivityEvent) bool {
		return e.Event == string(genactivity.ServerAllocationCreate) && e.Ip != nil &&
			e.Properties.Ip != nil && *e.Properties.Ip == "192.0.2.40"
	}) {
		t.Fatal("fixture activity lacks its request IP or allocation address")
	}

	assertExportDocument(t, fullRes, want)
	redactExpectedExportIPs(&want)
	assertExportDocument(t, redactedRes, want)

	for _, res := range []paneltest.Response{fullRes, redactedRes} {
		secrets := []string{key.Key, targetCookie, target.Password, "$argon2id$", strings.Fields(sshLine)[1], totpSecret}
		for _, value := range append(secrets, recoveryCodes...) {
			if value == "" || bytes.Contains(res.Body, []byte(value)) {
				t.Fatal("admin export disclosed a credential or the fixture was empty")
			}
		}
	}
	for _, actor := range []paneltest.User{full, redacted} {
		event := activitytest.AssertOne(t, p.Pool, genactivity.AdminUserDataExport,
			activitytest.Actor(genactivity.UserActor, actor.ID), activitytest.HasSubject("user", target.ID))
		if !event.ActorIsAdmin || len(event.Properties) != 0 {
			t.Fatal("export event must identify the admin and have no properties")
		}
	}
}

func TestAdminAccountExportSelf(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("exportroot", true)
	redacted := p.CreateUser("exportredacted", false)
	full := p.CreateUser("exportfull", false)
	grantExportRole(t, p, root, redacted, permissions.AdminUsersExport)
	grantExportRole(t, p, root, full, permissions.AdminUsersExport, permissions.AdminActivityIps)

	for _, tc := range []struct {
		user      paneltest.User
		redactIPs bool
	}{{redacted, true}, {full, false}, {root, false}} {
		t.Run(tc.user.Username, func(t *testing.T) {
			key := createKey(t, p, tc.user, "/api/client/account/api-keys", map[string]any{
				"description": "Self export key", "allowed_ips": []string{"127.0.0.0/8", "::1"},
			})
			if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Headers: bearerHeader(key.Key)}); res.Status != http.StatusOK {
				t.Fatalf("use account key: %d %s", res.Status, res.Code())
			}
			cookie := sudoLogin(t, p, tc.user)
			adminRes := p.Do(adminExportRequest(tc.user.ID, cookie))
			ownRes, _ := exportAccount(t, p, cookie)
			if ownRes.Status != http.StatusOK {
				t.Fatalf("own export: %d %s", ownRes.Status, ownRes.Code())
			}
			var want openapi.AccountExport
			ownRes.JSON(t, &want)
			if want.Account.Id != tc.user.ID || !slices.ContainsFunc(want.Sessions, func(s openapi.AccountExportSession) bool {
				return s.Current && s.Ip != nil
			}) || !slices.ContainsFunc(want.Activity, func(e openapi.ActivityEvent) bool {
				return e.Event != string(genactivity.AdminUserDataExport) && e.Ip != nil
			}) || len(want.ApiKeys) != 1 || want.ApiKeys[0].LastUsedIp == nil || len(want.ApiKeys[0].AllowedIps) != 2 {
				t.Fatal("own export lacks the fixture data")
			}
			// A root user's own activity includes the admin export event
			// that was recorded after the admin document was assembled.
			want.Activity = slices.DeleteFunc(want.Activity, func(e openapi.ActivityEvent) bool {
				return e.Event == string(genactivity.AdminUserDataExport)
			})
			if tc.redactIPs {
				redactExpectedExportIPs(&want)
			}
			assertExportDocument(t, adminRes, want)
			activitytest.AssertOne(t, p.Pool, genactivity.AdminUserDataExport,
				activitytest.Actor(genactivity.UserActor, tc.user.ID), activitytest.HasSubject("user", tc.user.ID))
		})
	}
}

func redactExpectedExportIPs(doc *openapi.AccountExport) {
	doc.IpRedacted = new(openapi.AccountExportIpRedacted(true))
	for i := range doc.Sessions {
		doc.Sessions[i].Ip = nil
	}
	for i := range doc.ApiKeys {
		doc.ApiKeys[i].LastUsedIp = nil
		doc.ApiKeys[i].AllowedIps = []string{}
		doc.ApiKeys[i].AllowedIpsRedacted = new(openapi.ApiKeyAllowedIpsRedacted(true))
	}
	for i := range doc.Activity {
		doc.Activity[i].Ip = nil
	}
}

func assertExportDocument(t *testing.T, res paneltest.Response, want openapi.AccountExport) {
	t.Helper()
	if res.Status != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" ||
		!exportDisposition.MatchString(res.Header.Get("Content-Disposition")) ||
		res.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("admin export: got status %d and headers %v", res.Status, res.Header)
	}
	expected, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(res.Body), expected) {
		t.Fatal("admin export differs from the expected account document")
	}
}

func recordExportAllocation(t *testing.T, p *paneltest.Panel, userID, serverID string) {
	t.Helper()
	props, err := (genactivity.ServerAllocationCreateProperties{Ip: "192.0.2.40", Port: 25565}).Build()
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
		return p.App.Recorder.Record(ctx, tx, genactivity.Event{
			Name: genactivity.ServerAllocationCreate, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: userID},
			Subjects: []genactivity.Subject{{Type: "server", ID: serverID}, {Type: "allocation", ID: ids.New(ids.Alloc)}},
			ServerID: serverID, IP: netip.MustParseAddr("198.51.100.4"), Properties: props,
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func enrollExportTOTP(t *testing.T, p *paneltest.Panel, cookie string) (string, []string) {
	t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/setup", Cookie: cookie})
	if res.Status != http.StatusOK {
		t.Fatalf("TOTP setup: %d %s", res.Status, res.Body)
	}
	var setup struct{ Secret string }
	res.JSON(t, &setup)
	raw, err := totp.Encoding.DecodeString(setup.Secret)
	if err != nil {
		t.Fatal(err)
	}
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/confirm", Cookie: cookie,
		Body: map[string]string{"code": totp.Code(raw, totp.Step(p.Clock.Now()))}})
	if res.Status != http.StatusOK {
		t.Fatalf("TOTP confirm: %d %s", res.Status, res.Body)
	}
	var enrolled openapi.FactorEnrolled
	res.JSON(t, &enrolled)
	if enrolled.RecoveryCodes == nil || enrolled.RecoveryCodes.Codes == nil || len(*enrolled.RecoveryCodes.Codes) != auth.RecoveryCodeCount {
		t.Fatal("TOTP fixture lacks recovery codes")
	}
	return setup.Secret, *enrolled.RecoveryCodes.Codes
}
