package application

import (
	"context"
	"strconv"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
)

// AllocationsByID is what an answer about servers gets of their allocations.
func (h *Handler) AllocationsByID(ctx context.Context, call *core.Call, nativeIDs ...string) (map[string]compat.ApplicationAllocationItem, error) {
	return h.applicationAllocations(ctx, call, call.Query.Include, nativeIDs)
}

// PickAllocations is pick for n allocations that are all there.
func PickAllocations(call *core.Call, n int) error {
	items, nativeIDs := map[string]compat.ApplicationAllocationItem{}, make([]string, n)
	for i := range nativeIDs {
		nativeIDs[i] = strconv.Itoa(i)
		items[nativeIDs[i]] = compat.ApplicationAllocationItem{}
	}
	_, err := pick(call, items, nativeIDs, func(compat.ApplicationAllocationItem) int64 { return 0 })
	return err
}
