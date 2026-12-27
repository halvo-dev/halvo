package servers

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Port holds (SPEC-0005 D44, D59, D60, D66). An allocation is free only
// without a desired holder and without a hold. A start command creates
// pending holds for every desired allocation of its server in the
// transaction that queues it; a matching successful result makes them
// running; only a terminal or fenced owning command, the offline event of
// the holding container or a Hello whose applied_ports show no binding
// (for a hold whose command is terminal) releases one. Ports are never
// offered while an unconfirmed start may still bind them.

// executable reports whether a command may still run: the panel has it
// pending, sent or accepted (D66; a Hello that lists it open keeps it
// accepted).
func executable(status string) bool {
	return status == StatusPending || status == StatusSent || status == StatusAccepted
}

// commandStates reads the status of the commands of the given holds.
func commandStates(ctx context.Context, tx pgx.Tx, nodeID string, holds []infra.Allocation) (map[string]store.CommandStatesRow, error) {
	var cmdIDs []string
	for _, a := range holds {
		if a.Hold != nil && a.Hold.CommandID != nil {
			cmdIDs = append(cmdIDs, *a.Hold.CommandID)
		}
	}
	out := map[string]store.CommandStatesRow{}
	if len(cmdIDs) == 0 {
		return out, nil
	}
	rows, err := store.New(tx).CommandStates(ctx, store.CommandStatesParams{Ids: cmdIDs, NodeID: nodeID})
	if err != nil {
		return nil, dbErr("command states", err)
	}
	for _, r := range rows {
		out[r.ID] = r
	}
	return out, nil
}

func (s *Service) holdExecutable(h *infra.Hold, states map[string]store.CommandStatesRow) bool {
	if h == nil || h.CommandID == nil {
		return false
	}
	st, ok := states[*h.CommandID]
	return ok && executable(st.Status)
}

// lockServerAllocations locks the desired allocations of a server (ID
// order) inside a transaction that holds the node row; the set cannot
// change while the node row is held (lock order, allocations.go).
func (s *Service) lockServerAllocations(ctx context.Context, tx pgx.Tx, serverID string) ([]infra.Allocation, error) {
	allocs, err := s.Infra.ServerAllocations(ctx, tx, serverID)
	if err != nil {
		return nil, err
	}
	idList := make([]string, 0, len(allocs))
	for _, a := range allocs {
		idList = append(idList, a.ID)
	}
	if _, err := s.Infra.LockAllocations(ctx, tx, idList); err != nil {
		return nil, err
	}
	return s.Infra.ServerAllocations(ctx, tx, serverID)
}

// createStartHolds creates or refreshes a pending hold, tied to the start
// command and its generation, for every desired allocation of srv (D59),
// and stores the command's port-set hash (D60, D70). The caller holds the
// node row and has locked allocs (lockServerAllocations) before the server
// row. The node's committed count does not grow: every desired allocation
// is counted already (D68). A hold of the previous container keeps its
// container ID, so a failed start reverts it instead of freeing a port a
// running container may still bind.
func (s *Service) createStartHolds(ctx context.Context, tx pgx.Tx, srv Server, allocs []infra.Allocation, cmdID string) error {
	hash := PortSetHash(Bindings(srv, allocs))
	if err := store.New(tx).SetCommandPortSet(ctx, store.SetCommandPortSetParams{ID: cmdID, PortSetSha256: &hash}); err != nil {
		return dbErr("command port set", err)
	}
	gen := srv.Generation
	for _, a := range allocs {
		var prev *string
		if a.Hold != nil && a.Hold.ServerID == srv.ID {
			prev = a.Hold.ContainerID
		}
		if err := s.Infra.SetHold(ctx, tx, a.ID, &infra.Hold{ServerID: srv.ID, State: infra.HoldPending,
			CommandID: &cmdID, ContainerID: prev, Generation: &gen}); err != nil {
			return dbErr("pending hold", err)
		}
	}
	return nil
}

// cmdHolds locks and returns the allocations held under one command.
func (s *Service) cmdHolds(ctx context.Context, tx pgx.Tx, serverID, cmdID string) ([]infra.Allocation, error) {
	held, err := s.Infra.HeldBy(ctx, tx, serverID)
	if err != nil {
		return nil, err
	}
	var mine []string
	for _, a := range held {
		if a.Hold.CommandID != nil && *a.Hold.CommandID == cmdID {
			mine = append(mine, a.ID)
		}
	}
	if len(mine) == 0 {
		return nil, nil
	}
	locked, err := s.Infra.LockAllocations(ctx, tx, mine)
	if err != nil {
		return nil, err
	}
	out := make([]infra.Allocation, 0, len(locked))
	for _, id := range mine {
		if a, ok := locked[id]; ok && a.Hold != nil && a.Hold.CommandID != nil && *a.Hold.CommandID == cmdID {
			out = append(out, a)
		}
	}
	return out, nil
}

