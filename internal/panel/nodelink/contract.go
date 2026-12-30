package nodelink

import (
	"slices"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
)

// PreviousContractVersion is the previous contract minor the panel still
// accepts (SPEC-0012 D41). Panel first, nodes after.
const PreviousContractVersion = infra.PreviousContractVersion

// SupportedContractVersions are the contract versions Hello and Connect
// accept, newest first (SPEC-0012 D41).
var SupportedContractVersions = infra.SupportedContractVersions

// SupportedContract reports whether Hello and Connect accept v.
func SupportedContract(v string) bool { return slices.Contains(SupportedContractVersions, v) }

// newerFields lists fields in existing messages that v1.10 cannot receive.
// A v1.10 node supports all of the earlier fields and enum values.
var newerFields = map[protoreflect.FullName][]protoreflect.FieldNumber{
	"halvo.daemon.v1.ServerLimits":          {7},
	"halvo.daemon.v1.ServerSpec":            {30, 31, 32, 33, 34, 35, 36},
	"halvo.daemon.v1.CrashPolicy":           {3, 4},
	"halvo.daemon.v1.ServerRuntimeReport":   {9, 10},
	"halvo.daemon.v1.ServerNetwork":         {4},
	"halvo.daemon.v1.NodeSettings":          {17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33, 34, 35},
	"halvo.daemon.v1.NodeSettingsOutcome":   {2, 3},
	"halvo.daemon.v1.NodeRuntimeReport":     {9, 10, 11, 12, 13, 14, 15, 16},
	"halvo.daemon.v1.NodeResources":         {10, 11, 12, 13, 14, 15},
	"halvo.daemon.v1.ServerResources":       {19, 20},
	"halvo.daemon.v1.ConnectRequest":        {27},
	"halvo.daemon.v1.SystemInfo":            {19, 20, 21, 22},
	"halvo.daemon.v1.InstallSpec":           {5},
	"halvo.daemon.v1.ConfigEdit":            {5},
	"halvo.daemon.v1.ConfigFile":            {5},
	"halvo.daemon.v1.StopMethod":            {3},
	"halvo.daemon.v1.Command":               {48, 49, 50, 51, 52, 53, 54, 55, 56},
	"halvo.daemon.v1.CommandResult":         {20, 21, 22, 23, 24, 25, 26},
	"halvo.daemon.v1.HelloRequest":          {16, 17},
	"halvo.daemon.v1.PrepareBackupDownload": {10},
	"halvo.daemon.v1.OperationEvent":        {5, 6},
	"halvo.daemon.v1.BackupOutcome":         {11},
	"halvo.daemon.v1.SnapshotInfo":          {5},
}

// v113Fields are the fields TASK-0510 to TASK-0513 reserve for v1.13 (SPEC-0002 D72),
// with the enum value that keeps the legacy meaning (0: none). ForContract
// strips a field set to that value and refuses any other value, as it does
// v113Values in existing enum fields: for every older version, and for v1.13
// itself until the field is in v113Built.
var v113Fields = map[protoreflect.FullName]map[protoreflect.FieldNumber]protoreflect.EnumNumber{
	"halvo.daemon.v1.SystemInfo":  {19: 0, 20: 0, 21: 0, 22: 0},
	"halvo.daemon.v1.ServerSpec":  {33: protoreflect.EnumNumber(daemonv1.StartupMode_STARTUP_MODE_ARGV), 34: 0},
	"halvo.daemon.v1.InstallSpec": {5: protoreflect.EnumNumber(daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY)},
	"halvo.daemon.v1.ConfigEdit":  {5: 0},
	"halvo.daemon.v1.ConfigFile":  {5: 0},
	"halvo.daemon.v1.StopMethod":  {3: 0},
	// TASK-0511: DeleteServerFiles, the shared-storage transfer commands and
	// their results, and the reports of a v1.13 daemon. TASK-0512: the Docker
	// disk usage, image prune and diagnostics commands (52 to 54), their
	// results and the diagnostics text. TASK-0551: DropBackupExport (55).
	// TASK-0615: GrantLinkToken (56).
	"halvo.daemon.v1.Command":        {48: 0, 49: 0, 50: 0, 51: 0, 52: 0, 53: 0, 54: 0, 55: 0, 56: 0},
	"halvo.daemon.v1.CommandResult":  {20: 0, 21: 0, 22: 0, 23: 0, 24: 0, 25: 0, 26: 0},
	"halvo.daemon.v1.ConnectRequest": {27: 0},
	"halvo.daemon.v1.HelloRequest":   {16: 0, 17: 0},
	// TASK-0512: an outcome that says rejected or rolled back must never be
	// read as the plain acknowledgement of an older daemon. Below v1.13 applied
	// is that acknowledgement. From a v1.13 node an outcome without a status
	// means that it did not process the daemon settings.
	"halvo.daemon.v1.NodeSettingsOutcome": {2: protoreflect.EnumNumber(daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED), 3: 0},
	// TASK-0513: without its network name a custom server would start on
	// another network than the admin chose (S-15), so the message is refused.
	"halvo.daemon.v1.ServerNetwork": {4: 0},
}

