package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
)

// TASK-0513 adds no operation, permission, setting or activity event: every
// write of the new fields is an existing operation with its existing event.
// The complete lists of the older tests keep pinning that.

var task0513ErrorStatuses = map[apierrors.Code]int{"network_mode_unavailable": 422}

// task0513AddedErrors are the codes the new fields add to existing operations.
var task0513AddedErrors = map[string][]apierrors.Code{
	"createServer":             {"force_outgoing_ip_macvlan", "macvlan_unavailable", "network_mode_unavailable"},
	"createTransferBatch":      {"mount_not_allowed", "network_mode_unavailable"},
	"powerServer":              {"feature_unavailable"},
	"reinstallClientServer":    {"feature_unavailable"},
	"sendNodePowerAction":      {"feature_unavailable"},
	"startServerTransfer":      {"mount_not_allowed", "network_mode_unavailable"},
	"updateAdminServerStartup": {"feature_unavailable", "network_mode_unavailable"},
	"updateNodeSettings":       {"macvlan_unavailable", "network_mode_unavailable"},
	"updateServerDetails":      {"feature_unavailable"},
}

// task0513AddedProperties are the properties TASK-0513 adds to existing panel
// schemas. All of them are optional (AC-01).
var task0513AddedProperties = map[string][]string{
	"Node":                {"host_network_allowed", "custom_networks", "data_mount_targets_allowed", "reduced_isolation"},
	"NodeSettings":        {"crash_defaults", "default_network"},
	"NodeSettingsUpdate":  {"crash_defaults", "default_network"},
	"ServerCreateRequest": {"oom_killer", "crash_overrides", "network_mode", "network_name", "startup_command", "timezone", "autostart"},
	"Server":              {"oom_killer"},
	"AdminServer":         {"network_name", "startup_command", "skip_install", "timezone", "autostart", "crash_policy_sources"},
	"ServerDetailsUpdate": {"oom_killer", "timezone", "autostart", "crash_overrides"},
	"ServerDetailsResult": {"oom_killer", "timezone", "autostart", "crash_policy_sources"},
	"AdminStartupUpdate":  {"network_name", "startup_command", "skip_install"},
	"StartupUpdateResult": {"network_name", "startup_command", "skip_install"},
	"ServerDeploy":        {"port_ranges"},
	"CrashPolicy":         {"lock_seconds", "excerpt_lines"},
}

var task0513RuntimeReportFields = []string{"host_network_allowed", "custom_networks", "data_mount_targets_allowed"}

const task0513CrashFields = "enabled clean_exit_is_crash lock_seconds excerpt_lines"

// Task: TASK-0513 AC-01 AC-04
func TestTASK0513NodeLinkShapes(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	for message, want := range map[protoreflect.Name][]string{
		"ServerSpec":        {"optional string timezone = 35", "optional bool autostart = 36"},
		"CrashPolicy":       {"optional uint32 lock_seconds = 3", "optional uint32 excerpt_lines = 4"},
		"ServerNetwork":     {"string network_name = 4"},
		"NodeRuntimeReport": {"bool host_network_allowed = 14", "repeated CustomNetwork custom_networks = 15", "bool data_mount_targets_allowed = 16"},
	} {
		fields := file.Messages().ByName(message).Fields()
		for _, field := range want {
			name := strings.Fields(field[:strings.Index(field, " =")])
			if fd := fields.ByName(protoreflect.Name(name[len(name)-1])); fd == nil || task0512Field(fd) != field {
				t.Errorf("%s lacks %q: %v", message, field, fd)
			}
		}
	}
	network := file.Messages().ByName("CustomNetwork")
	if network == nil {
		t.Fatal("message CustomNetwork is missing")
	}
	var got []string
	for i := range network.Fields().Len() {
		got = append(got, task0512Field(network.Fields().Get(i)))
	}
	if want := []string{"string name = 1", "CustomNetworkDriver driver = 2", "string subnet = 3", "string gateway = 4", "string ip_range = 5"}; !slices.Equal(got, want) {
		t.Errorf("CustomNetwork = %q, want %q", got, want)
	}
	for enum, want := range map[protoreflect.Name]map[protoreflect.EnumNumber]protoreflect.Name{
		"NetworkMode":         {3: "NETWORK_MODE_HOST", 4: "NETWORK_MODE_CUSTOM"},
		"ExitReason":          {8: "EXIT_REASON_PORT_CONFLICT"},
		"CustomNetworkDriver": {0: "CUSTOM_NETWORK_DRIVER_UNSPECIFIED", 1: "CUSTOM_NETWORK_DRIVER_BRIDGE", 2: "CUSTOM_NETWORK_DRIVER_MACVLAN", 3: "CUSTOM_NETWORK_DRIVER_IPVLAN"},
	} {
		values, top := file.Enums().ByName(enum).Values(), protoreflect.EnumNumber(0)
		for number, name := range want {
			if v := values.ByNumber(number); v == nil || v.Name() != name {
				t.Errorf("%s %d = %v, want %s", enum, number, v, name)
			}
			top = max(top, number)
		}
		if values.Len() != int(top)+1 {
			t.Errorf("%s has %d values, want %d", enum, values.Len(), top+1)
		}
	}
}

