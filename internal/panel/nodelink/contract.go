package nodelink

import (
	"slices"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
)

// PreviousContractVersion is the previous contract minor the panel still
// accepts (SPEC-0012 D41). Panel first, nodes after.
const PreviousContractVersion = infra.PreviousContractVersion

// SupportedContractVersions are the contract versions Hello and Connect
// accept, the current one first (SPEC-0012 D41).
var SupportedContractVersions = []string{ContractVersion, PreviousContractVersion}

// SupportedContract reports whether Hello and Connect accept v.
func SupportedContract(v string) bool { return slices.Contains(SupportedContractVersions, v) }

// newerFields lists the v1.11 fields in messages already present in v1.10.
// A v1.10 node supports all of the earlier fields and enum values.
var newerFields = map[protoreflect.FullName][]protoreflect.FieldNumber{
	"halvo.daemon.v1.ServerLimits": {7},
	"halvo.daemon.v1.ServerSpec":   {30, 31, 32},
	"halvo.daemon.v1.NodeSettings": {17, 18, 19, 20, 21, 22, 23, 24},
}

// ForContract returns msg as a node on contract may receive it. A v1.10
// node gets a copy with v1.11 defaults resolved to the legacy wire format.
// A non-default v1.11 setting or unsupported version refuses the message.
func ForContract[M proto.Message](msg M, contract string) (M, bool) {
	var zero M
	switch contract {
	case ContractVersion:
		return msg, true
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
// It rejects effective changes that the older daemon cannot apply.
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
	case *daemonv1.NodeSettings:
		return unsetOr(m.GetTmpfsSizeMib(), 100) && !m.GetTmpfsExec() &&
			unsetOr(m.GetPids(), 512) && len(m.GetDnsServers()) == 0 &&
			m.GetBridgeMtu() == 0 && !m.GetChownOnStart() &&
			unsetOr(m.GetConsoleLinesPerSecond(), 2000) &&
			unsetOr(m.GetConsoleBacklogLines(), 500)
	}
	return true
}

func unsetOr(value, legacy uint32) bool {
	return value == 0 || value == legacy
}

// helloSettings keeps a v1.10 node connected so it can still receive an
// update. The node settings view reports the omitted fields as unapplied.
func helloSettings(s *daemonv1.NodeSettings, contract string) *daemonv1.NodeSettings {
	if contract != PreviousContractVersion || s == nil {
		return s
	}
	out := proto.CloneOf(s)
	m := out.ProtoReflect()
	fields := m.Descriptor().Fields()
	for _, number := range newerFields[m.Descriptor().FullName()] {
		m.Clear(fields.ByNumber(number))
	}
	return out
}

// commandFor is ForContract for a command on the node's stream.
func commandFor(cmd *daemonv1.Command, contract string) (*daemonv1.Command, bool) {
	return ForContract(cmd, contract)
}
