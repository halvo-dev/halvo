package nodelink

import (
	"bufio"
	"fmt"
	"maps"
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
	"github.com/halvo/halvo/internal/panel/infra"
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
	// The runtime reports themselves first appeared in v1.10.
	base["halvo.daemon.v1.NodeRuntimeReport"] = []protoreflect.FieldNumber{1, 2, 3, 4, 5, 6, 7, 8}
	base["halvo.daemon.v1.ServerRuntimeReport"] = []protoreflect.FieldNumber{1, 2, 3, 4, 5, 6, 7, 8}
	// So did CrashPolicy, with its first two fields.
	base["halvo.daemon.v1.CrashPolicy"] = []protoreflect.FieldNumber{1, 2}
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

// The refusal of a spec names the setting and the version that brought it, not
// the container settings of v1.11 for everything.
//
// Task: TASK-0564 AC-03
func TestSettingsUnavailableNamesTheReason(t *testing.T) {
	spec := func(mut func(*daemonv1.ServerSpec)) *daemonv1.GetServerResponse {
		s := &daemonv1.ServerSpec{Install: &daemonv1.InstallSpec{}, Limits: &daemonv1.ServerLimits{}, Stop: &daemonv1.StopMethod{}}
		mut(s)
		return &daemonv1.GetServerResponse{Server: s}
	}
	shell := func(s *daemonv1.ServerSpec) { s.StartupMode = daemonv1.StartupMode_STARTUP_MODE_SHELL }
	size := func(s *daemonv1.ServerSpec) { s.TmpfsSizeMib = new(uint32(200)) }
	for _, c := range []struct {
		name, contract, setting, version string
		mut                              func(*daemonv1.ServerSpec)
	}{
		{"shell mode", "v1.12", "shell mode", "v1.13", shell},
		{"writable installer", "v1.12", "writable installer", "v1.13", func(s *daemonv1.ServerSpec) { s.Install.Rootfs = daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE }},
		{"another v1.13 setting", "v1.12", "Some of its settings", "v1.13", func(s *daemonv1.ServerSpec) {
			s.Network = &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_HOST}
		}},
		{"container settings", "v1.10", "container settings", "v1.11", size},
		{"both", "v1.10", "shell mode", "v1.13", func(s *daemonv1.ServerSpec) { shell(s); size(s) }},
	} {
		msg := spec(c.mut)
		before := proto.CloneOf(msg)
		if _, ok := ForContract(msg, c.contract); ok {
			t.Errorf("%s: a %s node gets the spec", c.name, c.contract)
		}
		err := settingsUnavailable(msg, c.contract)
		if err == nil || !strings.Contains(err.Error(), c.setting) || !strings.Contains(err.Error(), c.version+" or later") {
			t.Errorf("%s on %s: %v, want %q and %s", c.name, c.contract, err, c.setting, c.version)
		}
		if !proto.Equal(msg, before) {
			t.Errorf("%s: the message was changed", c.name)
		}
	}
}