// The panel and the daemon implement these rules and bounds from the comments
// of the proto file (S-07, S-12, S-15).
//
// Task: TASK-0513 AC-04
func TestTASK0513NodeLinkRules(t *testing.T) {
	text := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	// One line per comment, so that a new line break changes nothing.
	text = strings.Join(strings.Fields(strings.ReplaceAll(text, "//", " ")), " ")
	for _, want := range []string{
		// What a daemon below v1.13 does without each new field.
		"(such a daemon locks after 60 s and keeps no crash excerpt), ServerSpec.timezone (it uses the node's zone) and ServerSpec.autostart (it applies the crash policy after a reboot);",
		"A ServerNetwork with HOST, CUSTOM or a network_name is refused as a whole and never stripped:",
		"so host networking, custom networks and data mount targets count as not allowed there,",
		"clears EXIT_REASON_PORT_CONFLICT and applies the rest of the state change:",
		"OperationEvent 5–6 is acknowledged without any effect,",
		// S-12: the startup line and the time zone.
		"never runs a shell on the host: the rendered line is one environment value of the Docker create request (S-12).",
		"never builds a path from it (S-12). An unknown name fails the start with daemon_timezone_unknown.",
		// F2-ER-07.
		"never a server that was stopped, suspended or crash-locked. False: the server stays offline. Neither is a crash:",
		// SPEC-0017 D2.
		"0–3600; absent reads as 60, the fixed window of an older daemon.",
		"backoff of 1 s, doubling to at most 60 s and reset after 10 minutes without a crash.",
		"0–50; absent reads as 2.", "each cut at 1 KiB, at most 8 KiB in total",
		"never travel over NodeLink (SPEC-0008 D39).",
		// S-15, host mode: the operator's consent, the isolation and its check.
		"it runs with the local flag --allow-host-network and does not reach the panel through an address of this node. The daemon checks both again at every start; the panel cannot override it (T-P04).",
		"before its first instruction the daemon loads the table inet halvo_host_<server_id> for that slice, IPv4 and IPv6.",
		"Output drops every local destination except the node's allocation ports and the container_access tuples, and drops the service catalog, link-local (metadata) addresses and the panel's non-public addresses; input accepts new connections only on the server's own allocation ports.",
		"The daemon verifies it every 10 s and stops the server when it deviates (EXIT_REASON_NETWORK_GUARD_FAILED).",
		"but has no user namespace of its own.",
		"SERVER_PORT, SERVER_IP and the template keys server.container_port and server.ip carry these two",
		// S-15, custom mode.
		"The daemon accepts only a name of its own --custom-network list, whatever the panel sends (T-P04).",
		"the guard table is in the sandbox's network namespace before the server starts and drops every address of the host, the network's gateway included,",
		"Other containers on that network are reachable by design: the operator decides who joins it.",
		"Never host, none, halvo or halvo-macvlan.",
		"every other driver, overlay and plugins included, is refused by the daemon.",
		"A value the daemon does not know is refused with validation_failed, never read as BRIDGE.",
		// S-07: bounds of the new report rows.
		"≤ 32, sorted by name, each name once.",
		"1–64 bytes, [a-zA-Z0-9][a-zA-Z0-9_.-]*.",
		// SPEC-0017 D6.
		"A daemon below v1.13 accepts only targets below /mnt/: at a start it skips any other with mount_invalid, but it refuses a PrepareTransferIn with such a mount as a whole (validation_failed) before any data moves.",
		"a target below /home/container while the target node does not report data_mount_targets_allowed (mount_not_allowed), and any other target outside /mnt/ while that node is below v1.13 (transfer_target_unavailable).",
		"From v1.13 on a daemon refuses the command for a target on the denylist and accepts one below /home/container; a start skips it with mount_not_allowed while the node does not allow it.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("node_link.proto lacks %q", want)
		}
	}
}