// v113Built are the fields of v113Fields and v113Dropped whose feature exists:
// a v1.13 node sends and receives them, no other node does. The task that
// builds another feature adds its fields here. TASK-0622: DeleteServerFiles and
// its outcome. TASK-0550: the tree_id of a backup and of a listed snapshot.
// TASK-0557: the crash lock window and excerpt, and the autostart after a host
// restart. TASK-0535: the time zone of a server.
// TASK-0539: the daemon settings, the node's answer to them and the values in
// force.
// TASK-0580: the swap accounting and the interface addresses of the runtime
// report, the load, the swap and the disks of the resource report. TASK-0581:
// the Docker disk usage, the image prune and the diagnostics, with their
// outcomes and the text of a bundle.
// TASK-0551: resumable backup downloads (supports_backup_exports,
// resumable_export, export_progress and export_ready) and DropBackupExport.
// TASK-0535: what the operator of a node allows (the consent fields 14 to 16
// of the runtime report) and the network name of a server in custom mode.
// TASK-0637: the settings for the exports.
// TASK-0692: the settings for remote pulls.
// TASK-0555: the startup mode, the installer's rootfs and the node's budget for
// a writable one (SPEC-0002 D72); the daemon refuses an unknown enum value.
// TASK-0556: the native stop.
// TASK-0615: GrantLinkToken (SPEC-0016 D27).
// TASK-0653: the waiting start of the server runtime report. TASK-0677: the
// mounts that the last start left out. TASK-0558: the time zone of a server, and
// that the node allows mount targets below the data directory.
// TASK-0559: the network modes host and custom: what the node allows, and the
// name of the network.
// TASK-0685: how the daemon is installed. TASK-0585: whether Docker is rootless.
// TASK-0691: the editor limit; an older node keeps 4 MiB.
// TASK-0566: the pattern condition of a config edit and config file names with
// placeholders.
var v113Built = map[protoreflect.FullName][]protoreflect.FieldNumber{
	"halvo.daemon.v1.Command":               {48, 52, 53, 54, 55, 56},
	"halvo.daemon.v1.CommandResult":         {20, 24, 25, 26},
	"halvo.daemon.v1.ConnectRequest":        {27},
	"halvo.daemon.v1.BackupOutcome":         {11},
	"halvo.daemon.v1.SnapshotInfo":          {5},
	"halvo.daemon.v1.NodeSettings":          {29, 30, 31, 32, 33, 34, 35},
	"halvo.daemon.v1.NodeSettingsOutcome":   {2, 3},
	"halvo.daemon.v1.NodeRuntimeReport":     {10, 11, 12, 13, 14, 15, 16},
	"halvo.daemon.v1.NodeResources":         {10, 11, 12, 13, 14, 15},
	"halvo.daemon.v1.HelloRequest":          {17},
	"halvo.daemon.v1.PrepareBackupDownload": {10},
	"halvo.daemon.v1.OperationEvent":        {5, 6},
	"halvo.daemon.v1.CrashPolicy":           {3, 4},
	"halvo.daemon.v1.ServerSpec":            {33, 35, 36},
	"halvo.daemon.v1.ServerNetwork":         {4},
	"halvo.daemon.v1.InstallSpec":           {5},
	"halvo.daemon.v1.SystemInfo":            {19, 20, 21},
	"halvo.daemon.v1.StopMethod":            {3},
	"halvo.daemon.v1.ServerRuntimeReport":   {9, 10},
	"halvo.daemon.v1.ConfigEdit":            {5},
	"halvo.daemon.v1.ConfigFile":            {5},
}

