package httpapi_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/httpapi"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/slots"
	"github.com/halvo/halvo/internal/shared/ids"
)

// readFirst are the operations that read a body before they check a
// permission. Remove one that no longer does; a new one checks first.
var readFirst = []string{"startNodeUpdates", "startPanelUpdate", "updateNotificationSettings"}

// Who lacks the permission of an operation is told so before the panel reads
// anything of the body.
//
// Task: TASK-0753 AC-03 (S-01, S-07)
func TestAttackBodiesWithoutPermission(t *testing.T) {
	parallelPanelTest(t)
	w := newTokenWorld(t)
	mate := w.p.CreateUser("mate", false)
	if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, '{server.activity.read}', now(), now())`,
		ids.New(ids.Subuser), w.serverID, mate.ID); err != nil {
		t.Fatal(err)
	}
	cookie := w.p.SudoLogin(mate)
	path := strings.NewReplacer("{server_id}", w.serverID, "{node_id}", w.a.NodeID, "{user_id}", w.owner.ID,
		"{allocation_id}", ids.New(ids.Alloc), "{backup_id}", ids.New(ids.Backup), "{database_id}", ids.New(ids.Database),
		"{egg_id}", ids.New(ids.Egg), "{host_id}", ids.New(ids.DatabaseHost), "{idp_id}", ids.New(ids.IdentityProvider),
		"{import_id}", ids.New(ids.EggImport), "{key_id}", ids.New(ids.Key), "{mount_id}", ids.New(ids.Mount),
		"{repository_id}", ids.New(ids.BackupRepository), "{role_id}", ids.New(ids.Role), "{schedule_id}", ids.New(ids.Schedule),
		"{subuser_id}", ids.New(ids.Subuser), "{suspicious_id}", "1", "{target_id}", ids.New(ids.BackupTarget),
		"{task_id}", ids.New(ids.Task), "{webhook_id}", ids.New(ids.Webhook), "{delivery_id}", ids.New(ids.WebhookDelivery),
		"{batch_id}", ids.New(ids.TransferBatch), "{source_id}", ids.New(ids.EggIndexSource), "{banner_id}", ids.New(ids.Banner),
		"{download_id}", ids.New(ids.BackupDownload), "{index_egg_id}", "paper", "{asset}", "logo", "{date}", "2026-01-01")
	// The class of the operation decides before its handler, or nothing is there.
	refusals := []string{"forbidden", "not_found", "root_session_required", "not_implemented"}
	seen := map[string]bool{}
	for _, rule := range permissions.Rules() {
		if rule.Method == http.MethodGet || rule.None || seen[rule.OperationID] {
			continue
		}
		seen[rule.OperationID] = true
		body := &watched{}
		r := httptest.NewRequestWithContext(t.Context(), rule.Method, path.Replace(rule.Path), body)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "__Host-halvo_session", Value: cookie}) //nolint:gosec // a request, no Set-Cookie
		res := recorder{httptest.NewRecorder()}
		w.p.App.Handler.ServeHTTP(res, r)
		listed := slices.Contains(readFirst, rule.OperationID)
		code := paneltest.Response{Body: res.Body.Bytes()}.Code()
		switch {
		case body.read != listed:
			t.Errorf("%s: read %t, listed %t: %d %s", rule.OperationID, body.read, listed, res.Code, code)
		case !listed && !slices.Contains(refusals, code):
			t.Errorf("%s: %d %s", rule.OperationID, res.Code, code)
		}
	}
	for _, id := range readFirst {
		if !seen[id] {
			t.Errorf("no operation %s", id)
		}
	}
	if len(seen) < 150 {
		t.Errorf("only %d operations", len(seen))
	}
}

// recorder takes the deadlines of a route as the connection of a server.
type recorder struct{ *httptest.ResponseRecorder }

func (recorder) SetReadDeadline(time.Time) error  { return nil }
func (recorder) SetWriteDeadline(time.Time) error { return nil }

type watched struct{ read bool }

func (b *watched) Read([]byte) (int, error) { b.read = true; return 0, io.ErrUnexpectedEOF }

// Nobody without a session can take a place: no operation without one reads more
// than every request may send.
//
// Task: TASK-0753 AC-01 (S-07, S-09)
func TestAttackBodyLimitWithoutSession(t *testing.T) {
	n := 0
	for _, rule := range permissions.Rules() {
		if rule.Authenticated {
			continue
		}
		n++
		if limit := httpapi.BodyLimit(rule.OperationID); limit <= 0 || limit > slots.FreeBody {
			t.Errorf("%s reads %d bytes", rule.OperationID, limit)
		}
	}
	if n < 13 {
		t.Errorf("only %d operations", n)
	}
	for id, want := range map[string]int64{"login": 8 << 10, "updateSetupStep": 16 << 10, "createEggImport": 4 << 20, "updateAccount": 64 << 10} {
		if got := httpapi.BodyLimit(id); got != want {
			t.Errorf("%s reads %d bytes", id, got)
		}
	}
}

// The places of large bodies count for a user with all sessions. Bodies without
// a session take none, from however many addresses they come, and one of up to
// 16 KiB never waits.
//
// Task: TASK-0753 AC-01, AC-02 (S-07, S-09)
func TestAttackPlacesOfUsersAndAddresses(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	a, b := p.CreateUser("anna", false), p.CreateUser("ben", false)
	first, second, other := p.Login(a), p.Login(a), p.Login(b)
	ctx, end := context.WithCancel(t.Context())
	send := func(addr, cookie string, body io.Reader) paneltest.Response {
		method, path := http.MethodPost, "/api/client/auth/password-reset"
		if cookie != "" {
			method, path = http.MethodPatch, "/api/client/account"
		}
		r := httptest.NewRequestWithContext(ctx, method, path, body)
		r.RemoteAddr = addr
		r.Header.Set("Content-Type", "application/json")
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-halvo_session", Value: cookie}) //nolint:gosec // a request, no Set-Cookie
		}
		res := recorder{httptest.NewRecorder()}
		p.App.Handler.ServeHTTP(res, r)
		return paneltest.Response{Status: res.Code, Header: res.Header(), Body: res.Body.Bytes()}
	}
	// As many as would take all places of a user, and with eight addresses all
	// places of the panel, if they counted.
	const each = jsonbody.PerUser / (64 << 10)
	stopped, ended := make(chan struct{}), make(chan struct{})
	senders := [][2]string{{"192.0.2.99:1", first}}
	for i := range jsonbody.OfPanel / jsonbody.PerUser / 2 {
		senders = append(senders, [2]string{fmt.Sprintf("192.0.2.%d:1", i+1), ""}, [2]string{fmt.Sprintf("[2001:db8:0:%d::1]:1", i+1), ""})
	}
	for _, s := range senders {
		for range each {
			go func() {
				send(s[0], s[1], &slow{ctx: ctx, stopped: stopped})
				ended <- struct{}{}
			}()
		}
	}
	for range each * len(senders) {
		paneltest.Wait(t, stopped)
	}
	large := strings.Repeat(" ", 20<<10) + "{}"
	if res := send("192.0.2.1:1", other, strings.NewReader(large)); res.Status != http.StatusUnprocessableEntity {
		t.Errorf("another user: %d %s", res.Status, res.Body)
	}
	if res := send("192.0.2.1:1", second, strings.NewReader(large)); res.Code() != "rate_limited" || res.Header.Get("Retry-After") == "" {
		t.Errorf("the user with another session: %d %s", res.Status, res.Body)
	}
	if res := send("192.0.2.1:1", first, strings.NewReader("{}")); res.Status != http.StatusUnprocessableEntity {
		t.Errorf("a small body of the user: %d %s", res.Status, res.Body)
	}
	if res := send("192.0.2.1:1", "", strings.NewReader(large)); res.Code() != "bad_request" {
		t.Errorf("a large body without a session: %d %s", res.Status, res.Body)
	}
	end()
	for range each * len(senders) {
		paneltest.Wait(t, ended)
	}
}

// slow is a body that stops when more of it may need a place.
type slow struct {
	ctx     context.Context //nolint:containedctx // of the test
	stopped chan<- struct{}
	n       int
}

func (s *slow) Read(p []byte) (int, error) {
	if s.n == slots.FreeBody {
		s.stopped <- struct{}{}
		<-s.ctx.Done()
		return 0, io.ErrUnexpectedEOF
	}
	n := min(len(p), slots.FreeBody-s.n)
	s.n += n
	return copy(p, strings.Repeat(" ", n)), nil
}
