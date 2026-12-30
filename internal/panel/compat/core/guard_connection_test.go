package core_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/shared/connlimit/connlimittest"
)

// checkedKeys calls during while a key is checked.
type checkedKeys struct {
	core.Keys
	during func()
}

func (k checkedKeys) AuthenticateCompatKey(ctx context.Context, in auth.KeyRequest) (auth.APIKey, error) {
	k.during()
	return k.Keys.AuthenticateCompatKey(ctx, in)
}

// The connection of a request stays once its key works. A request whose
// connection has made room during the check goes no further.
//
// Task: TASK-0738 AC-02, AC-03 (S-09)
func TestAttackConnectionOfAKey(t *testing.T) {
	for _, during := range []bool{false, true} {
		conn, checks, handled := connlimittest.New(t), 0, 0
		w := coretest.NewWorld()
		w.Hold(auth.KeyAccount, permissions.ServerDetailsRead)
		w.Config.Keys = checkedKeys{w, func() {
			if checks++; during && conn.Stays() {
				t.Error("a key keeps the connection before it is checked")
			}
		}}
		w.Config.Handlers["C01"] = func(context.Context, *core.Call) (core.Reply, error) {
			if handled++; !conn.Stays() {
				t.Error("the connection of the key made room")
			}
			return core.Reply{}, core.NotImplemented()
		}
		api, err := core.New(w.Config)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/client", nil)
		r.Header = bearer("ptlc_" + keyChars)
		func() {
			defer func() {
				if e := recover(); (e == http.ErrAbortHandler) != during { //nolint:errorlint // a recovered value
					t.Errorf("recovered %v", e)
				}
			}()
			conn.Handler(api.Wrap(http.NotFoundHandler())).ServeHTTP(coretest.NewRecorder(), r)
		}()
		if checks != 1 || (handled == 0) != during {
			t.Errorf("room was made during the check: %t, but %d checks and %d calls", during, checks, handled)
		}
		if conn.Stays() {
			t.Error("the connection stays after the request")
		}
	}
}