// v113Dropped are the v1.13 fields of TASK-0511 to TASK-0513 that ForContract
// strips with any value unless v113Built passes them: node setting overrides,
// which never refuse a snapshot (the panel reports them as node_outdated),
// resumable_export, without which the node streams the download (SPEC-0006
// D124), and the informative tree_id: a daemon rolled back from v1.13 still
// sends it from its journal, and the result of a finished backup must not be
// lost over it. Such a daemon also repeats an unacknowledged export event
// (OperationEvent 5 and 6) until the panel acknowledges it: without the
// payload the event has no effect but keeps its sequence number, so it is
// rejected and acknowledged like any other invalid event, and the lease and
// download events behind it arrive. The informative rows of the runtime and
// resource reports must not cost the rest of a report either: a node whose
// host_network_allowed, custom_networks and data_mount_targets_allowed are
// stripped counts as one that allows none of them. The crash lock window and
// excerpt, the time zone and the autostart of a server (TASK-0513) never cost
// a start: an older daemon locks after 60 s, uses the node's zone and starts
// by its crash policy, and the panel refuses to store another value for a
// server on such a node.
var v113Dropped = map[protoreflect.FullName][]protoreflect.FieldNumber{
	"halvo.daemon.v1.NodeSettings":          {29, 30, 31, 32, 33, 34, 35},
	"halvo.daemon.v1.NodeRuntimeReport":     {10, 11, 12, 13, 14, 15, 16},
	"halvo.daemon.v1.ServerRuntimeReport":   {9, 10},
	"halvo.daemon.v1.ServerSpec":            {35, 36},
	"halvo.daemon.v1.CrashPolicy":           {3, 4},
	"halvo.daemon.v1.NodeResources":         {10, 11, 12, 13, 14, 15},
	"halvo.daemon.v1.ServerResources":       {19, 20},
	"halvo.daemon.v1.PrepareBackupDownload": {10},
	"halvo.daemon.v1.BackupOutcome":         {11},
	"halvo.daemon.v1.SnapshotInfo":          {5},
	"halvo.daemon.v1.OperationEvent":        {5, 6},
}

// v113Values are the enum values TASK-0510 and TASK-0513 add to existing
// enums. A message with one of them is refused as a whole: a server in host or
// custom network mode is never sent to a node that would not isolate it
// (S-15). Never list a value here that a sequenced event can carry
// (ServerStateChanged, OperationEvent, ActivityBatch): the daemon repeats such
// an event until it is acknowledged, so refusing one blocks the link for good.
var v113Values = map[protoreflect.FullName][]protoreflect.EnumNumber{
	"halvo.daemon.v1.StopSignal": {3, 4},
	"halvo.daemon.v1.EggFeature": {6},
	"halvo.daemon.v1.NetworkMode": {
		protoreflect.EnumNumber(daemonv1.NetworkMode_NETWORK_MODE_HOST),
		protoreflect.EnumNumber(daemonv1.NetworkMode_NETWORK_MODE_CUSTOM),
	},
}

// v113ClearedValues are the v1.13 enum values whose field ForContract clears,
// keeping the rest of the message. TASK-0513: a daemon rolled back from v1.13
// may still have to deliver a port conflict; the server is offline either way,
// and the panel records no exit reason that the contract does not have.
var v113ClearedValues = map[protoreflect.FullName][]protoreflect.EnumNumber{
	"halvo.daemon.v1.ExitReason": {protoreflect.EnumNumber(daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT)},
}

