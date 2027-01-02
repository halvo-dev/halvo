package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type settingsDocker struct{ config network.Config }

type settingsQuarantine struct{ calls atomic.Int32 }

func (q *settingsQuarantine) Quarantine(context.Context) { q.calls.Add(1) }

type slowSettingsDocker struct {
	network.Docker
	once             sync.Once
	entered, release chan struct{}
}

func (d *slowSettingsDocker) Network(ctx context.Context, name string) (*network.NetworkInfo, error) {
	first := false
	d.once.Do(func() { first = true })
	if first {
		close(d.entered)
		select {
		case <-d.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return d.Docker.Network(ctx, name)
}

func (d settingsDocker) Network(context.Context, string) (*network.NetworkInfo, error) {
	return &network.NetworkInfo{Own: true, Driver: "bridge", BridgeName: d.config.Bridge, IPv4: d.config.IPv4, IPv6: d.config.IPv6, GatewayIPv4: d.config.IPv4.Addr().Next(), IPv6Enabled: true, ICC: true, IPMasquerade: true}, nil
}
func (settingsDocker) CreateNetwork(context.Context, string, network.Config) error { return nil }
func (settingsDocker) RemoveNetwork(context.Context, string) error                 { return nil }
func (settingsDocker) Subnets(context.Context, string) ([]netip.Prefix, error)     { return nil, nil }
func (settingsDocker) LocalNetworks(context.Context) ([]network.LocalNetwork, error) {
	return nil, nil
}
func (settingsDocker) Disconnect(context.Context, string) (int, error) { return 0, nil }

type settingsNFT struct {
	mu               sync.Mutex
	script           string
	data             []byte
	arm              bool
	block            bool
	failList         bool
	entered, release chan struct{}
}

func (n *settingsNFT) Apply(_ context.Context, script string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.script = script
	if n.arm {
		n.arm, n.block = false, true
	}
	var objects []any
	chain := ""
	match := func(left, right any) any {
		return map[string]any{"match": map[string]any{"op": "==", "left": left, "right": right}}
	}
	for _, line := range strings.Split(script, "\n") {
		fields := strings.Fields(line)
		if strings.HasPrefix(line, "\tchain ") {
			chain = fields[1]
			objects = append(objects, map[string]any{"chain": map[string]any{"family": "inet", "table": "halvo", "name": chain}})
			continue
		}
		if !strings.HasPrefix(line, "\t\t") || strings.HasPrefix(line, "\t\ttype ") {
			continue
		}
		expr := []any{match(map[string]any{"meta": map[string]any{"key": "iifname"}}, network.BridgeName)}
		if chain == "database_access" {
			port, err := strconv.Atoi(fields[7])
			if err != nil {
				return err
			}
			expr = append(expr, match(map[string]any{"payload": map[string]any{"protocol": fields[2], "field": "daddr"}}, fields[4]), match(map[string]any{"payload": map[string]any{"protocol": "tcp", "field": "dport"}}, port), map[string]any{"accept": nil})
		} else if len(fields) == 4 && fields[2] == "jump" {
			expr = append(expr, map[string]any{"jump": map[string]any{"target": fields[3]}})
		} else {
			expr = append(expr, map[string]any{"drop": nil})
		}
		objects = append(objects, map[string]any{"rule": map[string]any{"family": "inet", "table": "halvo", "chain": chain, "expr": expr}})
	}
	data, err := json.Marshal(map[string]any{"nftables": objects})
	n.data = data
	return err
}
func (n *settingsNFT) List(ctx context.Context) ([]byte, error) {
	n.mu.Lock()
	if n.failList {
		n.mu.Unlock()
		return nil, network.ErrUnavailable
	}
	data := append([]byte(nil), n.data...)
	// Arm only after Apply changed the desired table, not the pre-apply check.
	blocked := n.block
	n.block = false
	entered, release := n.entered, n.release
	n.mu.Unlock()
	if blocked {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return data, nil
}

// This runtime proves node commands neither fetch a server nor touch containers.
type settingsRuntime struct{}

func (settingsRuntime) List(context.Context) ([]runtime.Container, error) { return nil, nil }
func (settingsRuntime) Find(context.Context, string) (*runtime.Container, error) {
	return nil, runtime.Failure("not_found")
}
func (settingsRuntime) Create(context.Context, *daemonv1.ServerSpec, runtime.Launch) (*runtime.Container, error) {
	return nil, runtime.Failure("not_implemented")
}
func (settingsRuntime) Remove(context.Context, string) error {
	return runtime.Failure("not_implemented")
}
func (settingsRuntime) Attach(context.Context, string) (runtime.Attachment, error) {
	return nil, runtime.Failure("not_implemented")
}
func (settingsRuntime) Start(context.Context, string) error {
	return runtime.Failure("not_implemented")
}
func (settingsRuntime) Logs(context.Context, string, time.Time, time.Time) (io.ReadCloser, error) {
	return nil, runtime.Failure("not_implemented")
}
func (settingsRuntime) Signal(context.Context, string, daemonv1.StopSignal) error {
	return runtime.Failure("not_implemented")
}
func (settingsRuntime) Kill(context.Context, string) error { return runtime.Failure("not_implemented") }
func (settingsRuntime) Wait(context.Context, string) (int32, error) {
	return 0, runtime.Failure("not_implemented")
}

func settingsPush(s *daemonv1.NodeSettings) *daemonv1.Command {
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_ApplyNodeSettings{ApplyNodeSettings: &daemonv1.ApplyNodeSettings{NodeSettings: s}}}
}

func settingsHarness(t *testing.T) (*nodeSettingsController, *settingsNFT, *store.Store) {
	t.Helper()
	db, err := store.Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := network.Config{Bridge: network.BridgeName, IPv4: netip.MustParsePrefix(network.DefaultIPv4), IPv6: netip.MustParsePrefix(network.DefaultIPv6)}
	nft := &settingsNFT{}
	guard := &network.Guard{Docker: settingsDocker{cfg}, NFT: nft, Config: cfg, RequireSettings: true}
	if _, _, err := guard.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	return &nodeSettingsController{db: db, guard: guard}, nft, db
}

func TestNodeSettingsPushReadBackRevisionAndStaleSnapshots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, nft, db := settingsHarness(t)
		if c.guard.Require() == nil {
			t.Fatal("start admitted before Hello")
		}
		settings := &daemonv1.NodeSettings{SettingsRevision: 1, ReservedSharedCores: 1, MemoryReserveMib: 512, ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}}, ContainerAccess: []*daemonv1.ContainerAccess{{Address: settingsAddress(t), Port: 3306}}}
		if err := c.Hello(t.Context(), settings); err != nil {
			t.Fatal(err)
		}
		if err := c.guard.Require(); err != nil {
			t.Fatal(err)
		}
		manager, err := server.New(t.Context(), server.Options{Store: db, Runtime: settingsRuntime{}, Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 40, nil }, 1<<30, 1<<20), GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
			t.Error("node command fetched server")
			return nil, runtime.Failure("not_found")
		}, NodeSettings: c.Outcome})
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()
		// A change must wait for an actual nft read-back, beyond the former 3 s lane.
		settings = proto.Clone(settings).(*daemonv1.NodeSettings)
		settings.SettingsRevision = 2
		settings.ContainerAccess[0].Port = 3307
		nft.mu.Lock()
		nft.arm = true
		nft.entered = make(chan struct{})
		nft.release = make(chan struct{})
		nft.mu.Unlock()
		command := settingsPush(settings)
		result := make(chan *daemonv1.ConnectRequest, 1)
		go func() {
			reply, err := manager.Submit(t.Context(), command)
			if err != nil {
				t.Error(err)
			}
			result <- reply
		}()
		<-nft.entered
		synctest.Sleep(4 * time.Second)
		select {
		case <-result:
			close(nft.release)
			t.Fatal("acknowledged before nft read-back")
		default:
		}
		if revision, err := db.AppliedSettingsRevision(t.Context()); err != nil || revision != 1 {
			t.Fatal("unverified revision reported", revision, err)
		}
		close(nft.release)
		synctest.Wait()
		reply := <-result
		if reply.GetCommandResult().GetNodeSettings().GetSettingsRevision() != 2 {
			t.Fatal(reply)
		}
		// Revoke, then deliver stale GetServer/UpdateResources/Hello/push snapshots.
		stale := proto.Clone(settings).(*daemonv1.NodeSettings)
		revoked := proto.Clone(settings).(*daemonv1.NodeSettings)
		revoked.SettingsRevision = 3
		revoked.ContainerAccess = nil
		before := time.Now()
		reply, err = manager.Submit(t.Context(), settingsPush(revoked))
		if err != nil {
			t.Fatal(err)
		}
		if time.Since(before) >= 60*time.Second || reply.GetCommandResult().GetNodeSettings().GetSettingsRevision() != 3 {
			t.Fatal("late or wrong revoke", reply)
		}
		for _, path := range []string{"GetServer", "UpdateResources", "Hello", "ApplyNodeSettings"} {
			switch path {
			case "Hello":
				err = c.Hello(t.Context(), stale)
			case "ApplyNodeSettings":
				reply, err = manager.Submit(t.Context(), settingsPush(stale))
				if reply.GetCommandResult().GetNodeSettings().GetSettingsRevision() != 3 {
					t.Fatal(reply)
				}
			default:
				err = c.Snapshot(t.Context(), stale)
			}
			if err != nil {
				t.Fatal(path, err)
			}
			stored, err := db.NodeSettings(t.Context())
			if err != nil || stored.GetSettingsRevision() != 3 || len(stored.GetContainerAccess()) != 0 {
				t.Fatal(path, "restored stale grant", stored, err)
			}
		}
		nft.mu.Lock()
		hasGrant := strings.Contains(nft.script, "database_access")
		nft.mu.Unlock()
		if hasGrant {
			t.Fatal("stale snapshot regranted access")
		}
		hello, err := manager.HelloSnapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, status := range hello.GetCommands() {
			if status.GetCommandId() == command.GetCommandId() {
				found = status.GetResult().GetNodeSettings().GetSettingsRevision() == 2
			}
		}
		if !found {
			t.Fatal("Hello omitted node settings outcome")
		}
	})
}

