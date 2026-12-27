package nodelink_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// negotiateHostFacts adds v1.13 to the negotiated versions for one test; the
// product constants stay as they are until every v1.13 feature is built.
func negotiateHostFacts(t *testing.T) {
	t.Helper()
	node, link := infra.SupportedContractVersions, nodelink.SupportedContractVersions
	infra.SupportedContractVersions = append([]string{infra.HostFactsContractVersion}, node...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
	t.Cleanup(func() { infra.SupportedContractVersions, nodelink.SupportedContractVersions = node, link })
}

// hostFacts are the fields of TASK-0580 as an admin reads them; nil is absent.
type hostFacts struct {
	Swap, Interfaces, Load, SwapTotal, SwapUsed, Disks any
}

type factsWorld struct {
	p     *paneltest.Panel
	admin string
}

func (w *factsWorld) get(t *testing.T, path string) map[string]any {
	t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + path, Cookie: w.admin})
	if res.Status != http.StatusOK {
		t.Fatalf("%s: %d %s", path, res.Status, res.Body)
	}
	var out map[string]any
	res.JSON(t, &out)
	return out
}

func (w *factsWorld) facts(t *testing.T, d *paneltest.Daemon) hostFacts {
	t.Helper()
	node, stats := w.get(t, d.NodeID), w.get(t, d.NodeID+"/stats")
	out := hostFacts{Swap: node["swap_accounting"], Interfaces: node["interface_addresses"], Disks: stats["disks"]}
	if samples, _ := stats["samples"].([]any); len(samples) > 0 {
		last, _ := samples[len(samples)-1].(map[string]any)
		out.Load, out.SwapTotal, out.SwapUsed = last["load_avg1_permille"], last["swap_total_bytes"], last["swap_used_bytes"]
	}
	return out
}

func runtimeReport(address string) *daemonv1.ConnectRequest {
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: &daemonv1.NodeRuntimeReport{
		IoWeightSupported: true, SwapAccounting: daemonv1.SwapAccounting_SWAP_ACCOUNTING_UNSUPPORTED,
		InterfaceAddresses: []*daemonv1.InterfaceAddress{{Interface: "eth0", Address: address}},
	}}}
}

func useReport(at time.Time, epoch uint64, load uint32, mount string) *daemonv1.ConnectRequest {
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: &daemonv1.ResourceReport{
		SampledAt: timestamppb.New(at), Epoch: epoch,
		Node: &daemonv1.NodeResources{MemoryTotalBytes: 8 << 30, LoadAvg1Permille: &load, LoadAvg5Permille: &load, LoadAvg15Permille: &load,
			SwapTotalBytes: proto.Uint64(4096), SwapUsedBytes: proto.Uint64(1024),
			Disks: []*daemonv1.NodeDisk{{MountPoint: mount, TotalBytes: 100, UsedBytes: 40, Purposes: []daemonv1.NodeDiskPurpose{1, 7}}}},
	}}}
}

func reported(address string, load float64, mount string) hostFacts {
	return hostFacts{Swap: "unsupported", Interfaces: []any{map[string]any{"interface": "eth0", "address": address}},
		Load: load, SwapTotal: 4096.0, SwapUsed: 1024.0,
		Disks: []any{map[string]any{"mount_point": mount, "total_bytes": 100.0, "used_bytes": 40.0, "purposes": []any{"root", "docker"}}}}
}

// notReported is what an admin sees of a node that reported no host facts.
var notReported = hostFacts{Swap: "unknown"}

// The host facts of a v1.13 node arrive over its stream and are served; the
// same reports of an older node store everything but them, and the admin sees
// "not reported" and never a zero.
//
// Task: TASK-0580 AC-01
func TestHostFactsOverTheStream(t *testing.T) {
	negotiateHostFacts(t)
	p := paneltest.New(t, paneltest.Options{})
	w := &factsWorld{p: p, admin: p.Login(p.CreateUser("root", true))}
	for _, version := range []string{"v1.13", "v1.12", "v1.11", "v1.10"} {
		d := p.EnrollNode("node-" + version[1:])
		if got := w.facts(t, d); got != notReported {
			t.Errorf("%s before the first Hello: %+v", version, got)
		}
		d.Contract = version
		d.MustHello(t)
		stream := d.Connect(t)
		for _, m := range []*daemonv1.ConnectRequest{runtimeReport("198.51.100.7"), useReport(p.Clock.Now(), d.Epoch, 1250, "/")} {
			if err := stream.Send(m); err != nil {
				t.Fatal(err)
			}
		}
		paneltest.Eventually(t, 20*time.Second, version+" reports stored", func() bool {
			samples, _ := w.get(t, d.NodeID+"/stats")["samples"].([]any)
			return len(samples) == 1 && w.get(t, d.NodeID)["io_weight_supported"] == true
		})
		want := notReported
		if version == "v1.13" {
			want = reported("198.51.100.7", 1250, "/")
		}
		if got := w.facts(t, d); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", version, got, want)
		}
	}
}

