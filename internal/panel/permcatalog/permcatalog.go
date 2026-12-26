// Package permcatalog serves the permission catalog of
// contracts/permissions.yaml to API clients (TASK-0540). It reads the
// generated gen/permissions, so the answer cannot drift from the keys the
// panel enforces, and holds no grants of any user.
package permcatalog

import (
	"net/http"
	"slices"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
)

// Handlers serves the catalog operation.
type Handlers struct{}

// New returns the handler group.
func New() *Handlers { return &Handlers{} }

// ListPermissions returns every permission of the catalog. Any
// authenticated caller may read it (x-halvo-permission: none).
func (h *Handlers) ListPermissions(w http.ResponseWriter, _ *http.Request) {
	jsonbody.Write(w, http.StatusOK, Catalog())
}

// Catalog is the generated catalog in its wire form, sorted by key.
func Catalog() openapi.PermissionCatalog {
	keys := permissions.All()
	var out openapi.PermissionCatalog
	out.Permissions = slices.Grow(out.Permissions, len(keys))[:len(keys)]
	for i, key := range keys {
		d, _ := permissions.Describe(key)
		p := &out.Permissions[i]
		p.Key, p.Group, p.Action = string(d.Key), d.Group, d.Action
		p.Scope, p.NodeScoped = openapi.PermissionCatalogPermissionsScope(d.Scope), d.NodeScoped
		p.DescriptionEn, p.DescriptionDe = d.DescriptionEN, d.DescriptionDE
		// Never nil: the contract requires arrays, not null.
		p.GrantableTo = make([]openapi.PermissionCatalogPermissionsGrantableTo, len(d.GrantableTo))
		for j, target := range d.GrantableTo {
			p.GrantableTo[j] = openapi.PermissionCatalogPermissionsGrantableTo(target)
		}
		p.Implies = make([]string, len(d.Implies))
		for j, implied := range d.Implies {
			p.Implies[j] = string(implied)
		}
	}
	return out
}
