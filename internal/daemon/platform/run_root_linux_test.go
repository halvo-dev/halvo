//go:build linux && halvo_root

package platform

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// settingsPanel is the panel of a whole daemon. It answers the n-th Hello with
// the n-th settings, the last ones also to every later Hello.
type settingsPanel struct {
	daemonv1connect.UnimplementedNodeLinkHandler
	answer   *daemonv1.HelloResponse
	settings []*daemonv1.NodeSettings
	hellos   chan *daemonv1.HelloRequest
	reports  chan *daemonv1.NodeRuntimeReport
}

func (p *settingsPanel) Hello(_ context.Context, r *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
	answer := &daemonv1.HelloResponse{EnrollmentEpoch: p.answer.GetEnrollmentEpoch(), PanelOrigin: p.answer.GetPanelOrigin(), SigningKeys: p.answer.GetSigningKeys(), HeartbeatIntervalSeconds: 15, NodeSettings: p.settings[0]}
	if len(p.settings) > 1 {
		p.settings = p.settings[1:]
	}
	p.hellos <- r
	return answer, nil
}

func (p *settingsPanel) Connect(ctx context.Context, s daemonv1connect.NodeLinkConnectServerStream) error {
	for {
		m, err := s.Receive()
		if err != nil {
			return err
		}
		if r := m.GetNodeRuntime(); r != nil {
			select {
			case p.reports <- r:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

// freeAddresses are loopback addresses nobody listens on. They are not on
// 127.0.0.1, where another test could get the port once the daemon left it.
func freeAddresses(t *testing.T, n int) []string {
	t.Helper()
	var out []string
	for range n {
		l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.82.5.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Close() }()
		out = append(out, l.Addr().String())
	}
	return out
}

// The whole daemon with NodeLink v1.13: it starts with the listeners of its last
// settings, moves them with the answer to its Hello, tells the panel the new
// ports with the next one and reports what became of the settings. The test has no
// nft, so no server could start: the report has no MTU of the halvo network, and
// the doctor can read why.
//
// The store it finds is that of an earlier enrollment with a higher number: the
// panel was restored from a dump before it. halvod doctor and halvod maintenance
// beside the daemon leave its store alone, also after another enrollment.
//
// Task: TASK-0582 AC-01, AC-02; TASK-0675 AC-02; TASK-0715 AC-01, AC-02
func TestRunAppliesTheDaemonSettingsOfThePanel(t *testing.T) {
	runAppliesTheDaemonSettings(t, daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_NATIVE)
}

// The daemon in its Docker image does the same and reports that it is one.
//
// Task: TASK-0584 AC-02
// SPEC-0017 D14
func TestRunInTheImage(t *testing.T) {
	calls := replaceHostOfImage(t, os.Getpid(), nil)
	runAppliesTheDaemonSettings(t, daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_IMAGE)
	if *calls != 1 {
		t.Errorf("the container was checked %d times", *calls)
	}
}

func runAppliesTheDaemonSettings(t *testing.T, deployment daemonv1.DaemonDeployment) {
	t.Helper()
	savedBackups, savedGroups, savedInterface := newBackups, archiveGroups, interfaceHere
	t.Cleanup(func() {
		newBackups, archiveGroups, interfaceHere = savedBackups, savedGroups, savedInterface
	})
	interfaceHere = func(name string) error {
		if name != network.BridgeName {
			return fmt.Errorf("the daemon looks for the interface %q", name)
		}
		return nil // the network itself is fine
	}
	archiveGroups = backup.ArchiveGroups{Root: t.TempDir()}
	newBackups = func(ctx context.Context, o backup.Options) (*backup.Service, error) {
		o.Factory = func(backup.Mounts, *os.File) (backup.Runner, func(), error) {
			return nil, nil, errors.New("no backups here")
		}
		return backup.New(ctx, o)
	}
	t.Setenv("PATH", t.TempDir()) // no nft: the test must not touch the firewall of the host
	root := t.TempDir()
	dirs := map[string]string{}
	for _, name := range []string{"state", "servers", "docker"} {
		dirs[name] = filepath.Join(root, name)
		if err := os.Mkdir(dirs[name], 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DOCKER_HOST", "tcp://"+emptyDocker(t, dirs["docker"]).Listener.Addr().String())

	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	addresses := freeAddresses(t, 3)
	first := daemonsettings.Settings{Listen: &addresses[0], SFTPListen: &addresses[1]}
	moved := daemonsettings.Settings{Listen: &addresses[2], SFTPListen: new(""), LogMaxFile: new(int64(5)),
		TrustedProxies: &[]string{"127.0.0.0/8"}, ExtraOrigins: &[]string{"https://games.example.com"}}
	settings := func(revision uint64, s daemonsettings.Settings) *daemonv1.NodeSettings {
		return &daemonv1.NodeSettings{SettingsRevision: revision, ReservedSharedCores: 1, MemoryReserveMib: 1024, BridgeMtu: 1400, Daemon: s.Proto()}
	}
	panel := &settingsPanel{settings: []*daemonv1.NodeSettings{settings(2, moved)}, hellos: make(chan *daemonv1.HelloRequest, 16), reports: make(chan *daemonv1.NodeRuntimeReport, 64)}
	rpc := connect.NewServer()
	daemonv1connect.RegisterNodeLinkHandler(rpc, panel)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, rpc, httpserver.StreamOptions()...)
	web := httptest.NewUnstartedServer(mux)
	web.Config.Protocols = new(http.Protocols)
	web.Config.Protocols.SetUnencryptedHTTP2(true)
	web.Start()
	defer web.Close()
	panel.answer = &daemonv1.HelloResponse{EnrollmentEpoch: 1, PanelOrigin: web.URL, SigningKeys: []*daemonv1.SigningKey{{Kid: "current", PublicKey: pub}}}

	node := enroll.State{NodeID: ids.New(ids.Node), Epoch: 1, Panel: web.URL, PanelOrigin: web.URL, NodePublicKey: pub, SigningKeys: tokens.KeySet{"current": pub}}
	identity, err := json.Marshal(node)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(remoteState{Node: node.NodeID, Epoch: 1, Revision: 1, Status: statusApplied, Applied: first})
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"node.json": identity, "node.key": key, remoteStateFile: stored} {
		if err := os.WriteFile(filepath.Join(dirs["state"], name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	earlier, err := store.Open(t.Context(), dirs["state"], 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(earlier.Commit(t.Context(), nil, nil, &daemonv1.ServerStateChanged{}), earlier.Close()); err != nil {
		t.Fatal(err)
	}
	c, err := config.ParseEnv([]string{"run", "--dev", "--listen=127.0.0.1:1", "--state-dir", dirs["state"], "--servers-dir", dirs["servers"], "--backups-dir", filepath.Join(root, "backups"), "--install-log-dir", filepath.Join(root, "logs"), "--docker-root-dir", dirs["docker"],
		"--release-url=https://127.0.0.1:1"}, // no advisory list from the internet

		config.Env{Lookup: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatal(err)
	}

	c.ImageMode = deployment == daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_IMAGE

	for i := range c.Settings { // --dev needs the flag, which locks the setting
		if c.Settings[i].Flag == "listen" {
			c.Settings[i].Source = config.SourceDefault
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, c) }()
	deadline := time.After(time.Minute)
	hello := func(what, listen, sftp string) {
		t.Helper()
		select {
		case r := <-panel.hellos:
			got := fmt.Sprintf("%d %d", r.GetSystem().GetApiPort(), r.GetSftp().GetPort())
			if want := fmt.Sprintf("%d %d", listenPort(listen), listenPort(sftp)); got != want {
				t.Fatalf("%s: ports %s, want %s", what, got, want)
			}
			if got := r.GetSystem().GetDeployment(); got != deployment {
				t.Fatalf("%s: deployment %v", what, got)
			}
			if r.GetEnrollmentEpoch() != 1 || r.GetLastEventSeq() != 0 {
				t.Fatalf("%s: Hello of enrollment %d with event %d", what, r.GetEnrollmentEpoch(), r.GetLastEventSeq())
			}
		case err := <-done:
			t.Fatalf("%s: the daemon ended: %v", what, err)
		case <-deadline:
			t.Fatalf("%s: no Hello", what)
		}
	}
	open := func(address string) error {
		conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", address)
		if err == nil {
			_ = conn.Close()
		}
		return err
	}
	hello("the last settings", addresses[0], addresses[1])
	hello("the settings of the panel", addresses[2], "")
	for _, address := range addresses { // the previous ones stay for a while
		if err := open(address); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
	// Task: TASK-0583 AC-01, AC-02
	for _, tc := range []struct {
		origin, forwarded string
		want              int
	}{
		{"https://games.example.com", "198.51.100.7", http.StatusNoContent}, {web.URL, "198.51.100.7", http.StatusNoContent},
		{"https://evil.example", "198.51.100.7", http.StatusForbidden}, {"https://games.example.com", "not-an-address", http.StatusBadRequest},
	} {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodOptions, "http://"+addresses[2]+"/api/servers/"+ids.New(ids.Server)+"/fs/entries", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("X-Forwarded-For", tc.forwarded)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != tc.want {
			t.Errorf("a request from %s for %s: %d, want %d", tc.origin, tc.forwarded, res.StatusCode, tc.want)
		}
	}
	for reported := false; !reported; {
		select {
		case r := <-panel.reports:
			if o := r.GetNodeSettingsOutcome(); o.GetSettingsRevision() != 2 {
				continue
			} else if o.GetStatus() != statusApplied {
				t.Fatalf("answer %v", o)
			}
			rows := map[string]string{}
			for _, row := range r.GetDaemonSettings() {
				rows[row.GetKey()] = row.GetValue()
			}
			mtu, usable := rows["bridge_mtu"]
			if rows["listen"] != addresses[2] || rows["sftp_listen"] != "" || rows["log_max_file"] != "5" || usable {
				t.Fatalf("in force %v, with the MTU %q: %t", rows, mtu, usable)
			}
			reported = true
		case <-deadline:
			t.Fatal("no report")
		}
	}
	before := storeRows(t, dirs["state"])
	enrollNode(t, dirs["state"], 2)
	for _, args := range [][]string{{"doctor", "--probe", "--json"}, {"maintenance", "cleanup", "--dev", "--listen=127.0.0.1:1"}} {
		c, err := config.Parse(append(args, "--state-dir", dirs["state"], "--servers-dir", dirs["servers"]))
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if args[0] == "doctor" {
			Doctor(ctx, c, &out)
			if strings.Contains(out.String(), "store cannot be opened") {
				t.Error("doctor did not open the store:", &out)
			}
		} else if code := Maintenance(ctx, c, &out); code != 0 {
			t.Errorf("maintenance ended with %d: %s", code, &out)
		}
		after := storeRows(t, dirs["state"])
		for _, table := range []string{"meta", "events", "operation_meta", "operation_events", "revocation_meta", "revocation_seen", "revocation_restart", "watermark_users", "watermark_servers"} {
			if after[table] != before[table] {
				t.Errorf("%s: %s was %q and is %q", args[0], table, before[table], after[table])
			}
		}
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, address := range addresses {
		if open(address) == nil {
			t.Errorf("%s is still open", address)
		}
	}
	if check, ok := bridgeCheck(dirs["state"]); !ok || check.ID != "bridge_network" || check.Status != doctor.Failed || !strings.Contains(check.Detail, "no server on this node starts") {
		t.Errorf("the doctor: %+v", check)
	}
	// Task: TASK-0584 AC-03
	// Only the service of a host is measured by the host's mount namespace.
	compared, want := "", namespaceHost
	if b, err := os.ReadFile(filepath.Join(dirs["state"], mountNamespaceFile)); err == nil {
		compared = string(b)
	}
	if c.ImageMode {
		want = ""
	}
	if compared != want {
		t.Errorf("mount namespace %q, want %q", compared, want)
	}
	after, err := readRemoteState(dirs["state"])
	if err != nil || after.Previous != nil || after.Revision != 2 {
		t.Errorf("the change is not confirmed: %+v, %v", after, err)
	}
}