// A v1.10 node retains its commands, settings and supported config parsers.
func TestForContract(t *testing.T) {
	update := &daemonv1.Command{CommandId: "c1", Action: &daemonv1.Command_UpdateDaemon{UpdateDaemon: &daemonv1.UpdateDaemon{RunId: "upd_x", Version: "1.2.0"}}}
	if got, ok := commandFor(update, PreviousContractVersion); !ok || !proto.Equal(got, update) {
		t.Fatal("UpdateDaemon to a v1.10 node refused or changed")
	}
	for _, cv := range []string{ContractVersion, infra.UploadSFTPContractVersion} {
		if got, ok := commandFor(update, cv); !ok || got != update {
			t.Fatalf("UpdateDaemon to a %s node changed", cv)
		}
	}
	for _, cv := range []string{"v1.9", "v1.8", "v1.13", "v2.0", ""} {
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

func TestReviewR4V110NodeSettings(t *testing.T) {
	const old = "v1.10"
	want := &daemonv1.NodeSettings{
		SettingsRevision: 7, PullDisabled: true, SftpReadOnly: true,
		ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}},
		ContainerAccess: []*daemonv1.ContainerAccess{{Address: "192.0.2.1", Port: 3306}},
	}
	settings := proto.CloneOf(want)
	settings.DnsServers = []string{"192.0.2.53"}
	settings.TmpfsSizeMib, settings.TmpfsExec, settings.Pids = 200, true, 1024
	settings.BridgeMtu, settings.ChownOnStart = 1400, true
	settings.ConsoleLinesPerSecond, settings.ConsoleBacklogLines = 1000, 1000
	original := proto.CloneOf(settings)
	spec := &daemonv1.ServerSpec{ServerId: "srv_x", Limits: &daemonv1.ServerLimits{MemoryBytes: 512 << 20}}
	resp, ok := ForContract(&daemonv1.GetServerResponse{Server: spec, NodeSettings: settings}, old)
	if !ok || !proto.Equal(resp.GetNodeSettings(), want) || resp.GetServer().GetLimits().GetPids() != 512 {
		t.Errorf("GetServer = %v, accepted = %v", resp, ok)
	}
	apply, ok := commandFor(&daemonv1.Command{Action: &daemonv1.Command_ApplyNodeSettings{
		ApplyNodeSettings: &daemonv1.ApplyNodeSettings{NodeSettings: settings}}}, old)
	if !ok || !proto.Equal(apply.GetApplyNodeSettings().GetNodeSettings(), want) {
		t.Errorf("ApplyNodeSettings = %v, accepted = %v", apply, ok)
	}
	update, ok := commandFor(&daemonv1.Command{Action: &daemonv1.Command_UpdateResources{
		UpdateResources: &daemonv1.UpdateResources{NodeSettings: settings, Limits: spec.Limits}}}, old)
	if !ok || !proto.Equal(update.GetUpdateResources().GetNodeSettings(), want) || update.GetUpdateResources().GetLimits().GetPids() != 512 {
		t.Errorf("UpdateResources = %v, accepted = %v", update, ok)
	}
	if !proto.Equal(settings, original) || spec.Limits.Pids != 0 {
		t.Fatal("wire conversion modified the desired settings")
	}
}

func TestTASK0508UnsupportedSettingsFollowConnection(t *testing.T) {
	r := NewMemRegistry()
	const node = "node"
	old := r.Attach(node, 1)
	r.SetUnsupportedNodeSettings(old, 2, []string{"pids"})
	check := func(epoch, session int64, want []string) {
		t.Helper()
		got, known := r.UnsupportedNodeSettings(node, epoch, session)
		if known != (want != nil) || !slices.Equal(got, want) {
			t.Fatalf("epoch %d session %d: got %v, known %t, want %#v", epoch, session, got, known, want)
		}
	}
	check(1, 2, []string{"pids"})
	check(1, 3, nil)
	check(2, 2, nil)
	current := r.Attach(node, 1)
	check(1, 2, nil)
	r.SetUnsupportedNodeSettings(current, 2, nil)
	r.SetUnsupportedNodeSettings(old, 2, []string{"pids"})
	r.Detach(old)
	check(1, 2, []string{})
	r.Detach(current)
	check(1, 2, nil)
}

func TestTASK0509NodeSettingsVersionCutoff(t *testing.T) {
	settings := &daemonv1.NodeSettings{
		SettingsRevision:                      7,
		SftpReadOnly:                          true,
		ConsoleBacklogLines:                   500,
		UploadLimitMib:                        proto.Uint32(64),
		SftpMaxSessionsPerUserServer:          proto.Uint32(32),
		SftpMaxAuthenticatingConnectionsPerIp: proto.Uint32(16),
		SftpKeyOnly:                           proto.Bool(true),
	}
	callback := &daemonv1.Command{Action: &daemonv1.Command_ApplyNodeSettings{
		ApplyNodeSettings: &daemonv1.ApplyNodeSettings{NodeSettings: settings},
	}}
	original := proto.CloneOf(callback)
	for _, version := range []string{"v1.10", "v1.11"} {
		t.Run(version, func(t *testing.T) {
			got, ok := ForContract(callback, version)
			if !ok {
				t.Fatal("legacy settings command was refused")
			}
			wire := got.GetApplyNodeSettings().GetNodeSettings()
			if wire.UploadLimitMib != nil || wire.SftpMaxSessionsPerUserServer != nil ||
				wire.SftpMaxAuthenticatingConnectionsPerIp != nil || wire.SftpKeyOnly != nil {
				t.Fatal("v1.12 settings reached an older node")
			}
			if !wire.GetSftpReadOnly() || wire.GetSettingsRevision() != 7 ||
				(version == "v1.11" && wire.GetConsoleBacklogLines() != 500) {
				t.Fatal("settings supported by the node were dropped")
			}
		})
	}
	if !proto.Equal(callback, original) {
		t.Fatal("ForContract changed the input")
	}
	if got, ok := ForContract(callback, "v1.12"); !ok || !proto.Equal(got, original) || !SupportedContract("v1.12") {
		t.Fatal("v1.12 did not receive the complete settings command")
	}
}

