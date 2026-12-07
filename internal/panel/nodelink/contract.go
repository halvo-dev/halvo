package nodelink

import (
	"slices"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
)

// PreviousContractVersion is the previous contract minor the panel still
// accepts (SPEC-0012 D41, docs/architecture/02 § Versioning): panel first,
// nodes after. A node on it connects and receives only the commands and
// fields its contract knows.
const PreviousContractVersion = infra.PreviousContractVersion

// SupportedContractVersions are the contract versions Hello and Connect
// accept, the current one first (SPEC-0012 D41).
var SupportedContractVersions = []string{ContractVersion, PreviousContractVersion}

// SupportedContract reports whether Hello and Connect accept v.
func SupportedContract(v string) bool { return slices.Contains(SupportedContractVersions, v) }

// newerFields are the fields that the current contract (v1.10: SPEC-0014
// D55) added to messages that already existed in the previous minor
// (v1.9: SPEC-0011 D39, SPEC-0012 D41, SPEC-0013), by message and field
// number: a previous-minor (v1.9) node knows none of them (SPEC-0014 D56).
// TestNewerFieldsMatchTheV19Baseline derives the same set from the frozen
// v1.9 baseline (tools/gen/breaking-spec0013) and the current descriptors,
// so a later amendment cannot be forgotten here. When the panel's own
// contract moves past v1.10, the previous minor becomes v1.10 and this
// table is re-derived against a v1.10 baseline. Messages that are new
// after v1.9 are reachable only through these fields.
var newerFields = map[protoreflect.FullName][]protoreflect.FieldNumber{
	"halvo.daemon.v1.BackupOutcome": {9, 10}, // G4/G5 walk-through T-K06 (entry ceiling)
	// TASK-0415: panel profile commands (SPEC-0006 D122); a v1.9 node gets
	// none, and the profile writer skips it (D123, health hint
	// profile_daemon_outdated) instead of sending and timing out.
	// TASK-0450 (SPEC-0015 D38): CompareBackup and its result; a v1.9 node
	// knows neither and gets feature_unavailable from the panel (D38).
	"halvo.daemon.v1.Command":         {45, 46, 47},
	"halvo.daemon.v1.CommandResult":   {19},
	"halvo.daemon.v1.ConnectRequest":  {25, 26},
	"halvo.daemon.v1.NodeResources":   {8, 9},
	"halvo.daemon.v1.NodeSettings":    {15, 16},
	"halvo.daemon.v1.HelloRequest":    {15},
	"halvo.daemon.v1.ServerResources": {17, 18},
	"halvo.daemon.v1.ServerSpec":      {27, 28, 29},
	// TASK-0240: the firewall check's manager and ports; only nodes send it.
	"halvo.daemon.v1.NodeCheck": {3, 4},
}

// newerEnumValues are the values that the current contract added to enums
// that already existed in the previous minor (SPEC-0014 D58: the ini, xml
// and toml config parsers); TestNewerEnumValuesMatchTheV19Baseline derives
// them like newerFields. A list element that carries one is dropped for a
// previous-minor node (a v1.9 node gets no ini/xml/toml config file, D56),
// a singular field holding one is cleared.
var newerEnumValues = map[protoreflect.FullName][]protoreflect.EnumNumber{
	"halvo.daemon.v1.ConfigParser": {5, 6, 7},
	// SPEC-0012 D54: the runtime advisory check; only nodes send it.
	// TASK-0240: the firewall check; only nodes send it.
	"halvo.daemon.v1.NodeCheckId": {8, 9},
}

func newerField(fd protoreflect.FieldDescriptor) bool {
	return slices.Contains(newerFields[fd.ContainingMessage().FullName()], fd.Number())
}

func newerEnumValue(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
	return fd.Kind() == protoreflect.EnumKind && !fd.IsList() && !fd.IsMap() &&
		slices.Contains(newerEnumValues[fd.Enum().FullName()], v.Enum())
}

// carriesNewerEnumValue reports whether m holds a newer enum value in one
// of its own singular fields.
func carriesNewerEnumValue(m protoreflect.Message) bool {
	found := false
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		found = newerEnumValue(fd, v)
		return !found
	})
	return found
}

// ForContract returns msg as a node on contract may receive it: unchanged
// for the current contract, and for the previous minor a copy without the
// fields that minor does not know. ok is false when msg cannot be expressed
// in that contract at all (a command whose action is newer, such as
// UpdateDaemon to a v1.8 node, D41) or the contract is not supported; the
// caller then sends nothing.
func ForContract[M proto.Message](msg M, contract string) (M, bool) {
	var zero M
	switch contract {
	case ContractVersion:
		return msg, true
	case PreviousContractVersion:
	default:
		return zero, false
	}
	m := msg.ProtoReflect()
	if !m.IsValid() {
		return msg, true
	}
	// A message whose set oneof member is newer than the contract carries
	// nothing the node could act on.
	for i := 0; i < m.Descriptor().Oneofs().Len(); i++ {
		if fd := m.WhichOneof(m.Descriptor().Oneofs().Get(i)); fd != nil && newerField(fd) {
			return zero, false
		}
	}
	out, ok := proto.Clone(msg).(M)
	if !ok {
		return zero, false
	}
	stripNewer(out.ProtoReflect())
	return out, true
}

// stripNewer clears every newer field in m and its sub-messages, drops
// list elements that carry a newer enum value and clears singular fields
// holding one.
func stripNewer(m protoreflect.Message) {
	var clear []protoreflect.FieldDescriptor
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case newerField(fd), newerEnumValue(fd, v):
			clear = append(clear, fd)
		case fd.IsList() && fd.Kind() == protoreflect.EnumKind:
			l := v.List()
			kept := 0
			for i := 0; i < l.Len(); i++ {
				if e := l.Get(i); !slices.Contains(newerEnumValues[fd.Enum().FullName()], e.Enum()) {
					l.Set(kept, e)
					kept++
				}
			}
			l.Truncate(kept)
		case fd.IsList() && fd.Message() != nil:
			l := v.List()
			kept := 0
			for i := 0; i < l.Len(); i++ {
				e := l.Get(i)
				if carriesNewerEnumValue(e.Message()) {
					continue
				}
				stripNewer(e.Message())
				l.Set(kept, e)
				kept++
			}
			l.Truncate(kept)
		case fd.IsMap() && fd.MapValue().Message() != nil:
			v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
				stripNewer(mv.Message())
				return true
			})
		case fd.Message() != nil && !fd.IsList() && !fd.IsMap():
			stripNewer(v.Message())
		}
		return true
	})
	for _, fd := range clear {
		m.Clear(fd)
	}
}

// commandFor is ForContract for a command on the node's stream.
func commandFor(cmd *daemonv1.Command, contract string) (*daemonv1.Command, bool) {
	return ForContract(cmd, contract)
}
