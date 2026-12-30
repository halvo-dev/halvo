package application

import (
	"context"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
)

// The resources of users and servers that other answers show as a
// relationship. Every such function has the parameters
//
//	(ctx context.Context, call *core.Call, next core.Includes, nativeIDs []string)
//
// and returns the items by native ID. An ID that is not there is missing in
// the map. It is called in the load function of core.Relate, which has checked
// the permission of the relationship; next is what that function got, the
// relationships of the items themselves (include=servers.user).
//
// TASK-0528 replaces this file. Until then a request for such a relationship
// answers 501.
var _ = []any{
	(*Handler).applicationServers,
	(*Handler).applicationUsers,
}

func (*Handler) applicationServers(_ context.Context, _ *core.Call, _ core.Includes, _ []string) (map[string]compat.ApplicationServerItem, error) {
	return nil, core.NotImplemented()
}

func (*Handler) applicationUsers(_ context.Context, _ *core.Call, _ core.Includes, _ []string) (map[string]compat.ApplicationUserItem, error) {
	return nil, core.NotImplemented()
}