func TestNodeSettingsBootFenceAndPersistenceFailure(t *testing.T) {
	c, nft, db := settingsHarness(t)
	settings := &daemonv1.NodeSettings{SettingsRevision: 8, ReservedSharedCores: 1, MemoryReserveMib: 512, ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}}, ContainerAccess: []*daemonv1.ContainerAccess{{Address: settingsAddress(t), Port: 3306}}}
	// Simulate durable state left by a previous daemon, without trusting its
	// grants or applied marker in this runtime.
	if err := db.SetNodeSettings(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppliedSettingsRevision(t.Context(), 8); err != nil {
		t.Fatal(err)
	}
	stale := proto.Clone(settings).(*daemonv1.NodeSettings)
	stale.SettingsRevision = 7
	if revision, err := c.Apply(t.Context(), stale); err != nil || revision != 0 {
		t.Fatal("stale boot snapshot claimed unapplied revision", revision, err)
	}
	if err := c.Hello(t.Context(), stale); err != nil || c.guard.Require() == nil {
		t.Fatal("stale Hello released startup fence")
	}
	nft.mu.Lock()
	hasGrant := strings.Contains(nft.script, "database_access")
	nft.mu.Unlock()
	if hasGrant {
		t.Fatal("cached grant applied before fresh Hello")
	}
	if err := c.Hello(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	c.guard.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	if err := c.Hello(t.Context(), stale); err != nil || c.guard.Require() != nil {
		t.Fatal("stale live Hello gated current settings or failed", err)
	}
	if revision, err := db.AppliedSettingsRevision(t.Context()); err != nil || revision != 8 {
		t.Fatal("stale Hello changed applied revision", revision, err)
	}
	if !strings.Contains(logs.String(), "received_settings_revision=7") || !strings.Contains(logs.String(), "applied_settings_revision=8") {
		t.Fatal("stale Hello did not report the applied revision", logs.String())
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	settings.SettingsRevision++
	if _, err := c.Apply(t.Context(), settings); err == nil {
		t.Fatal("persistence error hidden")
	}
	nft.mu.Lock()
	hasGrant = strings.Contains(nft.script, "database_access")
	nft.mu.Unlock()
	if hasGrant || !c.guard.Verified() {
		t.Fatal("storage failure retained grants or quarantined the verified node")
	}
	if c.guard.Require() == nil {
		t.Fatal("storage failure admitted starts through a verified closed table")
	}
}

func TestUnchangedNodeSettingsRequireReadBackAndCanRepairHelloFailure(t *testing.T) {
	c, nft, db := settingsHarness(t)
	settings := &daemonv1.NodeSettings{SettingsRevision: 1, ReservedSharedCores: 1, MemoryReserveMib: 512, ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}}, ContainerAccess: []*daemonv1.ContainerAccess{{Address: settingsAddress(t), Port: 3306}}}
	if err := c.Hello(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	manager, err := server.New(t.Context(), server.Options{Store: db, Runtime: settingsRuntime{}, Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 40, nil }, 1<<30, 1<<20), GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
		t.Error("node command fetched server")
		return nil, runtime.Failure("not_found")
	}, NodeSettings: c.Outcome})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	// No ACL change: SetContainerAccess cannot perform the read-back for us.
	settings.SettingsRevision = 2
	settings.MemoryReserveMib = 1024
	nft.mu.Lock()
	nft.failList = true
	nft.mu.Unlock()
	reply, err := manager.Submit(t.Context(), settingsPush(settings))
	if err != nil {
		t.Fatal(err)
	}
	result := reply.GetCommandResult()
	if result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || result.GetNodeSettings() != nil {
		t.Fatal("acknowledged an unchanged set without nft read-back", result)
	}
	if err := c.Hello(t.Context(), settings); err == nil || c.guard.Require() == nil {
		t.Fatal("failed Hello did not retain its start gate")
	}
	nft.mu.Lock()
	nft.failList = false
	nft.mu.Unlock()
	// Repair through the still-open command stream, without another Hello.
	reply, err = manager.Submit(t.Context(), settingsPush(settings))
	if err != nil || reply.GetCommandResult().GetNodeSettings().GetSettingsRevision() != 2 || c.guard.Require() != nil {
		t.Fatal("push could not repair the failed Hello", reply, err)
	}
}