// v113BuiltValues are the v113Values and v113ClearedValues whose feature
// exists, as v113Built is for fields: a v1.13 node sends and receives them, no
// other node does. The task that builds one adds it here. TASK-0535, TASK-0559:
// the network modes host and custom, and the port conflict that stops a server in
// host mode; the daemon still checks the consent of its operator at every start.
// TASK-0556: the stop signals SIGABRT and SIGKILL. TASK-0670: the Hytale sign-in
// of an egg.
var v113BuiltValues = map[protoreflect.FullName][]protoreflect.EnumNumber{
	"halvo.daemon.v1.EggFeature": {protoreflect.EnumNumber(daemonv1.EggFeature_EGG_FEATURE_HYTALE_OAUTH)},
	"halvo.daemon.v1.NetworkMode": {
		protoreflect.EnumNumber(daemonv1.NetworkMode_NETWORK_MODE_HOST),
		protoreflect.EnumNumber(daemonv1.NetworkMode_NETWORK_MODE_CUSTOM),
	},
	"halvo.daemon.v1.StopSignal": {
		protoreflect.EnumNumber(daemonv1.StopSignal_STOP_SIGNAL_SIGABRT),
		protoreflect.EnumNumber(daemonv1.StopSignal_STOP_SIGNAL_SIGKILL),
	},
	"halvo.daemon.v1.ExitReason": {protoreflect.EnumNumber(daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT)},
}

// gatedValue reports whether the values in gate hold n of enum for a node on
// contract.
func gatedValue(gate map[protoreflect.FullName][]protoreflect.EnumNumber, enum protoreflect.EnumDescriptor, n protoreflect.EnumNumber, contract string) bool {
	built := contract == infra.DeleteFilesContractVersion && slices.Contains(v113BuiltValues[enum.FullName()], n)
	return !built && slices.Contains(gate[enum.FullName()], n)
}

// ForContract returns msg as a node on contract may receive it. A v1.10
// node gets a copy with v1.11 defaults resolved to the legacy wire format.
// The v1.12 upload and SFTP fields are stripped for v1.11 and v1.10, and the
// MTU for every version below v1.13: such a daemon knows the field, but
// refuses every start while its network has another MTU (TASK-0675).
// Strip node overrides from every snapshot. Only unsupported server
// overrides or an unknown contract version refuse the message. v1.13
// fields (TASK-0510 to TASK-0513) are stripped where they keep the legacy
// meaning or are in v113Dropped, and refuse the message otherwise; an enum
// value of v113ClearedValues clears its field. Only a v1.13 node, once that
// version is negotiated, gets those of v113Built and v113BuiltValues.
func ForContract[M proto.Message](msg M, contract string) (M, bool) {
	var zero M
	if found, _ := withoutV113(msg.ProtoReflect(), contract, false); found {
		out := proto.CloneOf(msg)
		if _, ok := withoutV113(out.ProtoReflect(), contract, true); !ok {
			return zero, false
		}
		msg = out
	}
	switch contract {
	case infra.DeleteFilesContractVersion:
		if !SupportedContract(contract) {
			return zero, false
		}
		return msg, true
	case infra.UploadSFTPContractVersion:
		if nodeSettingsIn(msg).GetBridgeMtu() == 0 {
			return msg, true
		}
		out := proto.CloneOf(msg)
		nodeSettingsIn(out).BridgeMtu = 0
		return out, true
	case ContractVersion:
		settings := nodeSettingsIn(msg)
		if settings == nil || settings.UploadLimitMib == nil && settings.SftpMaxSessionsPerUserServer == nil &&
			settings.SftpMaxAuthenticatingConnectionsPerIp == nil && settings.SftpKeyOnly == nil && settings.BridgeMtu == 0 {
			return msg, true
		}
		out := proto.CloneOf(msg)
		settings = nodeSettingsIn(out)
		settings.BridgeMtu = 0
		settings.UploadLimitMib = nil
		settings.SftpMaxSessionsPerUserServer = nil
		settings.SftpMaxAuthenticatingConnectionsPerIp = nil
		settings.SftpKeyOnly = nil
		return out, true
	case PreviousContractVersion:
	default:
		return zero, false
	}
	if !msg.ProtoReflect().IsValid() {
		return msg, true
	}
	out := proto.CloneOf(msg)
	if !adaptPrevious(out.ProtoReflect()) {
		return zero, false
	}
	return out, true
}

