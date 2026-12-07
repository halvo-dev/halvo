package revocation

import (
	"context"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Journal is the RevokeSessions command journal (internal/daemon/store).
type Journal interface {
	AcceptRevocation(ctx context.Context, c *store.Command, expires time.Time) (*store.Command, bool, error)
	OpenRevocations(ctx context.Context) ([]*store.Command, error)
}

// Action is the journal action of RevokeSessions commands.
const Action = "revoke_sessions"

// FromProto converts and validates a log entry (seq required).
func FromProto(e *daemonv1.RevocationEntry) (store.RevocationEntry, error) {
	out, err := entryFromProto(e)
	if err != nil {
		return out, err
	}
	return out, Validate(out, false)
}

func entryFromProto(e *daemonv1.RevocationEntry) (store.RevocationEntry, error) {
	if e == nil {
		return store.RevocationEntry{}, errInvalid
	}
	out := store.RevocationEntry{Seq: e.GetSeq()}
	switch t := e.GetTarget().(type) {
	case *daemonv1.RevocationEntry_User:
		if t.User == nil || !ids.Valid(ids.User, t.User.GetUserId()) {
			return out, errInvalid
		}
		out.UserID, out.AuthVersion = t.User.GetUserId(), t.User.GetAuthVersion()
	case *daemonv1.RevocationEntry_Server:
		if t.Server == nil || !ids.Valid(ids.Server, t.Server.GetServerId()) {
			return out, errInvalid
		}
		out.ServerID, out.GrantGeneration = t.Server.GetServerId(), t.Server.GetGrantGeneration()
	default:
		return out, errInvalid
	}
	return out, nil
}

// IsRevocation reports whether a command carries RevokeSessions.
func IsRevocation(c *daemonv1.Command) bool {
	_, ok := c.GetAction().(*daemonv1.Command_RevokeSessions)
	return ok
}

// Submitter handles RevokeSessions commands of the NodeLink stream.
type Submitter struct {
	Authority *Authority
	Journal   Journal
}

// Record validates a RevokeSessions command and returns its journal record.
// Only a malformed command is refused (validation_failed); a valid one is
// never refused, also not after its expires_at: versions only grow, so a
// late apply is always safe (review B1).
func Record(c *daemonv1.Command) (*store.Command, error) {
	if c == nil || proto.Size(c) > 1<<20 || !ids.Valid(ids.Command, c.GetCommandId()) {
		return nil, runtime.Failure("validation_failed")
	}
	action, ok := c.GetAction().(*daemonv1.Command_RevokeSessions)
	if !ok || action.RevokeSessions == nil {
		return nil, runtime.Failure("validation_failed")
	}
	entry, err := FromProto(action.RevokeSessions.GetRevocation())
	if err != nil {
		return nil, runtime.Failure("validation_failed")
	}
	now := time.Now()
	return &store.Command{ID: c.GetCommandId(), ServerID: entry.ServerID, Action: Action, ReceivedAt: now, ExecutionDeadline: now.Add(10 * time.Second),
		Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, Revocation: &entry}, nil
}

// Submit applies one RevokeSessions command: the journal record and the
// watermark raise share one transaction, then sessions are scanned. A
// duplicate is answered from the journal.
func (s *Submitter) Submit(ctx context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	rec, err := Record(c)
	if err != nil {
		return nil, err
	}
	records, err := s.Authority.ApplyCommands(ctx, []*store.Command{rec})
	if err != nil {
		return nil, err
	}
	return Result(records[0]), nil
}

func (s *Submitter) apply(ctx context.Context, c *store.Command) error {
	if c.Revocation == nil {
		return runtime.Failure("validation_failed")
	}
	c.Phase = "done"
	c.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
	c.CompletedAt = time.Now()
	return s.Authority.Apply(ctx, []store.RevocationEntry{*c.Revocation}, 0, c)
}

// Resume applies every accepted RevokeSessions command whose effect was not
// committed before a crash.
func (s *Submitter) Resume(ctx context.Context) error {
	open, err := s.Journal.OpenRevocations(ctx)
	if err != nil {
		return err
	}
	for _, c := range open {
		if err = s.apply(ctx, c); err != nil {
			return err
		}
	}
	return nil
}

// Result is the CommandResult of a journaled RevokeSessions command.
func Result(c *store.Command) *daemonv1.ConnectRequest {
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: &daemonv1.CommandResult{CommandId: c.ID, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, CompletedAt: timestamppb.New(c.CompletedAt)}}}
}

// Batch converts and validates the revocations of a HelloResponse.
func Batch(entries []*daemonv1.RevocationEntry) ([]store.RevocationEntry, error) {
	out := make([]store.RevocationEntry, 0, len(entries))
	for _, e := range entries {
		v, err := FromProto(e)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	SortEntries(out)
	return out, nil
}

// SnapshotPage converts and validates one GetRevocationSnapshot page.
func SnapshotPage(p *daemonv1.GetRevocationSnapshotResponse) ([]store.RevocationEntry, error) {
	out := make([]store.RevocationEntry, 0, len(p.GetUsers())+len(p.GetServers()))
	for _, u := range p.GetUsers() {
		e := store.RevocationEntry{UserID: u.GetUserId(), AuthVersion: u.GetAuthVersion()}
		if !ids.Valid(ids.User, e.UserID) || Validate(e, true) != nil {
			return nil, errInvalid
		}
		out = append(out, e)
	}
	for _, v := range p.GetServers() {
		e := store.RevocationEntry{ServerID: v.GetServerId(), GrantGeneration: v.GetGrantGeneration()}
		if !ids.Valid(ids.Server, e.ServerID) || Validate(e, true) != nil {
			return nil, errInvalid
		}
		out = append(out, e)
	}
	return out, nil
}