func TestUnchangedGetServerSettingsOutliveRPCBudget(t *testing.T) {
	for _, slow := range []string{"nft", "docker", "already-canceled"} {
		t.Run(slow, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, nft, db := settingsHarness(t)
				settings := &daemonv1.NodeSettings{SettingsRevision: 1, ReservedSharedCores: 1, MemoryReserveMib: 512, ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}}, ContainerAccess: []*daemonv1.ContainerAccess{{Address: settingsAddress(t), Port: 3306}}}
				if err := c.Hello(t.Context(), settings); err != nil {
					t.Fatal(err)
				}
				q := &settingsQuarantine{}
				c.guard.Quarantine = q
				entered, release := make(chan struct{}), make(chan struct{})
				switch slow {
				case "nft":
					nft.mu.Lock()
					nft.block, nft.entered, nft.release = true, entered, release
					nft.mu.Unlock()
				case "docker":
					c.guard.Docker = &slowSettingsDocker{Docker: c.guard.Docker, entered: entered, release: release}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				if slow == "already-canceled" {
					cancel()
				}
				done := make(chan error, 1)
				go func() { done <- c.Snapshot(ctx, settings) }()
				if slow != "already-canceled" {
					<-entered
					synctest.Sleep(3 * time.Second)
					close(release)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if ctx.Err() == nil || q.calls.Load() != 0 || c.guard.Require() != nil {
					t.Fatal("RPC cancellation quarantined or gated the healthy node", ctx.Err(), q.calls.Load())
				}
				nft.mu.Lock()
				grant := strings.Contains(nft.script, "database_access")
				nft.mu.Unlock()
				if revision, err := db.AppliedSettingsRevision(t.Context()); err != nil || revision != 1 || !grant {
					t.Fatal("RPC deadline revoked the unchanged grant", revision, grant, err)
				}
			})
		})
	}
}