// The reports of one node never change another node (S-04). A report names no
// node: it counts for the node of its connection, and only in the epoch of
// that connection.
//
// Task: TASK-0580 AC-02
func TestHostFactsOfOneNodeNeverChangeAnother(t *testing.T) {
	negotiateHostFacts(t)
	p := paneltest.New(t, paneltest.Options{})
	w := &factsWorld{p: p, admin: p.Login(p.CreateUser("root", true))}
	a, b := p.EnrollNode("a"), p.EnrollNode("b")
	// b is in its second epoch, so that its epoch is not a's.
	if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET enrollment_epoch = 2 WHERE id = $1`, b.NodeID); err != nil {
		t.Fatal(err)
	}
	b.Epoch = 2
	for _, d := range []*paneltest.Daemon{a, b} {
		d.Contract = infra.HostFactsContractVersion
		d.MustHello(t)
	}
	process := func(d *paneltest.Daemon, epoch uint64, m *daemonv1.ConnectRequest) error {
		_, err := p.App.NodeLink.Process(t.Context(), d.NodeID, int64(epoch), m) //nolint:gosec // small
		return err
	}
	for _, m := range []*daemonv1.ConnectRequest{runtimeReport("203.0.113.2"), useReport(p.Clock.Now(), b.Epoch, 2000, "/srv/b")} {
		if err := process(b, b.Epoch, m); err != nil {
			t.Fatal(err)
		}
	}
	wantB := reported("203.0.113.2", 2000, "/srv/b")
	check := func(when string, wantA hostFacts) {
		t.Helper()
		if got := w.facts(t, a); !reflect.DeepEqual(got, wantA) {
			t.Errorf("%s: node a %+v, want %+v", when, got, wantA)
		}
		if got := w.facts(t, b); !reflect.DeepEqual(got, wantB) {
			t.Errorf("%s: node b %+v, want %+v", when, got, wantB)
		}
	}
	check("b reported", notReported)

	// a claims b's epoch in its report: it changes neither node.
	p.Clock.Advance(infra.ReportInterval)
	if err := process(a, a.Epoch, useReport(p.Clock.Now(), b.Epoch, 9000, "/evil")); err != nil {
		t.Fatal(err)
	}
	check("a report with the epoch of b", notReported)

	// a reports its own facts over its own connection.
	stream := a.Connect(t)
	for _, m := range []*daemonv1.ConnectRequest{runtimeReport("203.0.113.1"), useReport(p.Clock.Now(), a.Epoch, 1000, "/srv/a")} {
		if err := stream.Send(m); err != nil {
			t.Fatal(err)
		}
	}
	wantA := reported("203.0.113.1", 1000, "/srv/a")
	paneltest.Eventually(t, 20*time.Second, "the reports of a stored", func() bool { return reflect.DeepEqual(w.facts(t, a), wantA) })
	check("a reported", wantA)

	// A connection of an earlier enrollment of b changes nothing.
	p.Clock.Advance(infra.ReportInterval)
	if err := process(b, 1, runtimeReport("203.0.113.66")); err == nil {
		t.Error("a runtime report of an earlier epoch is accepted")
	}
	if err := process(b, 1, useReport(p.Clock.Now(), 1, 6600, "/evil")); err == nil {
		t.Error("a resource report of an earlier epoch is accepted")
	}
	check("reports of an earlier enrollment", wantA)
}

// An invalid address or disk costs only itself: the rest of the report is
// stored, and the log says so once per minute without a text of the node
// (S-07).
//
// Task: TASK-0580 AC-01
func TestInvalidHostFactsAreLeftOut(t *testing.T) {
	negotiateHostFacts(t)
	p := paneltest.New(t, paneltest.Options{})
	w := &factsWorld{p: p, admin: p.Login(p.CreateUser("root", true))}
	d := p.EnrollNode("node")
	d.Contract = infra.HostFactsContractVersion
	d.MustHello(t)
	process := func(m *daemonv1.ConnectRequest) {
		t.Helper()
		if _, err := p.App.NodeLink.Process(t.Context(), d.NodeID, int64(d.Epoch), m); err != nil { //nolint:gosec // small
			t.Fatal(err)
		}
	}
	const evil = "evil-text"
	report := func() {
		t.Helper()
		rt := runtimeReport("198.51.100.7")
		rt.GetNodeRuntime().InterfaceAddresses = append(rt.GetNodeRuntime().InterfaceAddresses, &daemonv1.InterfaceAddress{Interface: "eth0", Address: evil})
		use := useReport(p.Clock.Now(), d.Epoch, 1250, "/")
		use.GetResourceReport().Node.Disks = append(use.GetResourceReport().Node.Disks, &daemonv1.NodeDisk{MountPoint: evil, Purposes: []daemonv1.NodeDiskPurpose{1}})
		process(rt)
		process(use)
	}
	report()
	if got, want := w.facts(t, d), reported("198.51.100.7", 1250, "/"); !reflect.DeepEqual(got, want) {
		t.Errorf("a report with one bad address and one bad disk: %+v, want %+v", got, want)
	}
	if node := w.get(t, d.NodeID); node["io_weight_supported"] != true {
		t.Errorf("the rest of the runtime report is lost: %v", node["io_weight_supported"])
	}
	const line = "invalid host facts or settings of a report left out"
	if logs := p.Logs.String(); strings.Count(logs, line) != 1 || strings.Contains(logs, evil) || strings.Contains(logs, "invalid ResourceReport dropped") {
		t.Errorf("want one line without the text of the node:\n%s", logs)
	}
	p.Clock.Advance(nodelink.DroppedReportLogInterval)
	report()
	if logs := p.Logs.String(); strings.Count(logs, line) != 2 || !strings.Contains(logs, `"reports":2`) {
		t.Errorf("want a second line that counts the one before it:\n%s", logs)
	}

	// A list without a valid address is no list: the admin sees "not
	// reported" and not a node without addresses.
	process(runtimeReport("127.0.0.1"))
	if got := w.facts(t, d); got.Interfaces != nil || got.Swap != "unsupported" {
		t.Errorf("only a bad address: %+v", got)
	}
}

// The facts belong to the daemon that reported them. After a rollback below
// v1.13, a new enrollment or a decommission the admin sees "not reported"
// again, and a panel restart keeps what an offline node said last.
//
// Task: TASK-0580 AC-01
func TestHostFactsFollowTheDaemon(t *testing.T) {
	negotiateHostFacts(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	w := &factsWorld{p: p, admin: p.Login(root)}
	d := p.EnrollNode("node")
	d.Contract = infra.HostFactsContractVersion
	report := func() {
		t.Helper()
		d.MustHello(t)
		p.Clock.Advance(infra.ReportInterval)
		for _, m := range []*daemonv1.ConnectRequest{runtimeReport("198.51.100.7"), useReport(p.Clock.Now(), d.Epoch, 1250, "/")} {
			if _, err := p.App.NodeLink.Process(t.Context(), d.NodeID, int64(d.Epoch), m); err != nil { //nolint:gosec // small
				t.Fatal(err)
			}
		}
	}
	want := reported("198.51.100.7", 1250, "/")
	report()
	p.Clock.Advance(10 * time.Minute) // offline
	if got := w.facts(t, d); !reflect.DeepEqual(got, want) {
		t.Errorf("offline: %+v, want %+v", got, want)
	}
	var stored struct {
		Addresses json.RawMessage
		Swap      *string
	}
	read := func() {
		t.Helper()
		if err := p.Pool.QueryRow(t.Context(), `SELECT interface_addresses, swap_accounting FROM infra.nodes WHERE id = $1`, d.NodeID).Scan(&stored.Addresses, &stored.Swap); err != nil {
			t.Fatal(err)
		}
	}
	if read(); stored.Swap == nil || *stored.Swap != "unsupported" || !strings.Contains(string(stored.Addresses), "198.51.100.7") {
		t.Errorf("the facts are not in the database: %+v", stored)
	}

	d.Contract = "v1.12"
	d.MustHello(t)
	if got := w.facts(t, d); got != notReported {
		t.Errorf("after a rollback to v1.12: %+v", got)
	}
	d.Contract = infra.HostFactsContractVersion
	report()
	if got := w.facts(t, d); !reflect.DeepEqual(got, want) {
		t.Errorf("after the update to v1.13: %+v, want %+v", got, want)
	}

	enrollment, err := p.App.Infra.IssueEnrollmentToken(t.Context(), d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if d, _, err = p.EnrollWith(enrollment.Token); err != nil {
		t.Fatal(err)
	}
	d.Contract = infra.HostFactsContractVersion
	d.MustHello(t)
	if got := w.facts(t, d); got != notReported {
		t.Errorf("a new enrollment shows the facts of the previous host: %+v", got)
	}
	if read(); stored.Swap != nil || stored.Addresses != nil {
		t.Errorf("a new enrollment keeps the stored facts: %+v", stored)
	}

	report()
	if got := w.facts(t, d); !reflect.DeepEqual(got, want) {
		t.Errorf("after the new enrollment: %+v, want %+v", got, want)
	}
	p.Clock.Advance(infra.OnlineWindow + 1) // only a lost node can be decommissioned
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + d.NodeID + "/decommission", Cookie: p.SudoLogin(root), Body: map[string]any{"confirm_name": "node"}})
	if res.Status != http.StatusOK {
		t.Fatalf("decommission: %d %s", res.Status, res.Body)
	}
	if got := w.facts(t, d); got != notReported {
		t.Errorf("a decommissioned node shows the facts of its host: %+v", got)
	}
}
