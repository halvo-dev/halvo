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

// SPEC-0012 D41, SPEC-0014 D56: the v1.10-only field table equals the
// difference between the current descriptors and the frozen v1.9 baseline
// (the SPEC-0013 freeze), for every message that exists in both.
func TestNewerFieldsMatchTheV19Baseline(t *testing.T) {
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
			if !slices.Contains(fields, n) {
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
		t.Fatalf("newerFields differs from the v1.9 baseline:\n%s", strings.Join(diff, "\n"))
	}
}

var protoEnumValue = regexp.MustCompile(`^\s*[A-Z][A-Z0-9_]*\s*=\s*(\d+)\s*[;\[]`)

// protoEnums returns the value numbers per top-level enum full name of a
// proto file (the same line parser as protoFields).
func protoEnums(t *testing.T, path string) map[protoreflect.FullName][]protoreflect.EnumNumber {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // test fixture path
	if err != nil {
		t.Fatal(err)
	}
	out := map[protoreflect.FullName][]protoreflect.EnumNumber{}
	pkg, enum, depth := "", "", 0
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "package ") {
			pkg = strings.TrimSuffix(strings.TrimPrefix(trim, "package "), ";")
		}
		if m := protoOpen.FindStringSubmatch(line); m != nil {
			if depth == 0 && m[1] == "enum" {
				enum = m[2]
			}
			depth++
			if strings.Contains(line, "}") {
				depth--
			}
			continue
		}
		if strings.HasPrefix(trim, "}") {
			depth--
			if depth == 0 {
				enum = ""
			}
			continue
		}
		if enum != "" && depth == 1 {
			if m := protoEnumValue.FindStringSubmatch(line); m != nil {
				var n int
				_, _ = fmt.Sscan(m[1], &n)
				name := protoreflect.FullName(pkg + "." + enum)
				out[name] = append(out[name], protoreflect.EnumNumber(n)) //nolint:gosec // proto enum numbers fit int32
			}
		}
	}
	return out
}