func TestTASK0509UnsupportedNodeSettingsReport(t *testing.T) {
	all := []string{
		"tmpfs_size_mib", "tmpfs_exec", "pids", "dns_servers", "bridge_mtu", "chown_on_start",
		"console_lines_per_second", "console_backlog_lines", "upload_limit_mib",
		"sftp_max_sessions_per_user_server", "sftp_max_authenticating_connections_per_ip", "sftp_key_only",
	}
	for _, names := range [][]string{{"sftp_key_only"}, all} {
		if err := infra.ValidateNodeRuntime(&daemonv1.NodeRuntimeReport{UnsupportedNodeSettings: names}); err != nil {
			t.Errorf("valid fields %v were refused: %v", names, err)
		}
	}
	for _, names := range [][]string{append(slices.Clone(all), "sftp_key_only"), {"unknown_setting"}, {"sftp_key_only", "sftp_key_only"}} {
		if err := infra.ValidateNodeRuntime(&daemonv1.NodeRuntimeReport{UnsupportedNodeSettings: names}); err == nil {
			t.Errorf("invalid fields %v were accepted", names)
		}
	}
}

// Task: TASK-0510 AC-01 AC-03 (SPEC-0002 D72)
func TestTASK0510V113FieldsNeverReachOlderNodes(t *testing.T) {
	base := func() *daemonv1.ServerSpec {
		return &daemonv1.ServerSpec{
			ServerId:    "srv_x",
			StartupArgv: []string{"java", "-jar", "server.jar"},
			Stop:        &daemonv1.StopMethod{Method: &daemonv1.StopMethod_Signal{Signal: daemonv1.StopSignal_STOP_SIGNAL_SIGTERM}},
			Features:    []daemonv1.EggFeature{daemonv1.EggFeature_EGG_FEATURE_EULA},
			Install:     &daemonv1.InstallSpec{Image: "ghcr.io/ptero-eggs/installers:debian", Script: "true"},
			ConfigFiles: []*daemonv1.ConfigFile{{Path: "server.properties", Parser: daemonv1.ConfigParser_CONFIG_PARSER_PROPERTIES,
				Edits: []*daemonv1.ConfigEdit{{Key: "server-port", Value: "{{server.primary_port}}"}}}},
		}
	}
	refused := map[string]func(*daemonv1.ServerSpec){
		"shell mode":   func(s *daemonv1.ServerSpec) { s.StartupMode = daemonv1.StartupMode_STARTUP_MODE_SHELL },
		"unknown mode": func(s *daemonv1.ServerSpec) { s.StartupMode = daemonv1.StartupMode(7) },
		"writable":     func(s *daemonv1.ServerSpec) { s.Install.Rootfs = daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE },
		"native stop": func(s *daemonv1.ServerSpec) {
			s.Stop.Method = &daemonv1.StopMethod_Native{Native: &daemonv1.NativeStop{}}
		},
		"SIGKILL": func(s *daemonv1.ServerSpec) {
			s.Stop.Method = &daemonv1.StopMethod_Signal{Signal: daemonv1.StopSignal_STOP_SIGNAL_SIGKILL}
		},
		"SIGABRT": func(s *daemonv1.ServerSpec) {
			s.Stop.Method = &daemonv1.StopMethod_Signal{Signal: daemonv1.StopSignal_STOP_SIGNAL_SIGABRT}
		},
		"hytale feature": func(s *daemonv1.ServerSpec) {
			s.Features = append(s.Features, daemonv1.EggFeature_EGG_FEATURE_HYTALE_OAUTH)
		},
		"regex edit":    func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].Edits[0].WhenCurrentMatches = proto.String("^25565$") },
		"path template": func(s *daemonv1.ServerSpec) { s.ConfigFiles[0].PathTemplate = true },
	}
	for _, version := range SupportedContractVersions {
		for name, change := range refused {
			t.Run(version+"/"+name, func(t *testing.T) {
				spec := base()
				change(spec)
				msg := &daemonv1.GetServerResponse{Server: spec}
				original := proto.CloneOf(msg)
				if got, ok := ForContract(msg, version); ok {
					t.Fatalf("a v1.13 meaning reached a %s node: %v", version, got)
				}
				if !proto.Equal(msg, original) {
					t.Fatal("ForContract changed the input")
				}
			})
		}
		t.Run(version+"/legacy values", func(t *testing.T) {
			spec := base()
			spec.StartupMode = daemonv1.StartupMode_STARTUP_MODE_ARGV
			spec.Install.Rootfs = daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY
			msg := &daemonv1.GetServerResponse{Server: spec}
			original := proto.CloneOf(msg)
			got, ok := ForContract(msg, version)
			if !ok {
				t.Fatal("legacy-valued v1.13 fields were refused")
			}
			if got.GetServer().StartupMode != daemonv1.StartupMode_STARTUP_MODE_UNSPECIFIED || got.GetServer().GetInstall().Rootfs != daemonv1.InstallRootfs_INSTALL_ROOTFS_UNSPECIFIED {
				t.Fatal("a v1.13 field reached an older node")
			}
			want := base()
			if !proto.Equal(got.GetServer(), want) {
				t.Fatalf("supported fields changed: %v", got.GetServer())
			}
			if !proto.Equal(msg, original) {
				t.Fatal("ForContract changed the input")
			}
		})
		t.Run(version+"/no v1.13 field", func(t *testing.T) {
			msg := &daemonv1.GetServerResponse{Server: base()}
			got, ok := ForContract(msg, version)
			if !ok || !proto.Equal(got, msg) {
				t.Fatalf("a spec without v1.13 fields changed: %v %v", ok, got)
			}
		})
	}
	hello := &daemonv1.HelloRequest{System: &daemonv1.SystemInfo{Os: "linux", InstallerScratch: &daemonv1.InstallerScratch{
		Mode: daemonv1.InstallerScratchMode_INSTALLER_SCRATCH_MODE_KERNEL, LimitBytes: 4 << 30}}}
	if _, ok := ForContract(hello, ContractVersion); ok {
		t.Error("an older contract accepted installer_scratch")
	}
	if SupportedContract("v1.13") {
		t.Fatal("v1.13 is negotiated before its implementation")
	}
}

