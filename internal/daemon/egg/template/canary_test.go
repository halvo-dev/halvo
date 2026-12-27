package template_test

import (
	"context"
	"crypto/ed25519"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/egg"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/egg/template"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

const canary = "CANARY-7f3a9c1e-not-reachable"

// AC-22 canary test: daemon configuration, a node key, the signing key cache,
// the process environment and the journal hold a canary; no template — the
// vectors, the hostile corpus, and templates naming every canary location —
// renders it.
// The startup line of a shell-mode egg reaches them just as little (D65).
//
// Task: TASK-0555 AC-02
// AC: SPEC-0002 AC-22
// AC: SPEC-0002 AC-58
func TestCanaryUnreachable(t *testing.T) {
	t.Setenv("HALVO_CANARY", canary)
	t.Setenv("HOME", canary)
	cfg, err := config.Parse([]string{"run", "--dev", "--listen", "127.0.0.1:8443", "--state-dir", t.TempDir(), "--allowed-image", "halvo/" + strings.ToLower(canary) + ":m1"})
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	keyText := string(key)
	db, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	journalSpec := &daemonv1.ServerSpec{ServerId: "srv_01jd5m3w9q8k7c6v5b4n3x2z1a", Generation: 1, Image: canary}
	b, err := proto.Marshal(journalSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Commit(context.Background(), &store.Server{ID: "srv_01jd5m3w9q8k7c6v5b4n3x2z1b", Spec: b}, []*store.Command{{ID: "cmd_" + canary, ServerID: "srv_01jd5m3w9q8k7c6v5b4n3x2z1b", Action: "start", ReceivedAt: time.Now()}}, nil); err != nil {
		t.Fatal(err)
	}
	secrets := []string{canary, keyText, strings.ToLower(canary), cfg.StateDir}
	// The context comes only from the server's own spec. Its values carry no
	// canary; the daemon state above does.
	spec := &daemonv1.ServerSpec{ServerId: "srv_01jd5m3w9q8k7c6v5b4n3x2z1a", ContainerPort: 25565, Environment: map[string]string{"A": "a"}, Limits: &daemonv1.ServerLimits{MemoryBytes: 1 << 30, CpuPercent: 100, DiskBytes: 1 << 30}}
	c := template.NewContext(spec, "172.29.0.1", 768)
	templates := []string{"{{config.token}}", "{{env.HOME}}", "{{env.HALVO_CANARY}}", "{{node.key}}", "{{server.build.env.HALVO_CANARY}}", "${HALVO_CANARY}", "{{var.HALVO_CANARY}}", "{{env.{{var.A}}}}", "{{signing_keys}}", "{{journal}}"}
	for _, v := range slices.Concat(egg.Vectors(), egg.ResourceVectors(), egg.NetworkVectors(), egg.LocationVectors()) {
		templates = append(templates, v.Template)
	}
	for _, name := range os.Environ() {
		k, _, _ := strings.Cut(name, "=")
		templates = append(templates, "{{"+k+"}}", "{{env."+k+"}}", "{{var."+k+"}}", "${"+k+"}")
	}
	for _, field := range []string{"StateDir", "Panel", "Token", "Listen", "TLSKey", "Images", "DockerRootDir"} {
		templates = append(templates, "{{config."+field+"}}", "{{."+field+"}}", "{{node."+field+"}}")
	}
	for _, tmpl := range templates {
		for _, render := range []func(string, template.Context) (string, error){template.Render, template.RenderShell} {
			out, err := render(tmpl, c)
			if err != nil {
				continue
			}
			for _, s := range secrets {
				if s != "" && strings.Contains(out, s) {
					t.Fatalf("template %q rendered a canary", tmpl)
				}
			}
		}
	}
}
