package client

import (
	"context"
	"slices"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
)

// ListPermissions is C02, GET /api/client/permissions: the names of the
// subuser permissions, for Pterodactyl clients with Halvo's descriptions.
func (h *Handler) ListPermissions(_ context.Context, call *core.Call) (core.Reply, error) {
	out := compat.SystemPermissions{PermissionsPterodactyl: map[string]compat.SystemPermissionGroup{}}
	for _, group := range compat.SubuserGroups() {
		keys := map[string]string{}
		for _, p := range group.Permissions {
			if !p.Dialects.Has(call.Dialect) {
				continue
			}
			description, _ := permissions.Describe(p.Native)
			keys[p.Name] = description.DescriptionEN
			out.PermissionsPelican = append(out.PermissionsPelican, group.Name+"."+p.Name)
		}
		if len(keys) > 0 {
			out.PermissionsPterodactyl[group.Name] = compat.SystemPermissionGroup{Description: group.Description, Keys: keys}
		}
	}
	return core.Reply{Body: compat.SystemPermissionsItem{Attributes: out}}, nil
}

// permissionNames are the names that the clients have for native permissions,
// in the order of the groups; Pelican lists them by name. A native permission
// without a name is absent, and a name without a native permission is there
// for every user of a server (contracts/openapi/compat/permissions.yaml).
func permissionNames(d compat.Dialect, held []permissions.Permission) []string {
	out := []string{}
	for _, group := range compat.SubuserGroups() {
		for _, p := range group.Permissions {
			if p.Dialects.Has(d) && (p.Native == "" || slices.Contains(held, p.Native)) {
				out = append(out, group.Name+"."+p.Name)
			}
		}
	}
	if d == compat.Pelican {
		slices.Sort(out)
	}
	return out
}

// GetAccount is C03, GET /api/client/account: the account of the key's user.
// It says nothing about factors, sessions or keys: 2fa_enabled is always
// false.
func (h *Handler) GetAccount(ctx context.Context, call *core.Call) (core.Reply, error) {
	account, err := h.Auth.Account(ctx, call.Key.User.ID)
	if err != nil {
		return core.Reply{}, err
	}
	numbers, err := h.Identity.Assign(ctx, identity.User, account.ID)
	if err != nil {
		return core.Reply{}, err
	}
	uuid, err := identity.UUID(account.ID)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: compat.ClientAccountItem{Attributes: compat.ClientAccount{
		ID: numbers[account.ID].Number, UUID: uuid, Admin: account.RootAdmin, RootAdmin: account.RootAdmin,
		Username: account.Username, Email: account.Email, FirstName: account.FirstName, LastName: account.LastName, Language: account.Language,
		CreatedAt: account.CreatedAt, UpdatedAt: account.CreatedAt,
	}}}, nil
}

// keyUser is the user of the key as another resource shows them. Halvo has no
// time of the last change of an account.
func (h *Handler) keyUser(ctx context.Context, call *core.Call) (compat.ClientUserItem, error) {
	account, err := h.Auth.Account(ctx, call.Key.User.ID)
	if err != nil {
		return compat.ClientUserItem{}, err
	}
	uuid, err := identity.UUID(account.ID)
	if err != nil {
		return compat.ClientUserItem{}, err
	}
	identifier, err := userIdentifier(account.ID)
	if err != nil {
		return compat.ClientUserItem{}, err
	}
	return compat.ClientUserItem{Attributes: compat.ClientUser{
		UUID: uuid, Identifier: identifier, Username: account.Username, Email: account.Email, Language: account.Language,
		CreatedAt: account.CreatedAt, UpdatedAt: account.CreatedAt,
	}}, nil
}

// userIdentifier is the identifier of a user or a membership: user_ and its
// UUID in base32 (D15).
func userIdentifier(nativeID string) (string, error) {
	server, err := identity.ServerIdentifier(nativeID)
	return "user_" + strings.TrimPrefix(server, "serv_"), err
}