func TestFailedSettingsVerificationRevokesActiveGrantsWithoutQuarantine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, nft, db := settingsHarness(t)
		settings := &daemonv1.NodeSettings{SettingsRevision: 1, ReservedSharedCores: 1, MemoryReserveMib: 512, ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}}, ContainerAccess: []*daemonv1.ContainerAccess{{Address: settingsAddress(t), Port: 3306}}}
		if err := c.Hello(t.Context(), settings); err != nil {
			t.Fatal(err)
		}
		q := &settingsQuarantine{}
		c.guard.Quarantine = q
		// The unchanged set reaches VerifySettings, then the local verification
		// budget expires. Subsequent reads work, so the failure path can revoke.
		nft.mu.Lock()
		if !strings.Contains(nft.script, "database_access") {
			t.Fatal("test did not start with an active grant")
		}
		nft.block, nft.entered, nft.release = true, make(chan struct{}), make(chan struct{})
		nft.mu.Unlock()
		settings.SettingsRevision = 2
		started := time.Now()
		if _, err := c.Apply(t.Context(), settings); err == nil {
			t.Fatal("verification timeout acknowledged settings")
		}
		if elapsed := time.Since(started); elapsed != network.EgressTimeout {
			t.Fatal("verification is not bounded", elapsed)
		}
		nft.mu.Lock()
		grant := strings.Contains(nft.script, "database_access")
		nft.mu.Unlock()
		if grant || q.calls.Load() != 0 || c.guard.Require() == nil || c.guard.AccessStatus() == nil {
			t.Fatal("failed apply retained grants, quarantined, admitted starts or hid status", grant, q.calls.Load())
		}
		if revision, err := db.AppliedSettingsRevision(t.Context()); err != nil || revision != 0 {
			t.Fatal("expired verification prevented the durable revoke marker", revision, err)
		}
		if revision, err := c.Apply(t.Context(), settings); err != nil || revision != 2 || c.guard.Require() != nil {
			t.Fatal("next delivery did not repair verification", revision, err)
		}
	})
}