// withoutV113 reports whether m carries a v1.13 field or enum value. A dry
// run (apply false) never changes m and stops at the first find; with apply
// it clears the v1.13 fields set to their legacy value, those of v113Dropped
// and those with a value of v113ClearedValues, and ok is false when one
// carries a meaning a node on contract does not know.
func withoutV113(m protoreflect.Message, contract string, apply bool) (found, ok bool) {
	if !m.IsValid() {
		return false, true
	}
	if contract != infra.DeleteFilesContractVersion && arrayEdits(m) {
		return true, false
	}
	ok = true
	var clear []protoreflect.FieldDescriptor
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		var f, k bool
		if contract == infra.DeleteFilesContractVersion && slices.Contains(v113Built[fd.ContainingMessage().FullName()], fd.Number()) {
			f, k = v113Within(fd, v, contract, apply)
		} else if slices.Contains(v113Dropped[fd.ContainingMessage().FullName()], fd.Number()) ||
			fd.Kind() == protoreflect.EnumKind && !fd.IsList() && gatedValue(v113ClearedValues, fd.Enum(), v.Enum(), contract) {
			f, k = true, true
			clear = append(clear, fd)
		} else if legacy, reserved := v113Fields[fd.ContainingMessage().FullName()][fd.Number()]; reserved {
			f, k = true, fd.Kind() == protoreflect.EnumKind && legacy != 0 && v.Enum() == legacy
			if k {
				clear = append(clear, fd)
			}
		} else {
			f, k = v113Within(fd, v, contract, apply)
		}
		found, ok = found || f, ok && k
		return apply && ok || !apply && !found
	})
	if apply && ok {
		for _, fd := range clear {
			m.Clear(fd)
		}
	}
	return found, ok
}

// arrayEdits reports whether m is a config file with an edit of an array
// element. No field tells it apart: a node before v1.13 takes the key as the
// name of a property and would write that instead.
func arrayEdits(m protoreflect.Message) bool {
	file, ok := m.Interface().(*daemonv1.ConfigFile)
	return ok && slices.ContainsFunc(file.GetEdits(), func(e *daemonv1.ConfigEdit) bool {
		return format.ArrayKey(treeParsers[file.GetParser()], e.GetKey())
	})
}

// treeParsers are the parsers whose keys may address array elements.
var treeParsers = map[daemonv1.ConfigParser]string{
	daemonv1.ConfigParser_CONFIG_PARSER_JSON: "json",
	daemonv1.ConfigParser_CONFIG_PARSER_YAML: "yaml",
	daemonv1.ConfigParser_CONFIG_PARSER_TOML: "toml",
}

// v113Within is withoutV113 for the value v of a field that is not itself
// reserved for v1.13, or is in v113Built.
func v113Within(fd protoreflect.FieldDescriptor, v protoreflect.Value, contract string, apply bool) (found, ok bool) {
	ok = true
	switch {
	case fd.Kind() == protoreflect.EnumKind && fd.IsList():
		for i := 0; i < v.List().Len(); i++ {
			if gatedValue(v113Values, fd.Enum(), v.List().Get(i).Enum(), contract) {
				return true, false
			}
		}
	case fd.Kind() == protoreflect.EnumKind:
		if gatedValue(v113Values, fd.Enum(), v.Enum(), contract) {
			return true, false
		}
	case fd.IsList() && fd.Message() != nil:
		for i := 0; i < v.List().Len() && (apply && ok || !apply && !found); i++ {
			f, k := withoutV113(v.List().Get(i).Message(), contract, apply)
			found, ok = found || f, ok && k
		}
	case fd.IsMap() && fd.MapValue().Message() != nil:
		v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
			f, k := withoutV113(mv.Message(), contract, apply)
			found, ok = found || f, ok && k
			return apply && ok || !apply && !found
		})
	case fd.Message() != nil && !fd.IsMap():
		return withoutV113(v.Message(), contract, apply)
	}
	return found, ok
}

// NodeSettings can travel directly or in a snapshot or command.
func nodeSettingsIn(msg proto.Message) *daemonv1.NodeSettings {
	switch msg := msg.(type) {
	case *daemonv1.NodeSettings:
		return msg
	case interface{ GetNodeSettings() *daemonv1.NodeSettings }:
		return msg.GetNodeSettings()
	case *daemonv1.ConnectResponse:
		return nodeSettingsIn(msg.GetCommand())
	case *daemonv1.Command:
		switch payload := msg.GetAction().(type) {
		case *daemonv1.Command_ApplyNodeSettings:
			return payload.ApplyNodeSettings.GetNodeSettings()
		case *daemonv1.Command_UpdateResources:
			return payload.UpdateResources.GetNodeSettings()
		}
	}
	return nil
}