// Task: TASK-0511 AC-01 AC-03 (DeleteServerFiles, TASK-0622)
func TestTASK0511DeleteServerFilesNeverReachesOlderNodes(t *testing.T) {
	command := &daemonv1.Command{CommandId: "cmd_x", Action: &daemonv1.Command_DeleteServerFiles{
		DeleteServerFiles: &daemonv1.DeleteServerFiles{ServerId: "srv_x", Paths: []string{"logs/latest.log", "cache"}}}}
	result := &daemonv1.CommandResult{CommandId: "cmd_x", DeleteServerFiles: &daemonv1.DeleteServerFilesOutcome{
		Results: []*daemonv1.DeletedServerPath{{DeletedEntries: 1}, {ErrorCode: "file_denied", Partial: true, KeptEntries: 2}}}}
	for _, version := range SupportedContractVersions {
		if got, ok := commandFor(command, version); ok || got != nil {
			t.Errorf("a %s node received DeleteServerFiles: %v", version, got)
		}
		if got, ok := ForContract(result, version); ok || got != nil {
			t.Errorf("a %s peer received the result: %v", version, got)
		}
	}
}

// Task: TASK-0511 AC-01 AC-03 (SPEC-0011 D52, SPEC-0006 D124 and D125)
func TestTASK0511V113MessagesNeverReachOlderNodes(t *testing.T) {
	command := func(action any) *daemonv1.Command {
		c := &daemonv1.Command{CommandId: "cmd_x"}
		switch a := action.(type) {
		case *daemonv1.ReleaseSharedServer:
			c.Action = &daemonv1.Command_ReleaseSharedServer{ReleaseSharedServer: a}
		case *daemonv1.AdoptSharedServer:
			c.Action = &daemonv1.Command_AdoptSharedServer{AdoptSharedServer: a}
		case *daemonv1.UnreleaseSharedServer:
			c.Action = &daemonv1.Command_UnreleaseSharedServer{UnreleaseSharedServer: a}
		}
		return c
	}
	for name, msg := range map[string]proto.Message{
		"release":                 command(&daemonv1.ReleaseSharedServer{TransferId: "trf_x", Attempt: 1}),
		"adopt":                   command(&daemonv1.AdoptSharedServer{TransferId: "trf_x", Attempt: 1}),
		"unrelease":               command(&daemonv1.UnreleaseSharedServer{TransferId: "trf_x", Attempt: 1}),
		"release outcome":         &daemonv1.CommandResult{ReleaseSharedServer: &daemonv1.ReleaseSharedServerOutcome{Attempt: 1}},
		"adopt outcome":           &daemonv1.CommandResult{AdoptSharedServer: &daemonv1.AdoptSharedServerOutcome{Attempt: 1}},
		"unrelease outcome":       &daemonv1.CommandResult{UnreleaseSharedServer: &daemonv1.UnreleaseSharedServerOutcome{Attempt: 1}},
		"pool project ID":         &daemonv1.GetServerResponse{Server: &daemonv1.ServerSpec{ServerId: "srv_x", PoolProjectId: 7}},
		"storage pool report":     &daemonv1.HelloRequest{StoragePool: &daemonv1.StoragePoolReport{PoolId: "p"}},
		"supports backup exports": &daemonv1.HelloRequest{SupportsBackupExports: true},
	} {
		original := proto.Clone(msg)
		for _, version := range SupportedContractVersions {
			if got, ok := ForContract(msg, version); ok || got != nil {
				t.Errorf("%s passed the %s filter: %v", name, version, got)
			}
			if c, isCommand := msg.(*daemonv1.Command); isCommand {
				if got, ok := commandFor(c, version); ok || got != nil {
					t.Errorf("a %s node received %s: %v", version, name, got)
				}
			}
		}
		if !proto.Equal(msg, original) {
			t.Errorf("ForContract changed %s", name)
		}
	}
}