// SPEC-0013 D28, AC-6 (TASK-0121): NodeSettings.macvlan reaches the macvlan
// manager from Hello (before any command is served) and from
// ApplyNodeSettings; a snapshot with a lower settings_revision is ignored.
func TestNodeSettingsMacvlanPool(t *testing.T) {
	c, _, _ := settingsHarness(t)
	c.macvlan = &macvlan.Manager{}
	if err := c.macvlan.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	base := func(rev uint64, pool *daemonv1.MacvlanPool) *daemonv1.NodeSettings {
		return &daemonv1.NodeSettings{SettingsRevision: rev, ReservedSharedCores: 1, MemoryReserveMib: 512, Macvlan: pool}
	}
	poolA := &daemonv1.MacvlanPool{Subnet: "192.168.50.0/24", Gateway: "192.168.50.1", IpRange: "192.168.50.128/26"}
	poolB := &daemonv1.MacvlanPool{Subnet: "10.20.0.0/16", Gateway: "10.20.0.1", IpRange: "10.20.8.0/24"}
	if err := c.Hello(t.Context(), base(5, poolA)); err != nil {
		t.Fatal(err)
	}
	if p := c.macvlan.Pool(); p == nil || p.Range.String() != "192.168.50.128/26" {
		t.Fatalf("pool after Hello: %+v", p)
	}
	if _, err := c.Apply(t.Context(), base(4, poolB)); err != nil {
		t.Fatal(err)
	}
	if p := c.macvlan.Pool(); p == nil || p.Range.String() != "192.168.50.128/26" {
		t.Fatalf("a lower revision changed the pool: %+v", p)
	}
	if _, err := c.Apply(t.Context(), base(6, poolB)); err != nil {
		t.Fatal(err)
	}
	if p := c.macvlan.Pool(); p == nil || p.Range.String() != "10.20.8.0/24" {
		t.Fatalf("pool after ApplyNodeSettings: %+v", p)
	}
	if _, err := c.Apply(t.Context(), base(7, nil)); err != nil {
		t.Fatal(err)
	}
	if p := c.macvlan.Pool(); p != nil {
		t.Fatalf("removed pool kept: %+v", p)
	}
}
