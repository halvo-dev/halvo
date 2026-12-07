package httpapi_test

import (
	"net/http"
	"strings"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// task0218Requests are node decommission and deletion (TASK-0218, SPEC-0006
// D114): every call runs on a fresh node that never enrolled (offline, no
// servers), so the matrix's own node and servers stay untouched; both run
// on a sudo session of the caller (auth_trust: only the root admin passes).
func (w *world) task0218Requests() map[string]func(string, paneltest.User) paneltest.Request {
	fresh := func() (string, string) {
		name := "dc-" + strings.ToLower(ids.New(ids.Node)[len("node_")+18:])
		id, _ := w.p.CreateNode(name)
		return id, name
	}
	return map[string]func(string, paneltest.User) paneltest.Request{
		"decommissionNode": func(_ string, u paneltest.User) paneltest.Request {
			id, name := fresh()
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + id + "/decommission", Cookie: w.mfaSudo(u),
				Body: map[string]any{"confirm_name": name}}
		},
		"deleteNode": func(_ string, u paneltest.User) paneltest.Request {
			id, _ := fresh()
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/application/nodes/" + id, Cookie: w.mfaSudo(u)}
		},
	}
}
