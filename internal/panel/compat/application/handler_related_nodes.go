package application

import (
	"context"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
)

// The resources of nodes, eggs and databases that other answers show as a
// relationship, with the parameters and the result that
// handler_related_servers.go describes. The native ID of a nest or a location
// is its tag (SPEC-0016 D16). applicationDatabases returns the attributes
// alone: the object around them has another name as a relationship of a server.
//
// TASK-0529 replaces this file. Until then a request for such a relationship
// answers 501.
var _ = []any{
	(*Handler).applicationNodes,
	(*Handler).applicationAllocations,
	(*Handler).applicationEggs,
	(*Handler).applicationNests,
	(*Handler).applicationLocations,
	(*Handler).applicationDatabases,
}

func (*Handler) applicationNodes(_ context.Context, _ *core.Call, _ core.Includes, _ []string) (map[string]compat.ApplicationNodeItem, error) {
	return nil, core.NotImplemented()
}

func (*Handler) applicationAllocations(_ context.Context, _ *core.Call, _ core.Includes, _ []string) (map[string]compat.ApplicationAllocationItem, error) {
	return nil, core.NotImplemented()
}

func (*Handler) applicationEggs(_ context.Context, _ *core.Call, _ core.Includes, _ []string) (map[string]compat.ApplicationEggItem, error) {
	return nil, core.NotImplemented()
}

func (*Handler) applicationNests(_ context.Context, _ *core.Call, _ core.Includes, _ []string) (map[string]compat.ApplicationNestItem, error) {
	return nil, core.NotImplemented()
}

func (*Handler) applicationLocations(_ context.Context, _ *core.Call, _ core.Includes, _ []string) (map[string]compat.ApplicationLocationItem, error) {
	return nil, core.NotImplemented()
}

func (*Handler) applicationDatabases(_ context.Context, _ *core.Call, _ core.Includes, _ []string) (map[string]compat.ApplicationDatabase, error) {
	return nil, core.NotImplemented()
}
