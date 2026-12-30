package client_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// C19 gives a ticket and the address of the bridge as recorded, and the panel
// serves the bridge at that address: the ticket is taken once, the client
// learns that the node cannot be reached, and the ticket is in no log and in
// no table.
//
// Task: TASK-0530 AC-01 AC-02 (D28)
func TestWebsocketAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		uuid, err := identity.UUID(w.servers["Alpha"])
		w.must(err)
		body := w.recorded("C19/credentials")
		data, _ := body["data"].(map[string]any)
		data["socket"] = "ws" + strings.TrimPrefix(strings.TrimSuffix(w.PublicURL.String(), "/"), "http") + "/compat/ws/servers/" + uuid
		res := w.send(t, w.member, http.MethodGet, w.path("Alpha")+"/websocket", nil)
		var got struct {
			Data struct{ Token, Socket string }
		}
		res.JSON(t, &got)
		if res.Status != http.StatusOK || len(got.Data.Token) != 43 || got.Data.Socket != data["socket"] || strings.Count(string(res.Body), `":`) != 3 {
			t.Fatalf("%d %s, want %v", res.Status, res.Body, data)
		}
		address, err := url.Parse(got.Data.Socket)
		w.must(err)

		// first opens a connection with a ticket and returns the first answer.
		first := func(ticket string) string {
			t.Helper()
			conn, answer, err := websocket.Dial(t.Context(), w.URL+address.Path, &websocket.DialOptions{HTTPClient: w.HTTP})
			if answer != nil && answer.Body != nil {
				_ = answer.Body.Close()
			}
			w.must(err)
			defer func() { _ = conn.CloseNow() }()
			frame, _ := json.Marshal(map[string]any{"event": "auth", "args": []string{ticket}})
			w.must(conn.Write(t.Context(), websocket.MessageText, frame))
			_, message, err := conn.Read(t.Context())
			w.must(err)
			return string(message)
		}
		if n := w.count(`SELECT count(*) FROM compat.websocket_tickets`); n != 1 {
			t.Errorf("%d tickets are stored", n)
		}
		if frame := first(got.Data.Token); strings.Contains(frame, "jwt error") {
			t.Errorf("the first use: %s", frame)
		}
		if frame := first(got.Data.Token); !strings.Contains(frame, "jwt error") {
			t.Errorf("the second use: %s", frame)
		}
		if n := w.count(`SELECT count(*) FROM compat.websocket_tickets`); n != 0 {
			t.Errorf("%d tickets are left", n)
		}
		if strings.Contains(w.Logs.String(), got.Data.Token) {
			t.Error("the ticket is in the log")
		}

		// Without the permission and with the switch off there is none.
		w.exec(`UPDATE authz.subusers SET permissions = array_remove(permissions, 'server.console.read')`)
		if res := w.send(t, w.member, http.MethodGet, w.path("Alpha")+"/websocket", nil); res.Status != http.StatusForbidden {
			t.Errorf("without server.console.read: %d %s", res.Status, res.Body)
		}
		if res := w.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: w.SudoLogin(w.admin), Body: map[string]any{"values": map[string]any{"compat.websocket.enabled": false}}}); res.Status != http.StatusOK {
			t.Fatalf("settings: %d %s", res.Status, res.Body)
		}
		if res := w.send(t, w.owner, http.MethodGet, w.path("Alpha")+"/websocket", nil); res.Status != http.StatusForbidden {
			t.Errorf("switched off: %d %s", res.Status, res.Body)
		}
	})
}
