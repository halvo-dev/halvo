//go:build linux && halvo_root

package platform

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// The start ends at a rootless Docker before the daemon looks at a container
// or a network of it.
//
// Task: TASK-0585 AC-02
func TestAttackRunRefusesRootlessDocker(t *testing.T) {
	var (
		mu    sync.Mutex
		asked []string
	)
	docker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Api-Version", "1.52")
		switch path := r.URL.Path; {
		case strings.HasSuffix(path, "/_ping"):
			_, _ = w.Write([]byte("OK"))
		case strings.HasSuffix(path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"CgroupVersion": "2", "DockerRootDir": "/home/games/.local/share/docker", "ServerVersion": "29.8.2", "SecurityOptions": []string{"name=seccomp,profile=builtin", "name=rootless", "name=cgroupns"}})
		default:
			mu.Lock()
			asked = append(asked, r.Method+" "+path)
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer docker.Close()
	t.Setenv("DOCKER_HOST", "tcp://"+docker.Listener.Addr().String())
	t.Setenv("PATH", t.TempDir()) // no nft: the test must not touch the firewall of the host

	root := t.TempDir()
	state, servers := filepath.Join(root, "state"), filepath.Join(root, "servers")
	for _, dir := range []string{state, servers} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	const panel = "https://127.0.0.1:1"
	node, err := json.Marshal(enroll.State{NodeID: ids.New(ids.Node), Epoch: 1, Panel: panel, PanelOrigin: panel, NodePublicKey: pub, SigningKeys: tokens.KeySet{"current": pub}})
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"node.json": node, "node.key": key} {
		if err := os.WriteFile(filepath.Join(state, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := config.ParseEnv([]string{"run", "--dev", "--listen=127.0.0.1:0", "--state-dir", state, "--servers-dir", servers, "--backups-dir", filepath.Join(root, "backups"), "--install-log-dir", filepath.Join(root, "logs"), "--release-url=" + panel},
		config.Env{Lookup: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), c)
	if !errors.Is(err, errRootlessDocker) || !strings.Contains(err.Error(), dockerModeFix(errRootlessDocker)) {
		t.Errorf("Run = %v, want the refusal with its fix", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 0 {
		t.Errorf("the daemon asked the refused Docker for %v", asked)
	}
}