// A new node setting never refuses the snapshot that carries it, and a
// resumable download falls back to the stream. The tree_id of a daemon rolled
// back from v1.13 never costs the result that carries it, and its export
// events keep their place in the sequence. All of them are stripped, with any
// value, and everything else stays.
//
// Task: TASK-0511 AC-01 AC-03 (SPEC-0014 D78, SPEC-0006 D124 and D125)
func TestTASK0511V113SettingsAreStrippedForOlderNodes(t *testing.T) {
	legacy := &daemonv1.NodeSettings{SettingsRevision: 7, SftpReadOnly: true}
	settings := proto.CloneOf(legacy)
	settings.PullPrivateAllowlist = []*daemonv1.PullAllowEntry{{Host: "git.example.com", Ports: []uint32{443}}}
	settings.PullPlainHttp = daemonv1.PullPlainHttp_PULL_PLAIN_HTTP_ALL
	settings.PullMaxRedirects = proto.Uint32(0)
	settings.BackupExportMaxBytes = proto.Uint64(0)
	settings.BackupArchiveDigest = daemonv1.BackupArchiveDigest_BACKUP_ARCHIVE_DIGEST_AFTER_BACKUP
	apply := func(s *daemonv1.NodeSettings) proto.Message {
		return &daemonv1.Command{CommandId: "cmd_x", Action: &daemonv1.Command_ApplyNodeSettings{ApplyNodeSettings: &daemonv1.ApplyNodeSettings{NodeSettings: s}}}
	}
	prepare := func(resumable bool) proto.Message {
		return &daemonv1.Command{CommandId: "cmd_x", Action: &daemonv1.Command_PrepareBackupDownload{
			PrepareBackupDownload: &daemonv1.PrepareBackupDownload{DownloadId: "bdl_x", TokenJti: "jti", ResumableExport: resumable}}}
	}
	backup := func(tree string) proto.Message {
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: &daemonv1.CommandResult{
			CommandId: "cmd_x", Backup: &daemonv1.BackupOutcome{SnapshotId: "ab", Files: 2, TreeId: tree}}}}
	}
	listing := func(tree string) proto.Message {
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: &daemonv1.CommandResult{
			CommandId: "cmd_x", Snapshots: &daemonv1.SnapshotList{Snapshots: []*daemonv1.SnapshotInfo{{Id: "a", TreeId: tree}, {Id: "b", TotalBytes: 3, TreeId: tree}}}}}}
	}
	for name, c := range map[string]struct{ sent, want proto.Message }{
		"backup tree":     {backup("ab"), backup("")},
		"snapshot trees":  {listing("ab"), listing("")},
		"hello response":  {&daemonv1.HelloResponse{NodeSettings: settings}, &daemonv1.HelloResponse{NodeSettings: legacy}},
		"apply settings":  {apply(settings), apply(legacy)},
		"backup download": {prepare(true), prepare(false)},
		"export progress": {&daemonv1.OperationEvent{Seq: 4, Epoch: 2, Event: &daemonv1.OperationEvent_ExportProgress{
			ExportProgress: &daemonv1.BackupExportProgress{DownloadId: "bdl_x"}}}, &daemonv1.OperationEvent{Seq: 4, Epoch: 2}},
		"export ready": {&daemonv1.OperationEvent{Seq: 5, Epoch: 2, Event: &daemonv1.OperationEvent_ExportReady{
			ExportReady: &daemonv1.BackupExportReady{DownloadId: "bdl_x"}}}, &daemonv1.OperationEvent{Seq: 5, Epoch: 2}},
	} {
		original := proto.Clone(c.sent)
		for _, version := range SupportedContractVersions {
			got, ok := ForContract(c.sent, version)
			if !ok || !proto.Equal(got, c.want) {
				t.Errorf("%s for %s = %v, %v; want %v", name, version, got, ok, c.want)
			}
		}
		if !proto.Equal(c.sent, original) {
			t.Errorf("ForContract changed %s", name)
		}
	}
}