// Task: TASK-0513 AC-01 AC-02 AC-04
func TestTASK0513PanelShapes(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	property := func(schema, field string) *yaml.Node {
		return lookup(lookup(lookup(schemas, schema), "properties"), field)
	}
	requireTask0511Optional(t, schemas, task0513AddedProperties)
	for _, c := range []struct{ name, properties, required string }{
		{"NodeCustomNetwork", "name driver subnet gateway ip_range", "name driver subnet gateway ip_range"},
		{"NodeDefaultNetwork", "mode network_name", "mode"},
		{"NodeCrashDefaults", task0513CrashFields, task0513CrashFields},
		{"CrashPolicyOverrides", task0513CrashFields, ""},
		{"CrashPolicySources", task0513CrashFields, task0513CrashFields},
	} {
		closedObject(t, schemas, c.name, c.properties, c.required)
	}
	requireTask0511Schemas(t, schemas, []task0511Bound{
		{"Node", "host_network_allowed", "readOnly", "true"},
		{"Node", "custom_networks", "readOnly", "true"},
		{"Node", "custom_networks", "maxItems", "32"},
		{"Node", "data_mount_targets_allowed", "readOnly", "true"},
		{"Node", "reduced_isolation", "readOnly", "true"},
		{"Server", "oom_killer", "type", "boolean"},
		{"ServerCreateRequest", "oom_killer", "type", "boolean"},
		{"ServerCreateRequest", "crash_overrides", "$ref", componentPrefix + "CrashPolicyOverrides"},
		{"ServerCreateRequest", "network_mode", "$ref", componentPrefix + "NetworkMode"},
		{"ServerCreateRequest", "network_name", "$ref", componentPrefix + "CustomNetworkName"},
		{"ServerCreateRequest", "startup_command", "$ref", componentPrefix + "ServerStartupCommand"},
		{"ServerCreateRequest", "timezone", "$ref", componentPrefix + "ServerTimezone"},
		{"ServerCreateRequest", "autostart", "type", "boolean"},
		{"AdminStartupUpdate", "network_name", "$ref", componentPrefix + "CustomNetworkName"},
		{"AdminStartupUpdate", "startup_command", "$ref", componentPrefix + "ServerStartupCommand"},
		{"AdminStartupUpdate", "skip_install", "type", "boolean"},
		{"AdminServer", "startup_command", "$ref", componentPrefix + "ServerStartupCommand"},
		{"AdminServer", "skip_install", "type", "boolean"},
		{"AdminServer", "crash_policy_sources", "$ref", componentPrefix + "CrashPolicySources"},
		{"ServerDetailsUpdate", "crash_overrides", "$ref", componentPrefix + "CrashPolicyOverrides"},
		{"ServerDetailsUpdate", "timezone", "$ref", componentPrefix + "ServerTimezone"},
		{"ServerDetailsUpdate", "autostart", "type", "boolean"},
		{"ServerDetailsUpdate", "oom_killer", "type", "boolean"},
		{"NodeSettings", "crash_defaults", "$ref", componentPrefix + "NodeCrashDefaults"},
		{"NodeSettings", "default_network", "$ref", componentPrefix + "NodeDefaultNetwork"},
		{"NodeDefaultNetwork", "mode", "$ref", componentPrefix + "NetworkMode"},
		{"ServerDeploy", "port_ranges", "minItems", "1"},
		{"ServerDeploy", "port_ranges", "maxItems", "16"},
		// A request writes these two only through crash_overrides.
		{"CrashPolicy", "lock_seconds", "readOnly", "true"}, // PanelRules: the value in force may be written back
		{"CrashPolicy", "excerpt_lines", "readOnly", "true"},
	})
	requireTask0509Value(t, lookup(property("ServerDeploy", "port_ranges"), "items"), "$ref", componentPrefix+"DeployPortRange")
	requireTask0509Value(t, lookup(property("Node", "custom_networks"), "items"), "$ref", componentPrefix+"NodeCustomNetwork")
	for _, schema := range []string{"CrashPolicy", "NodeCrashDefaults", "CrashPolicyOverrides"} {
		for field, limit := range map[string]string{"lock_seconds": "3600", "excerpt_lines": "50"} {
			requireTask0509Value(t, property(schema, field), "minimum", "0")
			requireTask0509Value(t, property(schema, field), "maximum", limit)
		}
	}
	requireTask0509Value(t, lookup(schemas, "CrashPolicyOverrides"), "minProperties", "1")
	for _, field := range strings.Fields(task0513CrashFields) {
		if types := names(lookup(property("CrashPolicyOverrides", field), "type")); len(types) != 2 || types[1] != "null" {
			t.Errorf("CrashPolicyOverrides.%s = %v, want nullable (null = inherit)", field, types)
		}
	}
	for name, node := range map[string]*yaml.Node{
		"bridge macvlan host custom": lookup(schemas, "NetworkMode"),
		"bridge macvlan ipvlan":      property("NodeCustomNetwork", "driver"),
		"node server":                lookup(schemas, "CrashPolicySource"),
		"exited out_of_memory stopped killed disk_quota_exceeded disk_reserve_reached network_guard_failed port_conflict":                                        property("ServerExit", "reason"),
		"node_offline node_capacity_exceeded disk_allocation_exceeded cpu_cores_unavailable allocation_unavailable macvlan_unavailable network_mode_unavailable": property("DeployRejection", "reason"),
	} {
		if got := strings.Join(names(lookup(node, "enum")), " "); got != name {
			t.Errorf("enum %q, want %q", got, name)
		}
	}
	for code, status := range task0513ErrorStatuses {
		if d, ok := apierrors.Describe(code); !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) {
			t.Errorf("error %s: %+v", code, d)
		}
	}
	for id, added := range task0513AddedErrors {
		codes, _ := apierrors.OperationErrors(id)
		for _, code := range added {
			if !slices.Contains(codes, code) {
				t.Errorf("%s lacks %s", id, code)
			}
		}
	}
}