func adaptPrevious(m protoreflect.Message) bool {
	if !m.IsValid() {
		return true
	}
	if !legacyContainerDefaults(m.Interface()) {
		return false
	}
	var clear []protoreflect.FieldDescriptor
	ok := true
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case slices.Contains(newerFields[fd.ContainingMessage().FullName()], fd.Number()):
			if oneof := fd.ContainingOneof(); oneof != nil && !oneof.IsSynthetic() {
				ok = false
				break
			}
			clear = append(clear, fd)
		case fd.IsList() && fd.Message() != nil:
			for i := 0; i < v.List().Len() && ok; i++ {
				ok = adaptPrevious(v.List().Get(i).Message())
			}
		case fd.IsMap() && fd.MapValue().Message() != nil:
			v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
				ok = adaptPrevious(mv.Message())
				return ok
			})
		case fd.Message() != nil && !fd.IsMap():
			ok = adaptPrevious(v.Message())
		}
		return ok
	})
	for _, fd := range clear {
		m.Clear(fd)
	}
	return ok
}

// legacyContainerDefaults keeps a v1.10 daemon on its existing behavior.
// It rejects overrides specific to a server, never a shared snapshot.
func legacyContainerDefaults(msg proto.Message) bool {
	switch m := msg.(type) {
	case *daemonv1.ServerLimits:
		if m.GetSwapMib() != 0 || !unsetOr(m.GetPids(), 512) {
			return false
		}
		// v1.10 validates the value itself. Zero does not mean inherit there.
		m.Pids = 512
	case *daemonv1.ServerSpec:
		return len(m.GetDockerLabels()) == 0 &&
			(m.TmpfsSizeMib == nil || m.GetTmpfsSizeMib() == 100) &&
			!m.GetTmpfsExec()
	}
	return true
}

func unsetOr(value, legacy uint32) bool {
	return value == 0 || value == legacy
}

// commandFor is ForContract for a command on the node's stream.
func commandFor(cmd *daemonv1.Command, contract string) (*daemonv1.Command, bool) {
	return ForContract(cmd, contract)
}

// helloNewer is what helloForContract dropped from a Hello.
type helloNewer struct {
	fields  []string // proto names, from the panel's own schema
	entries helloCommandDrops
}

// helloForContract is ForContract for a Hello. ForContract refuses a message
// with a shape newer than the contract as a whole, which would keep the node
// offline; here only the command entries that carry one and the newer fields
// of the Hello and its system info are dropped. ok is false for any other
// newer shape (none exists, TestTASK0511HelloDropsEveryNewShape) and for an
// unknown contract version. The input is never changed.
func helloForContract(req *daemonv1.HelloRequest, contract string) (*daemonv1.HelloRequest, helloNewer, bool) {
	var newer helloNewer
	if out, ok := ForContract(req, contract); ok {
		return out, newer, true
	}
	out := proto.CloneOf(req)
	newer.fields = append(clearV113(out.ProtoReflect()), clearV113(out.GetSystem().ProtoReflect())...)
	out.Commands = slices.DeleteFunc(out.GetCommands(), func(st *daemonv1.CommandStatus) bool {
		if _, ok := ForContract(st, contract); ok {
			return false
		}
		newer.entries.add(st.GetCommandId(), false)
		return true
	})
	out, ok := ForContract(out, contract)
	return out, newer, ok
}

// clearV113 clears the v113Fields of m itself, with any value, and returns
// their names in field order.
func clearV113(m protoreflect.Message) []string {
	var names []string
	if !m.IsValid() {
		return nil
	}
	reserved, fields := v113Fields[m.Descriptor().FullName()], m.Descriptor().Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		if _, ok := reserved[fd.Number()]; ok && m.Has(fd) {
			m.Clear(fd)
			names = append(names, string(fd.Name()))
		}
	}
	return names
}