// beta1NewerFields are what v1.11 and v1.12, both known to v1.0.0-beta.1, add
// to the v1.10 baseline; every other field of newerFields is reserved for
// v1.13.
var beta1NewerFields = map[protoreflect.FullName][]protoreflect.FieldNumber{
	"halvo.daemon.v1.ServerLimits":      {7},
	"halvo.daemon.v1.ServerSpec":        {30, 31, 32},
	"halvo.daemon.v1.NodeSettings":      {17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28},
	"halvo.daemon.v1.NodeRuntimeReport": {9},
}

// v113Shapes lists the v1.13 fields from the descriptor and the version
// table, not from the gate under test.
func v113Shapes() map[protoreflect.FullName]bool {
	out := map[protoreflect.FullName]bool{}
	for message, numbers := range newerFields {
		fields := daemonv1.File_halvo_daemon_v1_node_link_proto.Messages().ByName(message.Name()).Fields()
		for _, n := range numbers {
			if !slices.Contains(beta1NewerFields[message], n) {
				out[fields.ByNumber(n).FullName()] = true
			}
		}
	}
	for _, gate := range []map[protoreflect.FullName][]protoreflect.EnumNumber{v113Values, v113ClearedValues} {
		for enum, numbers := range gate {
			values := daemonv1.File_halvo_daemon_v1_node_link_proto.Enums().ByName(enum.Name()).Values()
			for _, n := range numbers {
				out[values.ByNumber(n).FullName()] = true
			}
		}
	}
	return out
}

// Every v1.13 field is in exactly one gate, and the gates hold nothing else.
// With TestNewerFieldsMatchTheV110Baseline this covers every new field.
//
// Task: TASK-0511 AC-01
func TestTASK0511GateIsComplete(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	shapes := v113Shapes()
	for name := range shapes {
		message := file.Messages().ByName(name.Parent().Name())
		if message == nil {
			continue // an enum value, listed from the gates themselves
		}
		fd := message.Fields().ByName(name.Name())
		_, refused := v113Fields[name.Parent()][fd.Number()]
		if dropped := slices.Contains(v113Dropped[name.Parent()], fd.Number()); refused == dropped {
			t.Errorf("%s: refused %v, dropped %v; want exactly one", name, refused, dropped)
		}
	}
	gated := map[protoreflect.FullName][]protoreflect.FieldNumber{}
	for message, numbers := range v113Fields {
		gated[message] = slices.Collect(maps.Keys(numbers))
	}
	for message, numbers := range v113Dropped {
		gated[message] = append(gated[message], numbers...)
	}
	for message, numbers := range gated {
		for _, n := range numbers {
			if fd := file.Messages().ByName(message.Name()).Fields().ByNumber(n); fd == nil || !shapes[fd.FullName()] {
				t.Errorf("%s.%d is gated but is not a v1.13 field", message, n)
			}
		}
	}
}