// S-12: what the patterns let through can neither end the startup line nor
// become a path, an option or a second word.
//
// Task: TASK-0513 AC-04
func TestTASK0513Patterns(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	for name, c := range map[string]struct {
		maxLength      string
		accept, refuse []string
	}{
		"ServerStartupCommand": {"4096",
			[]string{`java -Xmx{{SERVER_MEMORY}}M -jar "{{SERVER_JARFILE}}" nogui`, "a\tb", "./start.sh && echo \"é\""},
			[]string{"a\nb", "a\rb", "a\x00b", "a\x1bb", "a\x7fb", "a\u0085b"}},
		"ServerTimezone": {"64",
			[]string{"UTC", "Europe/Berlin", "America/Argentina/Buenos_Aires", "Etc/GMT+5"},
			[]string{"", "/etc/passwd", "../UTC", "Europe/../UTC", "-UTC", "Europe/Berlin ", "a/b/c/d", "UTC\n"}},
		"CustomNetworkName": {"64",
			[]string{"games", "proxy-net", "a", "shared_1.lan"},
			[]string{"", "-net", ".net", "a/b", "container:abc", "a b", "a,b", "a\n", strings.Repeat("a", 65)}},
	} {
		schema := lookup(schemas, name)
		requireTask0509Value(t, schema, "minLength", "1")
		requireTask0509Value(t, schema, "maxLength", c.maxLength)
		re, err := regexp.Compile(lookup(schema, "pattern").Value)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, value := range c.accept {
			if !re.MatchString(value) {
				t.Errorf("%s refuses %q", name, value)
			}
		}
		for _, value := range c.refuse {
			if re.MatchString(value) {
				t.Errorf("%s accepts %q", name, value)
			}
		}
	}
}

// SPEC-0017 D6: the pattern only bounds the path, so the denylist stands in
// the text of both contracts.
//
// Task: TASK-0513 AC-04
func TestTASK0513MountTargets(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	target := lookup(schemas, "MountTargetPath")
	if got, want := lookup(target, "pattern").Value, lookup(lookup(schemas, "MountSourcePath"), "pattern").Value; got != want {
		t.Errorf("target pattern %q differs from the source pattern %q", got, want)
	}
	proto := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	proto = strings.Join(strings.Fields(strings.ReplaceAll(proto, "//", " ")), " ")
	for name, text := range map[string]string{"MountTargetPath": lookup(target, "description").Value, "Mount": proto} {
		text = strings.Join(strings.Fields(text), " ")
		for _, want := range []string{"/proc, /sys, /dev and /tmp with everything below them", "/etc/passwd, /etc/group, /etc/machine-id, /etc/hosts, /etc/hostname and /etc/resolv.conf",
			"/home and /home/container themselves", "data_mount_targets_allowed"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not say %q", name, want)
			}
		}
	}
}

