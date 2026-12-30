package link

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/enroll"
)

// The panel is updated before its nodes (SPEC-0012 D41), so a daemon meets an
// older panel only after a rollback of the panel, or when it was installed by
// hand. Such a panel refuses the Hello with the daemon's own version. The daemon
// then says it again with enroll.PreviousContractVersion and sends nothing that
// is newer, so the node stays online and its servers keep running. Every new
// session starts with the newest version again.

// sinceV113 are the fields that v1.13 added to what a daemon sends. An older
// panel does not know them, or refuses the message over them.
var sinceV113 = map[protoreflect.FullName][]protoreflect.FieldNumber{
	"halvo.daemon.v1.BackupOutcome":       {11},
	"halvo.daemon.v1.CommandResult":       {20, 21, 22, 23, 24, 25, 26},
	"halvo.daemon.v1.ConnectRequest":      {27},
	"halvo.daemon.v1.HelloRequest":        {16, 17},
	"halvo.daemon.v1.NodeResources":       {10, 11, 12, 13, 14, 15},
	"halvo.daemon.v1.NodeRuntimeReport":   {10, 11, 12, 13, 14, 15, 16},
	"halvo.daemon.v1.NodeSettingsOutcome": {2, 3},
	"halvo.daemon.v1.OperationEvent":      {5, 6},
	"halvo.daemon.v1.ServerResources":     {19, 20},
	"halvo.daemon.v1.ServerRuntimeReport": {9, 10},
	"halvo.daemon.v1.SnapshotInfo":        {5},
	"halvo.daemon.v1.SystemInfo":          {19, 20, 21, 22},
}

// codesSinceV113 are the error codes that came with v1.13. An older panel does not
// have them in its catalog: it refuses the result, ends the stream, and the
// daemon would send the same result again with every Hello.
var codesSinceV113 = []apierrors.Code{
	apierrors.AvatarInvalid,
	apierrors.DaemonAddressUnavailable,
	apierrors.DaemonPortInUse,
	apierrors.DaemonSettingOutOfRange,
	apierrors.DaemonTimezoneUnknown,
	apierrors.IntegrationDisabled,
	apierrors.IntegrationFailed,
	apierrors.IntegrationNotConfigured,
	apierrors.NetworkModeUnavailable,
	apierrors.OperationPending,
	apierrors.PreviewStale,
	apierrors.StoragePoolCapacityExceeded,
	apierrors.TransferSharedUnavailable,
}

// Contract is the NodeLink version of the current session, and "" while there is
// none: only an accepted Hello tells what the panel speaks, and between two
// sessions the panel can be updated or rolled back.
func (c *Client) Contract() string {
	if v := c.contract.Load(); v != nil {
		return *v
	}
	return ""
}

// withBlock gives node settings of a panel on contract an empty daemon block when
// they have none: from v1.13 on both mean the same, every setting at its local
// value or default. An older panel does not know the block. Without one it says
// nothing about these settings, and so do settings of a panel whose version is
// not known.
func withBlock(s *daemonv1.NodeSettings, contract string) *daemonv1.NodeSettings {
	if s != nil && s.Daemon == nil && contract == enroll.ContractVersion {
		s.Daemon = &daemonv1.DaemonSettings{}
	}
	return s
}

// commandFrom is withBlock for the commands that carry node settings. The journal
// keeps them as they are here, for a resume after a restart.
func commandFrom(command *daemonv1.Command, contract string) *daemonv1.Command {
	withBlock(command.GetApplyNodeSettings().GetNodeSettings(), contract)
	withBlock(command.GetUpdateResources().GetNodeSettings(), contract)
	return command
}

// hello says Hello with the newest version, and with the previous one to a panel
// that does not know it.
func (c *Client) hello(ctx context.Context, request *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
	var refused error
	for _, version := range []string{enroll.ContractVersion, enroll.PreviousContractVersion} {
		said, _ := toPanel(request, version)
		said.ContractVersion = version
		auth, err := c.authenticated(ctx) // an assertion is good for one call
		if err != nil {
			return nil, err
		}
		response, err := c.unary.Hello(auth, said)
		if err == nil {
			c.speak(version)
			return response, nil
		}
		if !unknownContract(err) {
			return nil, err
		}
		refused = err
	}
	return nil, refused
}

// speak takes note of the version of the session, and logs a change since the
// last one.
func (c *Client) speak(version string) {
	c.contract.Store(&version)
	before := cmp.Or(c.lastContract, enroll.ContractVersion)
	c.lastContract = version
	if before == version {
		return
	}
	if version == enroll.ContractVersion {
		c.logger().Info("the panel speaks the daemon's NodeLink version again", "contract_version", version)
		return
	}
	c.logger().Warn("the panel speaks an older NodeLink version than this daemon; update the panel", "contract_version", version, "daemon_contract_version", enroll.ContractVersion)
}

// unknownContract reports that the panel refused a Hello for its version. The
// panel names the versions it accepts; the first word of that text has been the
// same since the first release.
func unknownContract(err error) bool {
	ce, ok := errors.AsType[*connect.Error](err)
	return ok && ce.IsRemote() && ce.Code() == connect.CodeFailedPrecondition && strings.HasPrefix(ce.Message(), "contract_version ")
}

// toPanel returns msg as a panel on contract may get it. ok is false when
// nothing is left to send. msg itself is never changed.
func toPanel[M proto.Message](msg M, contract string) (out M, ok bool) {
	if contract == enroll.ContractVersion || !newer(msg.ProtoReflect(), false) {
		return msg, true
	}
	out = proto.CloneOf(msg)
	newer(out.ProtoReflect(), true)
	request, isRequest := any(out).(*daemonv1.ConnectRequest)
	return out, !isRequest || request.GetMsg() != nil
}

// newer reports whether m, or a message in it, has something of v1.13, and
// clears it with clear. A code of v1.13 becomes the general one; the log of the
// daemon has the real one.
//
// A sequenced event keeps its place without its content: the panel acknowledges
// it like any other event it cannot use, and the ones behind it arrive.
func newer(m protoreflect.Message, clear bool) (found bool) {
	var drop []protoreflect.FieldDescriptor
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case slices.Contains(sinceV113[fd.ContainingMessage().FullName()], fd.Number()),
			fd.Kind() == protoreflect.EnumKind && !fd.IsList() && fd.Enum() == daemonv1.ExitReason(0).Descriptor() &&
				v.Enum() == daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT.Number():
			found, drop = true, append(drop, fd)
		case fd.Name() == "error_code" && slices.Contains(codesSinceV113, apierrors.Code(v.String())):
			if found = true; clear {
				m.Set(fd, protoreflect.ValueOfString(string(apierrors.RuntimeFailed)))
			}
		case fd.IsMap():
			if fd.MapValue().Message() != nil {
				v.Map().Range(func(_ protoreflect.MapKey, v protoreflect.Value) bool {
					found = newer(v.Message(), clear) || found
					return true
				})
			}
		case fd.IsList() && fd.Message() != nil:
			for i := range v.List().Len() {
				found = newer(v.List().Get(i).Message(), clear) || found
			}
		case !fd.IsList() && fd.Message() != nil:
			found = newer(v.Message(), clear) || found
		}
		return clear || !found
	})
	if clear {
		for _, fd := range drop {
			m.Clear(fd)
		}
	}
	return found
}
