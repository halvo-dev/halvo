// Package application answers the routes under /api/application of
// Pterodactyl and Pelican (SPEC-0016). It calls the native services with the
// grants of the key and gives their results the upstream shape; it decides
// nothing about permissions itself (D8).
package application

import "github.com/halvo/halvo/internal/panel/compat/core"

// Handler answers the application routes.
//
// A resource that other answers show as a relationship has a method, such as
// applicationUsers, with the parameters
//
//	(ctx context.Context, call *core.Call, next core.Includes, nativeIDs []string)
//
// that returns the items by native ID. An ID that is not there is missing in
// the map. It is called in the load function of core.Relate, which has checked
// the permission of the relationship; next is what that function got, the
// relationships of the items themselves (include=servers.user).
type Handler struct {
	Unimplemented
	*core.Services
}

// New returns the handler over the native services.
func New(services *core.Services) *Handler { return &Handler{Services: services} }