// The risky fields name who may set them, that the operator of the node has to
// agree as well, and what isolates the tenants of a node (S-01, S-12, S-15).
//
// Task: TASK-0513 AC-02 AC-04
func TestTASK0513PanelRules(t *testing.T) {
	document := loadPanel(t, "contracts/openapi/panel.yaml")
	schemas, paths := componentSchemas(t, "contracts/openapi/panel.yaml"), lookup(document, "paths")
	property := func(schema, field string) *yaml.Node {
		return lookup(lookup(lookup(schemas, schema), "properties"), field)
	}
	const outdated = "feature_unavailable with reason node_outdated"
	transfer := []string{
		"a server with network_mode host or custom needs a target node whose operator allows the same mode",
		"A server that will run in host or custom mode on the target node needs admin.servers.allocations on that node in addition to admin.servers.transfer, checked before anything moves (S-01, 403 forbidden; implemented by TASK-0535).",
		"only the enabled mounts that apply on the target node move with the server, and the panel checks their targets before anything moves.",
		"A target below /home/container needs Node.data_mount_targets_allowed on the target node (409 mount_not_allowed).",
		"Any other target outside /mnt/ needs a target node with NodeLink v1.13 (503 transfer_target_unavailable), because an older daemon refuses the whole transfer for it",
		"A server whose egg needs NodeLink v1.13 (see Server.node_outdated) needs such a target node as well (503 transfer_target_unavailable",
	}
	for _, c := range []struct {
		name  string
		node  *yaml.Node
		wants []string
	}{
		{"NetworkMode", lookup(schemas, "NetworkMode"), []string{
			"which need two independent consents.",
			"only an admin sets them, with admin.servers.allocations in addition to the permission of the operation, also when a new server gets the mode from the default_network of its node, and on the target node when a transfer moves a server that will run in the mode there; no client operation and no subuser permission can.",
			"the operator allows them on the node itself: host with the local flag --allow-host-network on a node that does not reach the panel through one of its own addresses (Node.host_network_allowed), custom with --custom-network for each network (Node.custom_networks).",
			"The installer sets neither flag, the panel cannot set them, and the daemon checks them again at every start (422 network_mode_unavailable).",
			"a firewall table that the daemon loads for the server's own systemd slice before its first instruction, for IPv4 and IPv6, and verifies every 10 s",
			"the server reaches no address of the host except allocation ports and granted container access, no metadata or link-local address, no service of the node and not the panel on a non-public address",
			"it accepts connections only on its own allocation ports",
			"can occupy free host ports",
			"SERVER_PORT, SERVER_IP and the matching template keys carry the port and address of the primary allocation",
			"behind a guard inside its own network namespace, in place before the start, that drops every address of the host, the gateway of the network included",
			"Servers reach every other container on that network by design",
		}},
		{"ServerStartupCommand", lookup(schemas, "ServerStartupCommand"), []string{
			"Only an admin sets it, with admin.servers.startup; no client operation and no subuser permission can.",
			"a server whose egg is not in shell mode refuses it (422 validation_failed at /startup_command).",
			"The panel and the daemon never pass it to a shell on the host: it reaches the container as one environment value of the Docker create request, and only the shell inside the server's own container reads it.",
		}},
		{"createServer", operationNode(t, paths, "createServer"), []string{
			"Two permissions apply in addition to admin.servers.create, on the node that gets the server and before anything is created (S-01, 403 forbidden): startup_command needs admin.servers.startup, and a server that gets network_mode host or custom needs admin.servers.allocations, whether the request names the mode or the default_network of the node supplies it. The panel never falls back to another mode.",
			"With deploy, only a node on which the caller holds every permission that the request and the mode resolved for that node need is a candidate; any other node counts as outside the caller's scope and is not named in deploy_rejections, and without any such node the answer is 403 forbidden.",
			"Independent of any permission, host and custom also need the consent of the node's operator",
			"a panel without the implementation refuses each with 422 validation_failed and creates nothing.", outdated,
		}},
		{"updateAdminServerStartup", operationNode(t, paths, "updateAdminServerStartup"), []string{
			"network_mode host and custom need two independent consents.",
			"The caller needs admin.servers.allocations on the server's node in addition to admin.servers.startup",
			"The node's operator must have allowed host networking or that network on the node itself with a local flag",
			"No client operation and no subuser permission can set either.",
			"A panel without the implementation refuses host, custom, network_name, startup_command and skip_install with 422 validation_failed and changes nothing.",
			"(503 feature_unavailable, and nothing is changed, when the resulting egg needs NodeLink v1.13, see Server.node_outdated, and the node is older: SPEC-0002 D72",
		}},
		{"powerServer", operationNode(t, paths, "powerServer"), []string{
			"start and restart of a server whose egg needs NodeLink v1.13 (see Server.node_outdated) answer 503 feature_unavailable on an older node and queue nothing; stop and kill stay possible.",
		}},
		{"reinstallClientServer", operationNode(t, paths, "reinstallClientServer"), []string{
			"503 feature_unavailable when the server's egg needs NodeLink v1.13 (see Server.node_outdated) and the node is older; a running server is then not stopped.",
		}},
		{"sendNodePowerAction", operationNode(t, paths, "sendNodePowerAction"), []string{
			"for start and restart a server whose egg needs NodeLink v1.13 (see Server.node_outdated) on an older node is such a target (503 feature_unavailable).",
		}},
		{"ScheduleRunStep.error_type", property("ScheduleRunStep", "error_type"), []string{
			"on an older node fails with urn:halvo:problem:feature_unavailable and is never sent.",
		}},
		{"updateServerDetails", operationNode(t, paths, "updateServerDetails"), []string{
			"no part of a refused update is saved. A panel without the implementation refuses each of the four with 422 validation_failed.", outdated,
		}},
		{"updateNodeSettings", operationNode(t, paths, "updateNodeSettings"), []string{
			"crash_defaults and default_network are panel data", outdated,
			"Changing default_network to host or custom, or its network_name, needs admin.servers.allocations on this node in addition to admin.nodes.manage, checked before anything is saved (S-01, 403 forbidden), and the consent of the node's operator",
			"A panel without the implementation refuses both with 422 validation_failed.",
		}},
		{"startServerTransfer", operationNode(t, paths, "startServerTransfer"), transfer},
		{"createTransferBatch", operationNode(t, paths, "createTransferBatch"), transfer},
		{"setServerMounts", operationNode(t, paths, "setServerMounts"), []string{
			"a target below /home/container needs a node that allows it, Node.data_mount_targets_allowed (409 mount_not_allowed)"}},
		{"setServerMount", operationNode(t, paths, "setServerMount"), []string{
			"a target below /home/container needs a node that allows it, Node.data_mount_targets_allowed (409 mount_not_allowed)"}},
		{"ServerCreateRequest.network_mode", property("ServerCreateRequest", "network_mode"), []string{
			"The mode that the server gets counts, named here or taken from the node: host and custom need admin.servers.allocations in addition (S-01)"}},
		{"ServerDeploy", lookup(schemas, "ServerDeploy"), []string{
			"a node whose default_network would give the server network_mode host or custom is a candidate only when the caller holds admin.servers.allocations there (S-01)."}},
		{"NodeSettingsUpdate.default_network", property("NodeSettingsUpdate", "default_network"), []string{
			"host, custom and a changed network_name need admin.servers.allocations on the node in addition (S-01, 403 forbidden)"}},
		{"CrashPolicy.lock_seconds", property("CrashPolicy", "lock_seconds"), []string{
			"A request may carry the value in force, so that a crash_policy that was read can be written back; any other value is 422 validation_failed."}},
		{"CrashPolicy.excerpt_lines", property("CrashPolicy", "excerpt_lines"), []string{"Read only, with the same rule for a request as lock_seconds."}},
		{"Server.oom_killer", property("Server", "oom_killer"), []string{"without any effect", "never sent to the node"}},
		{"ServerDeploy.port_ranges", property("ServerDeploy", "port_ranges"), []string{
			"overlapping ranges count once and their order has no meaning", "Never together with port_range (422 /deploy/port_ranges)."}},
		{"ServerTimezone", lookup(schemas, "ServerTimezone"), []string{"never builds a path from it (S-12)"}},
		{"AdminServer.autostart", property("AdminServer", "autostart"), []string{"never when it was stopped, suspended or crash-locked"}},
	} {
		description := strings.Join(strings.Fields(lookup(c.node, "description").Value), " ")
		for _, want := range c.wants {
			if !strings.Contains(description, want) {
				t.Errorf("%s does not say %q", c.name, want)
			}
		}
	}
}

