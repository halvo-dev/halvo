package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"sync"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/setup"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// SPEC-0012 (TASK-0116): the matrix requests of the setup, egg index and
// mail status operations. The setup routes are permission none (allowed for
// every caller over TLS; the matrix panel treats every request as TLS):
// each request first reopens setup (the previous call may have completed
// it), so every call succeeds and completeSetup records admin:setup.complete
// each time. The egg index writes use fresh sources, so each call changes
// something and records its event (SPEC-0008 D56).

// task0116Operations are the SPEC-0012 operations TASK-0116 implements
// (removed from spec0012StubbedOperations).
var task0116Operations = []string{"completeSetup", "createEggIndexSource", "createSetupSession", "deleteEggIndexSource", "getMailDeliveryStatus",
	"getSetupState", "handoverSetupSession", "importIndexEgg", "listEggIndexSources", "listIndexEggs", "updateSetupStep"}

var (
	task0116Mu  sync.Mutex
	task0116Seq = map[*world]int{}
)

func (w *world) task0116Next() int {
	task0116Mu.Lock()
	defer task0116Mu.Unlock()
	task0116Seq[w]++
	return task0116Seq[w]
}

// reopenSetup clears completion, the steps and every session, sets the
// given steps done and returns a valid setup session cookie value.
func (w *world) reopenSetup(steps map[string]string) string {
	if steps == nil {
		steps = map[string]string{}
	}
	raw, _ := json.Marshal(steps)
	w.exec(`DELETE FROM setup.sessions; DELETE FROM setup.failures`)
	w.exec(`UPDATE setup.state SET completed_at = NULL, steps = $1, admin_user_id = NULLIF($2, '')`, raw, w.root.ID)
	ctx := context.Background()
	code, _, err := w.p.App.Setup.IssueCode(ctx, true)
	if err != nil {
		w.p.T.Fatal(err)
	}
	tok, _, err := w.p.App.Setup.CreateSession(ctx, code, netip.MustParseAddr("192.0.2.50"))
	if err != nil {
		w.p.T.Fatal(err)
	}
	return tok.Reveal()
}

func setupHeaders(cookie string) map[string]string {
	return map[string]string{"Cookie": setup.CookieName + "=" + cookie}
}

func (w *world) indexSource(name string, entries any) string {
	id := ids.New(ids.EggIndexSource)
	raw, _ := json.Marshal(entries)
	now := w.p.Clock.Now()
	w.exec(`INSERT INTO egg_index.sources (id, name, url, enabled, state, fetched_at, entries, issued_at, expires_at, created_at)
		VALUES ($1, $2, $3, true, 'unsigned', $4, $5, $4, $6, $4)`, id, name, fmt.Sprintf("https://example.com/%s.json", name), now, raw, now.AddDate(3, 0, 0))
	return id
}

func (w *world) task0116Requests() map[string]func(string, paneltest.User) paneltest.Request {
	done := map[string]string{"language": "done", "instance": "done", "admin": "done"}
	return map[string]func(string, paneltest.User) paneltest.Request{
		"getSetupState": func(string, paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/setup/state", Headers: setupHeaders(w.reopenSetup(nil))}
		},
		"createSetupSession": func(string, paneltest.User) paneltest.Request {
			w.reopenSetup(nil)
			code, _, err := w.p.App.Setup.IssueCode(context.Background(), true)
			if err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: http.MethodPost, Path: "/api/setup/session", Body: map[string]string{"code": code.Reveal()}}
		},
		"handoverSetupSession": func(string, paneltest.User) paneltest.Request {
			cookie := w.reopenSetup(nil)
			tok, err := tokens.GenerateOpaque("handover")
			if err != nil {
				w.p.T.Fatal(err)
			}
			th, sh := tokens.HashOpaque(tok), tokens.HashOpaque(secret.New(cookie))
			w.exec(`INSERT INTO setup.handover_tokens (token_hash, session_hash, expires_at) VALUES ($1, $2, $3)`, th[:], sh[:], w.p.Clock.Now().Add(setup.HandoverValidity))
			return paneltest.Request{Method: http.MethodPost, Path: "/api/setup/handover", Body: map[string]string{"token": tok.Reveal()}}
		},
		"updateSetupStep": func(string, paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPut, Path: "/api/setup/steps/language", Headers: setupHeaders(w.reopenSetup(nil)),
				Body: map[string]any{"action": "complete", "language": "en"}}
		},
		"completeSetup": func(string, paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/setup/complete", Headers: setupHeaders(w.reopenSetup(done))}
		},
		"getMailDeliveryStatus": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings/mail/status", Cookie: c}
		},
		"listEggIndexSources": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/egg-index/sources", Cookie: c}
		},
		"createEggIndexSource": func(c string, _ paneltest.User) paneltest.Request {
			w.exec(`DELETE FROM egg_index.sources WHERE name LIKE 'matrix-%'`)
			n := w.task0116Next()
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/egg-index/sources", Cookie: c,
				Body: map[string]any{"name": fmt.Sprintf("matrix-%d", n), "url": fmt.Sprintf("https://example.com/matrix-%d.json", n), "enabled": false}}
		},
		"deleteEggIndexSource": func(c string, _ paneltest.User) paneltest.Request {
			w.exec(`DELETE FROM egg_index.sources WHERE name LIKE 'matrix-delete-%'`)
			id := w.indexSource(fmt.Sprintf("matrix-delete-%d", w.task0116Next()), []any{})
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/application/egg-index/sources/" + id, Cookie: c}
		},
		"listIndexEggs": func(c string, _ paneltest.User) paneltest.Request {
			// Only fresh fixtures: no source is fetched over the network.
			w.exec(`UPDATE egg_index.sources SET enabled = false WHERE fetched_at IS NULL`)
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/egg-index/eggs?limit=10", Cookie: c}
		},
		"importIndexEgg": func(c string, _ paneltest.User) paneltest.Request {
			w.resetImports()
			w.exec(`DELETE FROM egg_index.sources WHERE name LIKE 'matrix-import-%'`)
			canon, _ := format.Canonical(format.TestServer())
			sum := sha256.Sum256(canon)
			id := w.indexSource(fmt.Sprintf("matrix-import-%d", w.task0116Next()), []map[string]any{{"id": "test-server", "name": "Test server",
				"description": "", "tags": []string{}, "egg_url": w.fetchURL, "sha256": hex.EncodeToString(sum[:]), "format": "halvo.egg/v1"}})
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/egg-index/eggs/test-server/import", Cookie: c,
				Body: map[string]any{"source_id": id}}
		},
	}
}