// startSucceeded applies a successful start result to its holds (D59,
// D60): with a matching generation and port-set hash and a container ID,
// pending holds become running and releasing ones keep the container;
// otherwise the holds stay as they are (conservative) until a Hello
// settles them. A result for holds that no longer belong to the command is
// ignored (stale).
func (s *Service) startSucceeded(ctx context.Context, tx pgx.Tx, cmd store.LockCommandRow, o *daemonv1.StartOutcome) error {
	holds, err := s.cmdHolds(ctx, tx, cmd.ServerID, cmd.ID)
	if err != nil {
		return err
	}
	st, err := store.New(tx).CommandStates(ctx, store.CommandStatesParams{Ids: []string{cmd.ID}, NodeID: cmd.NodeID})
	if err != nil {
		return dbErr("command state", err)
	}
	if len(holds) == 0 {
		if len(st) == 1 && st[0].PortSetSha256 != nil && *st[0].PortSetSha256 != emptyPortSet {
			// D59: its holds were released (lost, expired) or replaced by a
			// later start; the result binds nothing any more.
			s.Logger.WarnContext(ctx, "stale start result ignored", "command_id", cmd.ID, "server_id", cmd.ServerID)
		}
		return nil
	}
	ref := o.GetAppliedPortSet()
	container := o.GetApplied().GetContainerId()
	match := ref != nil && len(st) == 1 && st[0].PortSetSha256 != nil && *st[0].PortSetSha256 == ref.GetSha256() &&
		ref.GetGeneration() == uint64(cmd.Generation) && container != "" && len(container) <= 128 //nolint:gosec // generation >= 1
	if !match {
		s.Logger.WarnContext(ctx, "start result port set does not match its holds; kept until the next Hello",
			"command_id", cmd.ID, "server_id", cmd.ServerID)
		return nil
	}
	for _, a := range holds {
		h := *a.Hold
		h.ContainerID = &container
		if h.State == infra.HoldPending {
			h.State = infra.HoldRunning
		}
		if err := s.Infra.SetHold(ctx, tx, a.ID, &h); err != nil {
			return dbErr("running hold", err)
		}
	}
	return nil
}

// startTerminated releases the holds of a start command that failed,
// expired before acceptance or was lost (D66): a hold that still names a
// previous container reverts to it (that container may still bind the
// port), every other one is freed.
func (s *Service) startTerminated(ctx context.Context, tx pgx.Tx, cmd store.LockCommandRow) error {
	holds, err := s.cmdHolds(ctx, tx, cmd.ServerID, cmd.ID)
	if err != nil {
		return err
	}
	for _, a := range holds {
		var next *infra.Hold
		if a.Hold.ContainerID != nil {
			state := infra.HoldRunning
			if a.Hold.State == infra.HoldReleasing {
				state = infra.HoldReleasing
			}
			next = &infra.Hold{ServerID: a.Hold.ServerID, State: state, ContainerID: a.Hold.ContainerID}
		}
		if err := s.Infra.SetHold(ctx, tx, a.ID, next); err != nil {
			return dbErr("release hold", err)
		}
	}
	return nil
}

// holdsOffline applies the offline event of a server's container (D44,
// D59): running holds and holds of terminal commands are released; holds
// of an executable start stay (its container may not exist yet) and forget
// the gone container. The caller holds the node row.
func (s *Service) holdsOffline(ctx context.Context, tx pgx.Tx, nodeID, serverID string) error {
	held, err := s.Infra.HeldBy(ctx, tx, serverID)
	if err != nil || len(held) == 0 {
		return err
	}
	idList := make([]string, 0, len(held))
	for _, a := range held {
		idList = append(idList, a.ID)
	}
	locked, err := s.Infra.LockAllocations(ctx, tx, idList)
	if err != nil {
		return err
	}
	rows := make([]infra.Allocation, 0, len(locked))
	for _, id := range idList {
		// SPEC-0011 D2, D36: a transfer hold belongs to the transfer engine,
		// never to a container.
		if a, ok := locked[id]; ok && a.Hold != nil && a.Hold.ServerID == serverID && !a.Hold.Transfer() {
			rows = append(rows, a)
		}
	}
	states, err := commandStates(ctx, tx, nodeID, rows)
	if err != nil {
		return err
	}
	for _, a := range rows {
		var next *infra.Hold
		if a.Hold.State != infra.HoldRunning && s.holdExecutable(a.Hold, states) {
			h := *a.Hold
			h.ContainerID = nil
			next = &h
		}
		if err := s.Infra.SetHold(ctx, tx, a.ID, next); err != nil {
			return dbErr("offline hold", err)
		}
	}
	return nil
}