// No client operation takes one of the new fields, however deep its request
// schema refers to it.
//
// Task: TASK-0513 AC-02 AC-04
func TestTASK0513ClientsCannotSetTheNewFields(t *testing.T) {
	document := loadPanel(t, "contracts/openapi/panel.yaml")
	schemas, paths := componentSchemas(t, "contracts/openapi/panel.yaml"), lookup(document, "paths")
	fields := []string{"oom_killer", "crash_overrides", "network_mode", "network_name", "startup_command", "skip_install", "autostart", "crash_defaults", "default_network", "port_ranges"}
	var holds func(node *yaml.Node, seen map[string]bool) string
	holds = func(node *yaml.Node, seen map[string]bool) string {
		if node == nil {
			return ""
		}
		if ref, ok := stringValue(lookup(node, "$ref")); ok {
			name := strings.TrimPrefix(ref, componentPrefix)
			if name == "ServerTimezone" {
				return name
			}
			if !seen[name] {
				seen[name] = true
				return holds(lookup(schemas, name), seen)
			}
			return ""
		}
		for _, field := range fields {
			if lookup(lookup(node, "properties"), field) != nil {
				return field
			}
		}
		for _, child := range node.Content {
			if found := holds(child, seen); found != "" {
				return found
			}
		}
		return ""
	}
	client, admin := 0, map[string]bool{}
	for i := 0; i < len(paths.Content); i += 2 {
		path := paths.Content[i].Value
		for _, method := range []string{"post", "put", "patch", "delete"} {
			body := lookup(lookup(paths.Content[i+1], method), "requestBody")
			if body == nil {
				continue
			}
			found := holds(body, map[string]bool{})
			if strings.HasPrefix(path, "/api/application/") {
				if found != "" {
					id, _ := stringValue(lookup(lookup(paths.Content[i+1], method), "operationId"))
					admin[id] = true
				}
				continue
			}
			client++
			if found != "" {
				t.Errorf("%s %s takes %s", method, path, found)
			}
		}
	}
	// The walk does find them where they belong.
	for _, id := range []string{"createServer", "updateServerDetails", "updateAdminServerStartup", "updateNodeSettings"} {
		if !admin[id] {
			t.Errorf("the walk found no new field in %s", id)
		}
	}
	if client < 30 {
		t.Errorf("the walk saw only %d client request bodies", client)
	}
}