// v113NewValues are the values v1.13 adds to enum, refused or cleared.
func v113NewValues(enum protoreflect.EnumDescriptor) []protoreflect.EnumNumber {
	return append(slices.Clone(v113Values[enum.FullName()]), v113ClearedValues[enum.FullName()]...)
}

// newShape returns the first v1.13 field or enum value in m, or "".
func newShape(m protoreflect.Message, shapes map[protoreflect.FullName]bool) string {
	found := ""
	check := func(fd protoreflect.FieldDescriptor, v protoreflect.Value) {
		if fd.Message() != nil {
			found = newShape(v.Message(), shapes)
		} else if fd.Enum() != nil {
			if value := fd.Enum().Values().ByNumber(v.Enum()); value != nil && shapes[value.FullName()] {
				found = fmt.Sprintf("%s = %s", fd.FullName(), value.Name())
			}
		}
	}
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case shapes[fd.FullName()]:
			found = string(fd.FullName())
		case fd.IsMap():
			v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
				check(fd.MapValue(), mv)
				return found == ""
			})
		case fd.IsList():
			for i := 0; i < v.List().Len() && found == ""; i++ {
				check(fd, v.List().Get(i))
			}
		default:
			check(fd, v)
		}
		return found == ""
	})
	return found
}

// eachNewShape puts every v1.13 field and enum value reachable from root into
// it, one at a time and at every path, and calls probe for each. It returns
// the number of probes.
func eachNewShape(root proto.Message, shapes map[protoreflect.FullName]bool, probe func(path string)) int {
	probes := 0
	hit := func(path string) { probes++; probe(path) }
	var visit func(m protoreflect.Message, seen []protoreflect.FullName, path string)
	visit = func(m protoreflect.Message, seen []protoreflect.FullName, path string) {
		if slices.Contains(seen, m.Descriptor().FullName()) {
			return
		}
		seen = append(slices.Clone(seen), m.Descriptor().FullName())
		for i := range m.Descriptor().Fields().Len() {
			fd := m.Descriptor().Fields().Get(i)
			p := path + "." + string(fd.Name())
			switch {
			case shapes[fd.FullName()]:
				for _, v := range presentValues(m, fd) {
					m.Set(fd, v)
					hit(p)
				}
			case fd.Enum() != nil:
				for _, n := range v113NewValues(fd.Enum()) {
					if fd.IsList() {
						l := m.Mutable(fd).List()
						l.Append(protoreflect.ValueOfEnum(1))
						l.Append(protoreflect.ValueOfEnum(n))
					} else {
						m.Set(fd, protoreflect.ValueOfEnum(n))
					}
					hit(p)
					m.Clear(fd)
				}
			case fd.IsMap() && fd.MapValue().Message() != nil:
				values := m.Mutable(fd).Map()
				v := values.NewValue()
				values.Set(protoreflect.ValueOfString("k").MapKey(), v)
				visit(v.Message(), seen, p)
			case fd.IsList() && fd.Message() != nil:
				l := m.Mutable(fd).List()
				l.Append(l.NewElement())
				l.Append(l.NewElement())
				visit(l.Get(1).Message(), seen, p+"[1]")
			case fd.Message() != nil && !fd.IsMap():
				visit(m.Mutable(fd).Message(), seen, p)
			}
			m.Clear(fd)
		}
	}
	visit(root.ProtoReflect(), nil, string(root.ProtoReflect().Descriptor().Name()))
	return probes
}

