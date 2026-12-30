package httpapi_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/connlimit/connlimittest"
)

// firstRead calls read before the first byte of a body is read.
type firstRead struct {
	io.ReadCloser
	read func()
}

func (b *firstRead) Read(p []byte) (int, error) {
	if b.read != nil {
		b.read()
		b.read = nil
	}
	return b.ReadCloser.Read(p)
}

// The connection of a request stays from the check of its session or key on,
// before its body is read. A request that needs neither does not keep it. One
// whose connection has made room during the check changes nothing.
//
// Task: TASK-0738 AC-02, AC-03 (S-09)
func TestAttackConnectionOfARequest(t *testing.T) {
	parallelPanelTest(t)
	checking := func() {}
	p := paneltest.New(t, paneltest.Options{SessionRate: func(context.Context) (int, error) { checking(); return 0, nil }})
	root, owner := p.CreateUser("root", true), p.CreateUser("owner", false)
	d := p.EnrollNode("a")
	d.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), d.NodeID, owner.ID)
	if _, err := p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline' WHERE id = $1`, server); err != nil {
		t.Fatal(err)
	}
	_, key := accountKey(t, p, owner)
	session := map[string]string{"Cookie": "__Host-halvo_session=" + p.Login(owner)}
	account := func() (name string) {
		if err := p.Pool.QueryRow(t.Context(), `SELECT coalesce(first_name, '') FROM auth.users WHERE id = $1`, owner.ID).Scan(&name); err != nil {
			t.Fatal(err)
		}
		return name
	}

	for _, tc := range []struct {
		name, method, path, body string
		headers                  map[string]string
		stays, during            bool
		status                   int
	}{
		{name: "a login", method: http.MethodPost, path: "/api/client/auth/login", body: `{"identifier":"owner","password":"wrong password"}`, status: http.StatusUnauthorized},
		{name: "a key", method: http.MethodPost, path: "/api/client/servers/" + server + "/files-token", body: `{"access":"read"}`, headers: key, stays: true, status: http.StatusOK},
		{name: "a session", method: http.MethodPatch, path: "/api/client/account", body: `{"first_name":"Ada"}`, headers: session, stays: true, status: http.StatusOK},
		{name: "a session that comes too late", method: http.MethodPatch, path: "/api/client/account", body: `{"first_name":"Eve"}`, headers: session, during: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := connlimittest.New(t)
			reads, checks := 0, 0
			checking = func() {
				if checks++; tc.during && conn.Stays() {
					t.Error("a session keeps the connection before it is checked")
				}
			}
			defer func() { checking = func() {} }()
			srv := httptest.NewServer(conn.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Body = &firstRead{r.Body, func() {
					if reads++; !tc.during && conn.Stays() != tc.stays {
						t.Errorf("while the body is read the connection stays: %t", !tc.stays)
					}
				}}
				p.App.Handler.ServeHTTP(w, r)
			})))
			defer srv.Close()
			req, err := http.NewRequestWithContext(t.Context(), tc.method, srv.URL+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			res, err := srv.Client().Do(req)
			if tc.during {
				srv.Close() // the request has ended
				if err == nil {
					_ = res.Body.Close()
					t.Errorf("an answer: %d", res.StatusCode)
				}
				if checks != 1 || account() != "Ada" {
					t.Errorf("%d checks, and the name is %q", checks, account())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			answer, err := io.ReadAll(res.Body)
			_ = res.Body.Close()
			srv.Close() // the request has ended
			if err != nil || res.StatusCode != tc.status || reads != 1 {
				t.Errorf("%d %s %v, %d reads", res.StatusCode, answer, err, reads)
			}
			if conn.Stays() {
				t.Error("the connection stays after the request")
			}
		})
	}
}