// SPEC-0017 D2: the crash report carries at most 50 lines of 1 KiB and goes to
// the browser only.
//
// Task: TASK-0513 AC-04
func TestTASK0513CrashReport(t *testing.T) {
	const report = `{"type":"crash_report","crashed_at":"2026-12-27T10:00:00Z","exit_code":137,"reason":"out_of_memory","restart_decision":"crash_locked","lines":["last line"]}`
	message, err := ws.DecodeServerMessage([]byte(report))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := message.(ws.ServerCrashReport); !ok || got.ExitCode != 137 || !slices.Equal(got.Lines, []string{"last line"}) {
		t.Errorf("decoded %#v", message)
	}
	lines := func(n, size int) string {
		all := slices.Repeat([]string{`"` + strings.Repeat("x", size) + `"`}, n)
		return strings.Replace(report, `["last line"]`, "["+strings.Join(all, ",")+"]", 1)
	}
	for name, c := range map[string]struct {
		message string
		ok      bool
	}{
		"no line":          {lines(0, 0), true},
		"50 lines":         {lines(50, 1), true},
		"51 lines":         {lines(51, 1), false},
		"1 KiB line":       {lines(1, 1024), true},
		"longer line":      {lines(1, 1025), false},
		"unknown reason":   {strings.Replace(report, "out_of_memory", "killed", 1), false},
		"unknown decision": {strings.Replace(report, "crash_locked", "not_a_crash", 1), false},
		"extra field":      {strings.Replace(report, `"exit_code"`, `"server_id":"srv_x","exit_code"`, 1), false},
	} {
		if _, err := ws.DecodeServerMessage([]byte(c.message)); (err == nil) != c.ok {
			t.Errorf("%s: %v, want accepted %v", name, err, c.ok)
		}
	}
	if _, err := ws.DecodeClientMessage([]byte(report)); err == nil {
		t.Error("the daemon accepts a crash report from the browser")
	}
}