// ValidateAppliedPorts checks HelloRequest.applied_ports without state
// (S-07, D60): at most 100 entries of at most 100 bindings, at most 4 000
// bindings in total, literal canonical addresses and ports 1024–65535.
func ValidateAppliedPorts(entries []*daemonv1.ServerPorts) error {
	if len(entries) > MaxHelloAppliedPorts {
		return ErrInvalidMessage
	}
	total := 0
	for _, e := range entries {
		if len(e.GetPorts()) > infra.MaxAllocationsPerServer || len(e.GetContainerId()) > 128 {
			return ErrInvalidMessage
		}
		if e.GetContainerId() == "" && len(e.GetPorts()) > 0 {
			return ErrInvalidMessage
		}
		total += len(e.GetPorts())
		for _, b := range e.GetPorts() {
			ip, ok := CanonicalIP(b.GetHostIp())
			if !ok || ip != b.GetHostIp() || b.GetHostPort() < infra.MinAllocationPort || b.GetHostPort() > infra.MaxAllocationPort ||
				b.GetContainerPort() < 1 || b.GetContainerPort() > 65535 {
				return ErrInvalidMessage
			}
		}
	}
	if total > infra.MaxPortBindingsPerNode {
		return ErrInvalidMessage
	}
	return nil
}

// emptyPortSet is the D70 hash of the empty binding set.
const emptyPortSet = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// MaxHelloAppliedPorts bounds HelloRequest.applied_ports (one per known
// server, D60).
const MaxHelloAppliedPorts = 100

// ApplyAppliedPorts applies HelloRequest.applied_ports, the only port list,
// authoritative per server (D44, D60, D66), after the Hello's command
// entries in the same transaction (which holds the node row, its UPDATE).
// For every server of the node (a server without an entry has no
// container): a binding of the current container makes its allocation's
// hold running (or keeps a pending or releasing one with that container);
// a hold without a binding is released only when its command is terminal.
// Entries for another node's servers and duplicate entries are dropped
// (S-04); a binding of an allocation held by another server is kept as it
// is and logged. unknown are the servers whose entry the caller discarded as
// malformed: their container may still bind its ports, so the holds of such a
// server stay as they are unless another entry names it.
func (s *Service) ApplyAppliedPorts(ctx context.Context, tx pgx.Tx, nodeID string, entries []*daemonv1.ServerPorts, unknown []string) error {
	own, err := store.New(tx).ServersOfNode(ctx, nodeID)
	if err != nil {
		return dbErr("servers of node", err)
	}
	ownSet := map[string]bool{}
	for _, id := range own {
		ownSet[id] = true
	}
	type report struct {
		container string
		bound     map[infra.AddrPort]bool
	}
	reports := map[string]report{}
	var at []infra.AddrPort
	for _, e := range entries {
		id := e.GetServerId()
		switch {
		case !ids.Valid(ids.Server, id):
			s.Logger.WarnContext(ctx, "Hello applied_ports with a malformed server ID dropped", "node_id", nodeID)
			continue
		case !ownSet[id]:
			s.Logger.WarnContext(ctx, "Hello applied_ports for a server of another node dropped", "node_id", nodeID, "server_id", id)
			continue
		}
		if _, dup := reports[id]; dup {
			s.Logger.WarnContext(ctx, "duplicate Hello applied_ports entry dropped", "node_id", nodeID, "server_id", id)
			continue
		}
		r := report{container: e.GetContainerId(), bound: map[infra.AddrPort]bool{}}
		for _, b := range e.GetPorts() {
			ap := infra.AddrPort{IP: b.GetHostIp(), Port: int32(b.GetHostPort())} //nolint:gosec // validated ≤ 65535
			r.bound[ap] = true
			at = append(at, ap)
		}
		reports[id] = r
	}
	holds, err := s.Infra.NodeHolds(ctx, tx, nodeID)
	if err != nil {
		return err
	}
	bindings, err := s.Infra.AllocationsAt(ctx, tx, nodeID, at)
	if err != nil {
		return err
	}
	lockIDs := make([]string, 0, len(holds)+len(bindings))
	for _, a := range holds {
		if a.Hold.Transfer() {
			continue // SPEC-0011 D2, D36: owned by the transfer engine
		}
		lockIDs = append(lockIDs, a.ID)
	}
	for _, a := range bindings {
		lockIDs = append(lockIDs, a.ID)
	}
	locked, err := s.Infra.LockAllocations(ctx, tx, lockIDs)
	if err != nil {
		return err
	}
	var current []infra.Allocation
	for _, a := range locked {
		if a.Hold != nil {
			current = append(current, a)
		}
	}
	states, err := commandStates(ctx, tx, nodeID, current)
	if err != nil {
		return err
	}
	after := map[string]*infra.Hold{} // the hold each processed allocation has now
	for _, id := range lockIDs {
		a, ok := locked[id]
		if !ok || a.Hold == nil || a.Hold.Transfer() {
			continue
		}
		delete(locked, id) // handled once
		r, reported := reports[a.Hold.ServerID]
		if !reported && slices.Contains(unknown, a.Hold.ServerID) {
			continue
		}
		bound := r.container != "" && r.bound[infra.AddrPort{IP: a.IP, Port: a.Port}]
		h := *a.Hold
		var next *infra.Hold
		switch {
		case s.holdExecutable(a.Hold, states):
			// D66: a snapshot proves nothing about a start that may still
			// create its container.
			h.ContainerID = nil
			if bound {
				h.ContainerID = &r.container
			}
			next = &h
		case bound:
			h.ContainerID = &r.container
			if h.State == infra.HoldPending {
				h.State = infra.HoldRunning
			}
			next = &h
		}
		if r.container != "" && bound {
			delete(r.bound, infra.AddrPort{IP: a.IP, Port: a.Port})
		}
		if err := s.Infra.SetHold(ctx, tx, a.ID, next); err != nil {
			return dbErr("hello hold", err)
		}
		after[a.ID] = next
	}
	// Bindings of the current containers without a hold of their server.
	for srvID, r := range reports {
		for ap := range r.bound {
			a, ok := bindings[ap]
			if h, done := after[a.ID]; ok && done {
				a.Hold = h
			}
			switch {
			case !ok:
				s.Logger.WarnContext(ctx, "Hello binding without an allocation", "node_id", nodeID, "server_id", srvID, "ip", ap.IP, "port", ap.Port)
			case a.Hold != nil && a.Hold.ServerID != srvID:
				s.Logger.WarnContext(ctx, "Hello binding of an allocation held by another server kept as is",
					"node_id", nodeID, "server_id", srvID, "allocation_id", a.ID)
			case a.Hold == nil:
				c := r.container
				if err := s.Infra.SetHold(ctx, tx, a.ID, &infra.Hold{ServerID: srvID, State: infra.HoldRunning, ContainerID: &c}); err != nil {
					return dbErr("hello running hold", err)
				}
			}
		}
	}
	return nil
}

