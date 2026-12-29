package servers

import (
	"testing"

	"github.com/halvo/halvo/gen/egg"
	"github.com/halvo/halvo/internal/shared/jvm"
)

// SPEC-0005 D6, D73 (5): the render check's context has server.primary_ip
// and server.primary_port, rendered as the daemon renders them (the
// generated network vectors: the primary's address and port, "" and 0
// without a primary).
func TestRenderContextPrimary(t *testing.T) {
	t.Parallel()
	const tmpl = "{{server.primary_ip}}:{{server.primary_port}}"
	with := Server{ID: "srv_x", renderPrimaryIP: "203.0.113.9", renderPrimaryPort: 25565}
	if got := renderOnce(tmpl, renderContext(with, nil, jvm.Plan{})); got != "203.0.113.9:25565" {
		t.Fatalf("with a primary: %q", got)
	}
	if got := renderOnce(tmpl, renderContext(Server{ID: "srv_x"}, nil, jvm.Plan{})); got != ":0" {
		t.Fatalf("without a primary: %q", got)
	}
	// SPEC-0017 D3: a server on the host network binds the port and address of
	// its primary allocation, a server in any other mode its container port.
	//
	// Task: TASK-0535 AC-02
	const bind = "{{server.ip}}:{{server.container_port}}"
	for mode, want := range map[string]string{NetworkHost: "203.0.113.9:25565", NetworkBridge: "0.0.0.0:7777", NetworkCustom: "0.0.0.0:7777"} {
		srv := with
		srv.NetworkMode, srv.ContainerPort = mode, 7777
		if got := renderOnce(bind, renderContext(srv, nil, jvm.Plan{})); got != want {
			t.Errorf("%s: %q, want %q", mode, got, want)
		}
	}
	// Every key of the contract's allowlist is in the context (no key the
	// daemon renders renders empty here by omission).
	ctx := renderContext(with, map[string]string{"X": "v"}, jvm.Plan{})
	for _, k := range egg.Keys() {
		name := k.Name
		if k.Prefix {
			name += "X"
		}
		if _, ok := ctx[name]; !ok {
			t.Errorf("render context lacks %s", name)
		}
	}
	// A variable value that names a key stays literal (single pass, S-05).
	if got := renderOnce("{{var.X}}", renderContext(with, map[string]string{"X": "{{server.primary_port}}"}, jvm.Plan{})); got != "{{server.primary_port}}" {
		t.Fatalf("second pass: %q", got)
	}
}