// SPEC-0014 D56, D58: the v1.10-only enum value table equals the
// difference between the current descriptors and the v1.9 baseline, for
// every top-level enum that exists in both.
func TestNewerEnumValuesMatchTheV19Baseline(t *testing.T) {
	base := protoEnums(t, filepath.Join(repoRoot(t), "tools", "gen", "breaking-spec0013", "halvo", "daemon", "v1", "node_link.proto"))
	if len(base) < 10 {
		t.Fatalf("baseline parse found only %d enums", len(base))
	}
	want := map[protoreflect.FullName][]protoreflect.EnumNumber{}
	for enum, values := range base {
		desc, err := protoregistry.GlobalFiles.FindDescriptorByName(enum)
		if err != nil {
			t.Fatalf("baseline enum %s is gone: %v", enum, err)
		}
		ed, ok := desc.(protoreflect.EnumDescriptor)
		if !ok {
			t.Fatalf("%s is not an enum", enum)
		}
		for i := 0; i < ed.Values().Len(); i++ {
			if n := ed.Values().Get(i).Number(); !slices.Contains(values, n) {
				want[enum] = append(want[enum], n)
			}
		}
	}
	keys := map[protoreflect.FullName]bool{}
	for k := range want {
		keys[k] = true
	}
	for k := range newerEnumValues {
		keys[k] = true
	}
	for enum := range keys {
		if w, g := slices.Sorted(slices.Values(want[enum])), slices.Sorted(slices.Values(newerEnumValues[enum])); !slices.Equal(w, g) {
			t.Errorf("%s: %v (table %v)", enum, w, g)
		}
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

// SPEC-0012 D41, SPEC-0014 D56: a previous-minor (v1.9) node gets every
// message without the v1.10 fields and without ini/xml/toml config files,
// keeps every v1.9 field and command (transfers, UpdateDaemon); the
// current minor gets the message unchanged and every other contract
// nothing.
func TestForContract(t *testing.T) {
	update := &daemonv1.Command{CommandId: "c1", Action: &daemonv1.Command_UpdateDaemon{UpdateDaemon: &daemonv1.UpdateDaemon{RunId: "upd_x", Version: "1.2.0"}}}
	if got, ok := commandFor(update, PreviousContractVersion); !ok || !proto.Equal(got, update) {
		t.Fatal("UpdateDaemon to a v1.9 node refused or changed")
	}
	if got, ok := commandFor(update, ContractVersion); !ok || got != update {
		t.Fatal("UpdateDaemon to a v1.10 node changed")
	}
	for _, cv := range []string{"v1.8", "v1.7", "v1.11", ""} {
		if _, ok := commandFor(update, cv); ok {
			t.Fatalf("command for %q", cv)
		}
	}
	transfer := &daemonv1.Command{Action: &daemonv1.Command_PrepareTransferIn{PrepareTransferIn: &daemonv1.PrepareTransferIn{TransferId: "t"}}}
	if _, ok := commandFor(transfer, PreviousContractVersion); !ok {
		t.Fatal("a transfer command did not reach a v1.9 node")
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
		t.Fatal("CreateServer refused or changed for a v1.9 node")
	}
	got, ok := ForContract(&daemonv1.GetServerResponse{Server: spec}, PreviousContractVersion)
	if !ok {
		t.Fatal("GetServerResponse refused for a v1.9 node")
	}
	gs := got.GetServer()
	if gs.GetServerId() != "srv_x" || len(gs.GetMounts()) != 1 || gs.GetNetwork() == nil {
		t.Fatalf("v1.9 fields lost for a v1.9 node: %v", gs)
	}
	if gs.GetCrashPolicy() != nil || gs.GetIoWeight() != 0 || len(gs.GetFileDenylist()) != 0 {
		t.Fatalf("v1.10 fields reached a v1.9 node: %v", gs)
	}
	if len(gs.GetConfigFiles()) != 1 || gs.GetConfigFiles()[0].GetPath() != "server.properties" {
		t.Fatalf("ini/xml/toml config files reached a v1.9 node: %v", gs.GetConfigFiles())
	}
	if len(spec.GetConfigFiles()) != 3 || spec.GetCrashPolicy() == nil || len(spec.GetFileDenylist()) != 1 {
		t.Fatal("ForContract changed the caller's message")
	}
	if cur, ok := ForContract(&daemonv1.GetServerResponse{Server: spec}, ContractVersion); !ok || len(cur.GetServer().GetConfigFiles()) != 3 {
		t.Fatal("the current minor lost a config file")
	}
	settings := &daemonv1.NodeSettings{Macvlan: &daemonv1.MacvlanPool{Subnet: "10.0.0.0/24"}, PullDisabled: true}
	gotSettings, ok := ForContract(settings, PreviousContractVersion)
	if !ok || gotSettings.GetPullDisabled() || gotSettings.GetMacvlan() == nil {
		t.Fatalf("pull_disabled reached or macvlan missed a v1.9 node: %v %v", ok, gotSettings)
	}
	if !settings.GetPullDisabled() {
		t.Fatal("ForContract changed the caller's settings")
	}
}

// Review F9: a v1.9 node's message keeps none of the nested v1.10 fields
// (node samples 8–9, server network counters 17–18), and a v1.10-only
// ConnectRequest member is refused.
func TestForContractStripsNestedFieldsOnReceive(t *testing.T) {
	msg := &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: &daemonv1.ResourceReport{
		Node:    &daemonv1.NodeResources{CpuUsagePermille: 10, MemoryTotalBytes: 1 << 30, MemoryAvailableBytes: 5},
		Servers: []*daemonv1.ServerResources{{ServerId: "srv_x", NetworkRxBytes: 3, NetworkTxBytes: 4}}}}}
	got, ok := ForContract(msg, PreviousContractVersion)
	if !ok {
		t.Fatal("refused")
	}
	n := got.GetResourceReport().GetNode()
	if n.GetCpuUsagePermille() != 0 || n.GetMemoryTotalBytes() != 0 || n.GetMemoryAvailableBytes() != 5 {
		t.Fatalf("node: %v", n)
	}
	if s := got.GetResourceReport().GetServers()[0]; s.GetNetworkRxBytes() != 0 || s.GetNetworkTxBytes() != 0 || s.GetServerId() != "srv_x" {
		t.Fatalf("server: %v", s)
	}
	if _, ok := ForContract(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ServerRuntime{ServerRuntime: &daemonv1.ServerRuntimeReport{ServerId: "srv_x"}}}, PreviousContractVersion); ok {
		t.Fatal("a v1.10 runtime report accepted from a v1.9 node")
	}
}