// presentValues are the values that make fd present in m: an empty message or
// list element, every enum value, and a zero (only with presence) and a
// non-zero scalar.
func presentValues(m protoreflect.Message, fd protoreflect.FieldDescriptor) []protoreflect.Value {
	switch {
	case fd.IsList():
		v := m.NewField(fd)
		v.List().Append(v.List().NewElement())
		return []protoreflect.Value{v}
	case fd.Message() != nil:
		return []protoreflect.Value{m.NewField(fd)}
	case fd.Enum() != nil:
		var out []protoreflect.Value
		for i := 1; i < fd.Enum().Values().Len(); i++ {
			out = append(out, protoreflect.ValueOfEnum(fd.Enum().Values().Get(i).Number()))
		}
		return out
	}
	var out []protoreflect.Value
	if fd.HasPresence() {
		out = append(out, fd.Default())
	}
	switch fd.Kind() {
	case protoreflect.BoolKind:
		return append(out, protoreflect.ValueOfBool(true))
	case protoreflect.Uint32Kind:
		return append(out, protoreflect.ValueOfUint32(1))
	case protoreflect.Uint64Kind:
		return append(out, protoreflect.ValueOfUint64(1))
	case protoreflect.StringKind:
		return append(out, protoreflect.ValueOfString("x"))
	default:
		panic("no sample value for " + string(fd.FullName()))
	}
}

// Exhaustive: no message the panel writes to a node carries a v1.13 shape,
// whatever path it sits at.
//
// Task: TASK-0511 AC-01 AC-03
func TestTASK0511EveryPathToEveryNewShape(t *testing.T) {
	shapes := v113Shapes()
	probes := 0
	for _, root := range []proto.Message{&daemonv1.HelloResponse{}, &daemonv1.ConnectResponse{}, &daemonv1.Command{}, &daemonv1.GetServerResponse{},
		&daemonv1.NodeSettings{}, &daemonv1.ServerSpec{}, &daemonv1.EnrollResponse{}, &daemonv1.AuthenticateSftpResponse{},
		&daemonv1.AuthenticateSftpKeyResponse{}, &daemonv1.RenewSftpSessionsResponse{}, &daemonv1.GetRevocationSnapshotResponse{}} {
		probes += eachNewShape(root, shapes, func(path string) {
			if newShape(root.ProtoReflect(), shapes) == "" {
				t.Fatalf("%s: the probe carries no new shape", path)
			}
			for _, version := range SupportedContractVersions {
				if got, ok := ForContract(root, version); ok && newShape(got.ProtoReflect(), shapes) != "" {
					t.Errorf("%s reaches a %s node: %s", path, version, newShape(got.ProtoReflect(), shapes))
				}
			}
		})
	}
	if probes < 50 {
		t.Fatalf("the walk found only %d paths", probes)
	}
}

// Whatever new shape a Hello carries, it is dropped and the rest is still
// processed: a node with a supported version is never locked out by it. An
// entry whose only new field is tree_id stays, without the field, and so does
// one whose settings outcome only spells out the legacy meaning "applied".
//
// Task: TASK-0511 AC-01 (review finding 3)
func TestTASK0511HelloDropsEveryNewShape(t *testing.T) {
	shapes := v113Shapes()
	hello, trees, applied := &daemonv1.HelloRequest{}, 0, 0
	probes := eachNewShape(hello, shapes, func(path string) {
		original := proto.CloneOf(hello)
		for _, version := range SupportedContractVersions {
			got, newer, ok := helloForContract(hello, version)
			if !ok {
				t.Errorf("%s locks a %s node out", path, version)
				continue
			}
			dropped := 1
			if strings.HasSuffix(path, ".tree_id") {
				dropped = 0
				trees++
			}
			if strings.HasSuffix(path, ".node_settings.status") &&
				original.GetCommands()[1].GetResult().GetNodeSettings().GetStatus() == daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED {
				dropped = 0
				applied++
			}
			if shape := newShape(got.ProtoReflect(), shapes); shape != "" || len(newer.fields)+newer.entries.count != dropped {
				t.Errorf("%s for %s: %q left, dropped %+v", path, version, shape, newer)
			}
			if want := len(original.GetCommands()) - newer.entries.count; len(got.GetCommands()) != want {
				t.Errorf("%s for %s: %d entries, want %d", path, version, len(got.GetCommands()), want)
			}
		}
		if !proto.Equal(hello, original) {
			t.Fatalf("%s: helloForContract changed its input", path)
		}
	})
	if probes < 8 || trees != 2*len(SupportedContractVersions) || applied != len(SupportedContractVersions) {
		t.Fatalf("the walk found only %d paths, %d checks of a tree_id and %d of an applied outcome", probes, trees, applied)
	}
	if _, _, ok := helloForContract(&daemonv1.HelloRequest{}, "v1.13"); ok {
		t.Error("v1.13 is negotiated before its implementation")
	}
}
