package revocation

import (
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

func TestRestoreDrainClosesAllCurrentDataSessionsAndAllowsReconnect(t *testing.T) {
	db := openStore(t, t.TempDir())
	a := newAuthority(t, db)
	serverID, userID := ids.New(ids.Server), ids.New(ids.User)
	closed := 0
	for range 3 {
		t.Cleanup(a.Register(Session{ServerID: serverID, UserID: userID, Close: func(error) { closed++ }}))
	}
	t.Cleanup(a.Register(Session{ServerID: serverID, UserID: userID, IgnoreStale: true, Close: func(error) { t.Error("console reader closed") }}))
	t.Cleanup(a.Register(Session{ServerID: ids.New(ids.Server), UserID: userID, Close: func(error) { t.Error("other server closed") }}))
	a.DrainServer(serverID)
	a.DrainServer(serverID)
	if closed != 3 {
		t.Fatal(closed)
	}
	newClosed := false
	reconnected := Session{ServerID: serverID, UserID: userID, IgnoreStale: true, Close: func(error) { newClosed = true }}
	unregister := a.Register(reconnected)
	defer unregister()
	if err := a.Check(reconnected); err != nil || newClosed {
		t.Fatal("restore must not revoke reconnect", err, newClosed)
	}
}