// errStartUnresolved: another start or restart of the server may still
// bind its ports (D59, D66); one unresolved start at a time keeps every
// hold tied to exactly one command.
var errStartUnresolved = problem.New(apierrors.ServerBusy, "A start or restart of the server is still unresolved; retry when it has finished.")

// checkNoUnresolvedStart refuses a start or restart while another start or
// restart of the server is executable (pending, sent, accepted) or a hold of
// the server still belongs to a start whose outcome is unknown (lost, D66).
// The caller holds the node row FOR SHARE, the server's allocations and the
// server row FOR UPDATE, so two starts are serialized here.
func (s *Service) checkNoUnresolvedStart(ctx context.Context, tx pgx.Tx, srv Server) error {
	open, err := store.New(tx).OpenStartCommands(ctx, srv.ID)
	if err != nil {
		return dbErr("open starts", err)
	}
	if open > 0 {
		return errStartUnresolved
	}
	held, err := s.Infra.HeldBy(ctx, tx, srv.ID)
	if err != nil {
		return err
	}
	states, err := commandStates(ctx, tx, srv.NodeID, held)
	if err != nil {
		return err
	}
	for _, a := range held {
		// A failed or expired start releases or reverts its holds at once
		// (startTerminated); a hold that still names a failed command
		// belongs to a lost start without an authoritative outcome.
		if a.Hold.CommandID != nil && states[*a.Hold.CommandID].Status == StatusFailed {
			return errStartUnresolved
		}
	}
	return nil
}

// holdsForStart locks the server's allocations and creates the pending
// holds of a start command; used by Power for start and restart.
func (s *Service) holdsForStart(ctx context.Context, tx pgx.Tx, srv Server, allocs []infra.Allocation, cmdID string) error {
	if err := s.createStartHolds(ctx, tx, srv, allocs, cmdID); err != nil {
		return fmt.Errorf("servers: start holds: %w", err)
	}
	return nil
}
