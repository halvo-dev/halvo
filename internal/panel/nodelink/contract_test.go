package nodelink

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

var (
	protoOpen  = regexp.MustCompile(`^\s*(message|enum|oneof|service)\s+(\w+)\s*\{`)
	protoField = regexp.MustCompile(`^\s*(?:repeated\s+|optional\s+)?(?:map\s*<[^>]+>|[\w.]+)\s+\w+\s*=\s*(\d+)\s*[;\[]`)
)

// protoFields returns the field numbers per message full name of a proto
// file (a line parser for the repository's own formatting: one
// declaration per line, no nested braces on one line).
func protoFields(t *testing.T, path string) map[protoreflect.FullName][]protoreflect.FieldNumber {
	t.Helper()
	f, err := os.Open(path) //nolint:gosec // test fixture path
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	type frame struct{ kind, name string }
	var stack []frame
	pkg := ""
	out := map[protoreflect.FullName][]protoreflect.FieldNumber{}
	name := func() protoreflect.FullName {
		var parts []string
		for _, fr := range stack {
			if fr.kind == "message" {
				parts = append(parts, fr.name)
			}
		}
		return protoreflect.FullName(pkg + "." + strings.Join(parts, "."))
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "package ") {
			pkg = strings.TrimSuffix(strings.TrimPrefix(trim, "package "), ";")
			continue
		}
		if m := protoOpen.FindStringSubmatch(line); m != nil {
			stack = append(stack, frame{m[1], m[2]})
			if strings.Contains(line, "}") {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		if strings.HasPrefix(trim, "}") {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		if len(stack) == 0 || stack[len(stack)-1].kind == "enum" || stack[len(stack)-1].kind == "service" {
			continue
		}
		if m := protoField.FindStringSubmatch(line); m != nil {
			var n int
			_, _ = fmt.Sscan(m[1], &n)
			out[name()] = append(out[name()], protoreflect.FieldNumber(n)) //nolint:gosec // proto field numbers fit int32
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..")
}

// The v1.9 freeze plus this inventory reconstructs the fields of the v1.10
// messages that existed in v1.9. Only TASK-0508 additions may be stripped
// when the current panel sends those messages to a v1.10 node.
var v110Fields = map[protoreflect.FullName][]protoreflect.FieldNumber{
	"halvo.daemon.v1.BackupOutcome":   {9, 10},
	"halvo.daemon.v1.Command":         {45, 46, 47},
	"halvo.daemon.v1.CommandResult":   {19},
	"halvo.daemon.v1.ConnectRequest":  {25, 26},
	"halvo.daemon.v1.HelloRequest":    {15},
	"halvo.daemon.v1.NodeCheck":       {3, 4},
	"halvo.daemon.v1.NodeResources":   {8, 9},
	"halvo.daemon.v1.NodeSettings":    {15, 16},
	"halvo.daemon.v1.ServerResources": {17, 18},
	"halvo.daemon.v1.ServerSpec":      {27, 28, 29},
}

func TestNewerFieldsMatchTheV110Baseline(t *testing.T) {
	base := protoFields(t, filepath.Join(repoRoot(t), "tools", "gen", "breaking-spec0013", "halvo", "daemon", "v1", "node_link.proto"))
	if len(base) < 50 {
		t.Fatalf("baseline parse found only %d messages", len(base))
	}
	cur := protoFields(t, filepath.Join(repoRoot(t), "contracts", "proto", "halvo", "daemon", "v1", "node_link.proto"))
	want := map[protoreflect.FullName][]protoreflect.FieldNumber{}
	for msg, fields := range base {
		desc, err := protoregistry.GlobalFiles.FindDescriptorByName(msg)
		if err != nil {
			t.Fatalf("baseline message %s is gone: %v", msg, err)
		}
		md, ok := desc.(protoreflect.MessageDescriptor)
		if !ok {
			t.Fatalf("%s is not a message", msg)
		}
		if got := len(cur[msg]); got != md.Fields().Len() {
			t.Fatalf("parser found %d fields of %s, the descriptor %d", got, msg, md.Fields().Len())
		}
		for i := 0; i < md.Fields().Len(); i++ {
			n := md.Fields().Get(i).Number()
			if !slices.Contains(fields, n) && !slices.Contains(v110Fields[msg], n) {
				want[msg] = append(want[msg], n)
			}
		}
	}
	var diff []string
	for msg := range mergeKeys(want, newerFields) {
		w, g := slices.Sorted(slices.Values(want[msg])), slices.Sorted(slices.Values(newerFields[msg]))
		if !slices.Equal(w, g) {
			diff = append(diff, fmt.Sprintf("%q: %v (table %v)", msg, w, g))
		}
	}
	sort.Strings(diff)
	if len(diff) > 0 {
		t.Fatalf("newerFields differs from the v1.10 baseline:\n%s", strings.Join(diff, "\n"))
	}
}

func mergeKeys[V any](a, b map[protoreflect.FullName]V) map[protoreflect.FullName]bool {
	out := map[protoreflect.FullName]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

func TestTASK0508V110ContainerSettings(t *testing.T) {
	const old = "v1.10"
	legacySpec := &daemonv1.GetServerResponse{
		Server: &daemonv1.ServerSpec{
			ServerId:    "srv_x",
			Limits:      &daemonv1.ServerLimits{Pids: 512, MemoryBytes: 512 << 20},
			CrashPolicy: &daemonv1.CrashPolicy{Enabled: true},
		},
		NodeSettings: &daemonv1.NodeSettings{PullDisabled: true},
	}
	defaults := proto.CloneOf(legacySpec)
	defaults.Server.Limits.Pids = 0
	defaults.Server.TmpfsSizeMib = proto.Uint32(100)
	defaults.Server.TmpfsExec = proto.Bool(false)
	defaults.NodeSettings.TmpfsSizeMib = 100
	defaults.NodeSettings.Pids = 512
	defaults.NodeSettings.ConsoleLinesPerSecond = 2000
	defaults.NodeSettings.ConsoleBacklogLines = 500
	if got, ok := ForContract(defaults, old); !ok || !proto.Equal(got, legacySpec) {
		t.Fatalf("v1.10 wire defaults = %v, accepted = %v, want %v", got, ok, legacySpec)
	}
	if defaults.GetServer().GetLimits().GetPids() != 0 || defaults.GetServer().TmpfsExec == nil {
		t.Fatal("wire conversion modified the caller's spec")
	}
	for _, tc := range []struct {
		name string
		set  func(*daemonv1.GetServerResponse)
	}{
		{"swap", func(r *daemonv1.GetServerResponse) { r.Server.Limits.SwapMib = -1 }},
		{"server pids", func(r *daemonv1.GetServerResponse) { r.Server.Limits.Pids = 256 }},
		{"labels", func(r *daemonv1.GetServerResponse) { r.Server.DockerLabels = map[string]string{"app": "game"} }},
		{"server tmpfs size", func(r *daemonv1.GetServerResponse) { r.Server.TmpfsSizeMib = proto.Uint32(200) }},
		{"server tmpfs exec", func(r *daemonv1.GetServerResponse) { r.Server.TmpfsExec = proto.Bool(true) }},
		{"node tmpfs size", func(r *daemonv1.GetServerResponse) { r.NodeSettings.TmpfsSizeMib = 200 }},
		{"node tmpfs exec", func(r *daemonv1.GetServerResponse) { r.NodeSettings.TmpfsExec = true }},
		{"node pids", func(r *daemonv1.GetServerResponse) { r.NodeSettings.Pids = 1024 }},
		{"DNS", func(r *daemonv1.GetServerResponse) { r.NodeSettings.DnsServers = []string{"1.1.1.1"} }},
		{"MTU", func(r *daemonv1.GetServerResponse) { r.NodeSettings.BridgeMtu = 1400 }},
		{"chown", func(r *daemonv1.GetServerResponse) { r.NodeSettings.ChownOnStart = true }},
		{"throttle", func(r *daemonv1.GetServerResponse) { r.NodeSettings.ConsoleLinesPerSecond = 1000 }},
		{"backlog", func(r *daemonv1.GetServerResponse) { r.NodeSettings.ConsoleBacklogLines = 1000 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configured := proto.CloneOf(defaults)
			tc.set(configured)
			if got, ok := ForContract(configured, old); ok || got != nil {
				t.Fatalf("v1.10 accepted non-default settings: %v", got)
			}
			if got, ok := ForContract(configured, "v1.11"); !ok || got != configured {
				t.Fatalf("v1.11 lost the settings: %v", got)
			}
		})
	}

	update := &daemonv1.Command{Action: &daemonv1.Command_UpdateResources{UpdateResources: &daemonv1.UpdateResources{
		Limits: &daemonv1.ServerLimits{MemoryBytes: 512 << 20},
	}}}
	got, ok := commandFor(update, old)
	if !ok || got.GetUpdateResources().GetLimits().GetPids() != 512 {
		t.Fatalf("legacy resource update = %v, accepted = %v", got, ok)
	}
	update.GetUpdateResources().Limits.Pids = 1024
	if got, ok := commandFor(update, old); ok || got != nil {
		t.Fatalf("v1.10 accepted non-default PID limit in update: %v", got)
	}
}

// A v1.10 node retains its commands, settings and supported config parsers.
func TestForContract(t *testing.T) {
	update := &daemonv1.Command{CommandId: "c1", Action: &daemonv1.Command_UpdateDaemon{UpdateDaemon: &daemonv1.UpdateDaemon{RunId: "upd_x", Version: "1.2.0"}}}
	if got, ok := commandFor(update, PreviousContractVersion); !ok || !proto.Equal(got, update) {
		t.Fatal("UpdateDaemon to a v1.10 node refused or changed")
	}
	if got, ok := commandFor(update, ContractVersion); !ok || got != update {
		t.Fatal("UpdateDaemon to a v1.11 node changed")
	}
	for _, cv := range []string{"v1.9", "v1.8", "v1.12", ""} {
		if _, ok := commandFor(update, cv); ok {
			t.Fatalf("command for %q", cv)
		}
	}
	transfer := &daemonv1.Command{Action: &daemonv1.Command_PrepareTransferIn{PrepareTransferIn: &daemonv1.PrepareTransferIn{TransferId: "t"}}}
	if _, ok := commandFor(transfer, PreviousContractVersion); !ok {
		t.Fatal("a transfer command did not reach a v1.10 node")
	}
	ini := &daemonv1.ConfigFile{Path: "server.ini", Parser: daemonv1.ConfigParser_CONFIG_PARSER_INI}
	props := &daemonv1.ConfigFile{Path: "server.properties", Parser: daemonv1.ConfigParser_CONFIG_PARSER_PROPERTIES}
	toml := &daemonv1.ConfigFile{Path: "a.toml", Parser: daemonv1.ConfigParser_CONFIG_PARSER_TOML}
	spec := &daemonv1.ServerSpec{
		ServerId:     "srv_x",
		Mounts:       []*daemonv1.Mount{{MountId: "mnt_x", SourcePath: "/srv/a", TargetPath: "/mnt/a"}},
		Network:      &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_BRIDGE},
		CrashPolicy:  &daemonv1.CrashPolicy{Enabled: true, CleanExitIsCrash: true},
		IoWeight:     500,
		FileDenylist: []string{"*.jar"},
		ConfigFiles:  []*daemonv1.ConfigFile{ini, props, toml},
	}
	create := &daemonv1.Command{CommandId: "c2", Action: &daemonv1.Command_CreateServer{CreateServer: &daemonv1.CreateServer{ServerId: "srv_x"}}}
	if got, ok := commandFor(create, PreviousContractVersion); !ok || !proto.Equal(got, create) {
		t.Fatal("CreateServer refused or changed for a v1.10 node")
	}
	got, ok := ForContract(&daemonv1.GetServerResponse{Server: spec}, PreviousContractVersion)
	if !ok {
		t.Fatal("GetServerResponse refused for a v1.10 node")
	}
	if !proto.Equal(got.GetServer(), spec) {
		t.Fatalf("known fields were changed for a v1.10 node: %v", got.GetServer())
	}
	if len(spec.GetConfigFiles()) != 3 || spec.GetCrashPolicy() == nil || len(spec.GetFileDenylist()) != 1 {
		t.Fatal("ForContract changed the caller's message")
	}
	if cur, ok := ForContract(&daemonv1.GetServerResponse{Server: spec}, ContractVersion); !ok || len(cur.GetServer().GetConfigFiles()) != 3 {
		t.Fatal("the current minor lost a config file")
	}
	settings := &daemonv1.NodeSettings{Macvlan: &daemonv1.MacvlanPool{Subnet: "10.0.0.0/24"}, PullDisabled: true}
	gotSettings, ok := ForContract(settings, PreviousContractVersion)
	if !ok || !proto.Equal(gotSettings, settings) {
		t.Fatalf("known node settings were changed for a v1.10 node: %v %v", ok, gotSettings)
	}
}

func TestForContractKeepsV110Reports(t *testing.T) {
	sample := &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: &daemonv1.ResourceReport{
		Node:    &daemonv1.NodeResources{CpuUsagePermille: 10, MemoryTotalBytes: 1 << 30, MemoryAvailableBytes: 5},
		Servers: []*daemonv1.ServerResources{{ServerId: "srv_x", NetworkRxBytes: 3, NetworkTxBytes: 4}}}}}
	runtime := &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ServerRuntime{ServerRuntime: &daemonv1.ServerRuntimeReport{ServerId: "srv_x"}}}
	for _, msg := range []*daemonv1.ConnectRequest{sample, runtime} {
		if got, ok := ForContract(msg, PreviousContractVersion); !ok || !proto.Equal(got, msg) {
			t.Fatalf("v1.10 report changed or refused: %v", got)
		}
	}
}
