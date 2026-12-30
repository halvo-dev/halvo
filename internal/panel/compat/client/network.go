package client

import (
	"cmp"
	"context"
	"slices"
	"strconv"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// ListAllocations is C50, GET /api/client/servers/{server}/network/allocations:
// in the order of the numbers.
func (h *Handler) ListAllocations(ctx context.Context, call *core.Call) (core.Reply, error) {
	list, err := h.Servers.ListAllocations(ctx, call.Subject, call.Server.ID)
	if err != nil {
		return core.Reply{}, err
	}
	nativeIDs := make([]string, 0, len(list))
	for _, a := range list {
		nativeIDs = append(nativeIDs, a.ID)
	}
	numbers, err := h.Identity.Assign(ctx, identity.Allocation, nativeIDs...)
	if err != nil {
		return core.Reply{}, err
	}
	out := compat.ClientAllocationList{Data: []compat.ClientAllocationItem{}}
	for _, a := range list {
		out.Data = append(out.Data, allocationItem(a, numbers[a.ID]))
	}
	slices.SortFunc(out.Data, func(a, b compat.ClientAllocationItem) int { return cmp.Compare(a.Attributes.ID, b.Attributes.ID) })
	return core.Reply{Body: out}, nil
}

// CreateAllocation is C51, POST /api/client/servers/{server}/network/allocations.
func (h *Handler) CreateAllocation(ctx context.Context, call *core.Call) (core.Reply, error) {
	var added servers.AllocationView
	_, err := h.Servers.AddAllocation(ctx, call.Subject, call.Server.ID, nil, func(a servers.AllocationView) ([]byte, error) {
		added = a
		return nil, nil
	})
	return h.allocation(ctx, added, err)
}

// UpdateAllocationNotes is C52, POST /api/client/servers/{server}/network/allocations/{allocation}.
func (h *Handler) UpdateAllocationNotes(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, func(in compat.AllocationNotesRequest) []core.Invalid {
		if notes, ok := in.Notes.Get(); ok && !infra.ValidText(notes, infra.MaxNotesRunes) {
			return invalid("notes")
		}
		return nil
	})
	if err != nil {
		return core.Reply{}, err
	}
	nativeID, err := h.allocationOf(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	var notes *string
	if text, ok := in.Notes.Get(); ok {
		notes = &text
	}
	changed, err := h.Servers.UpdateAllocationNotes(ctx, call.Subject, call.Server.ID, nativeID, notes)
	return h.allocation(ctx, changed, err)
}

// SetPrimaryAllocation is C53, POST /api/client/servers/{server}/network/allocations/{allocation}/primary.
func (h *Handler) SetPrimaryAllocation(ctx context.Context, call *core.Call) (core.Reply, error) {
	nativeID, err := h.allocationOf(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	changed, err := h.Servers.SetPrimary(ctx, call.Subject, call.Server.ID, nativeID)
	return h.allocation(ctx, changed, err)
}

// DeleteAllocation is C54, DELETE /api/client/servers/{server}/network/allocations/{allocation}.
func (h *Handler) DeleteAllocation(ctx context.Context, call *core.Call) (core.Reply, error) {
	nativeID, err := h.allocationOf(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	err = h.Servers.RemoveAllocation(ctx, call.Subject, call.Server.ID, nativeID)
	if problem.CodeOf(err) == apierrors.Conflict {
		// The one conflict without a code of its own. The server of the call
		// may be older than the primary address.
		err = core.Fail(err, compat.ConditionAllocationIsPrimary, compat.ErrorValues{})
	}
	return core.Reply{}, err
}

// allocationOf is the native ID of the allocation that the path names. The
// native service decides whether it is one of the server.
func (h *Handler) allocationOf(ctx context.Context, call *core.Call) (string, error) {
	return h.nativeID(ctx, identity.Allocation, call.Params["allocation"])
}

// allocation is the answer with one allocation, or err.
func (h *Handler) allocation(ctx context.Context, a servers.AllocationView, err error) (core.Reply, error) {
	if err != nil {
		return core.Reply{}, err
	}
	numbers, err := h.Identity.Assign(ctx, identity.Allocation, a.ID)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: allocationItem(a, numbers[a.ID])}, nil
}

func allocationItem(a servers.AllocationView, id identity.ID) compat.ClientAllocationItem {
	return compat.ClientAllocationItem{Attributes: compat.ClientAllocation{
		ID: id.Number, IP: a.IP, IPAlias: a.Alias, Port: int64(a.Port), Notes: a.Notes, IsDefault: a.Primary,
	}}
}

// nativeID is the native ID behind a number in a path. A number that nothing
// has is not found, as natively.
func (h *Handler) nativeID(ctx context.Context, kind identity.Kind, number string) (string, error) {
	n, err := strconv.ParseInt(number, 10, 64)
	if err != nil {
		return "", problem.New(apierrors.NotFound, "")
	}
	id, ok, err := h.Identity.NativeID(ctx, kind, n)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", problem.New(apierrors.NotFound, "")
	}
	return id, nil
}

// invalid is the refusal of a field for a rule that only Halvo has.
func invalid(field string) []core.Invalid {
	return []core.Invalid{{Field: field, Rule: string(apierrors.ValidationFailed), Detail: "The " + field + " is invalid."}}
}
