package application

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/secret"
)

// What an account has as long as nobody chose anything.
const (
	defaultLanguage = "en"
	defaultTimezone = "UTC"
)

// userLanguages are the languages of an account.
var userLanguages = []string{"en", "de"}

// ListUsers is A01.
func (h *Handler) ListUsers(ctx context.Context, call *core.Call) (core.Reply, error) {
	uuids := map[string]string{}
	all, err := core.Walk(ctx, func(ctx context.Context, cursor string) ([]string, string, error) {
		page, next, err := h.AdminUsers.Index(ctx, call.Subject, cursor, admin.MaxUserIndex)
		var out []string
		for _, u := range page {
			uuid, err := identity.UUID(u.ID)
			if err != nil {
				return nil, "", err
			}
			if partial(call, "email", u.Email) && partial(call, "username", u.Username) && partial(call, "uuid", uuid) && partial(call, "external_id", text(u.ExternalID)) {
				out, uuids[u.ID] = append(out, u.ID), uuid
			}
		}
		return out, next, err
	})
	if err != nil {
		return core.Reply{}, err
	}
	page, meta, err := h.pageByNumber(ctx, call, identity.User, all, uuids)
	if err != nil {
		return core.Reply{}, err
	}
	items, err := h.applicationUsers(ctx, call, call.Query.Include, page)
	return core.Reply{Body: compat.ApplicationUserPage{Data: inOrder(items, page), Meta: meta}}, err
}

// pageByNumber returns the page of a list that is sorted by id and uuid.
func (h *Handler) pageByNumber(ctx context.Context, call *core.Call, kind identity.Kind, nativeIDs []string, uuids map[string]string) ([]string, compat.PaginationMeta, error) {
	numbers, err := h.Identity.Assign(ctx, kind, nativeIDs...)
	if err != nil {
		return nil, compat.PaginationMeta{}, err
	}
	number := func(id string) int64 { return numbers[id].Number }
	return core.Paginate(ctx, call, nativeIDs, number, map[string]func(a, b string) int{
		"id":   func(a, b string) int { return cmp.Compare(number(a), number(b)) },
		"uuid": func(a, b string) int { return cmp.Compare(uuids[a], uuids[b]) },
	})
}

// GetUser is A02.
func (h *Handler) GetUser(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.User, "user")
	if err != nil {
		return core.Reply{}, err
	}
	return h.user(ctx, call, id)
}

// GetUserByExternalID is A03. A text that no external ID can be is one that no
// user has.
func (h *Handler) GetUserByExternalID(ctx context.Context, call *core.Call) (core.Reply, error) {
	externalID := call.Params["external_id"]
	if !auth.ValidUserExternalID(externalID) {
		return core.Reply{}, errNotFound
	}
	user, err := h.AdminUsers.GetByExternalID(ctx, call.Subject, externalID)
	if err != nil {
		return core.Reply{}, err
	}
	return h.user(ctx, call, user.ID)
}

func (h *Handler) user(ctx context.Context, call *core.Call, id string) (core.Reply, error) {
	item, err := h.userItem(ctx, call, id)
	return core.Reply{Body: item}, err
}

func (h *Handler) userItem(ctx context.Context, call *core.Call, id string) (compat.ApplicationUserItem, error) {
	items, err := h.applicationUsers(ctx, call, call.Query.Include, []string{id})
	if err != nil {
		return compat.ApplicationUserItem{}, err
	}
	item, ok := items[id]
	if !ok {
		return compat.ApplicationUserItem{}, errNotFound
	}
	return item, nil
}

// CreateUser is A04. Without a password the native service sends the mail to
// set up the account.
func (h *Handler) CreateUser(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := h.decodeUser(ctx, call, "")
	if err != nil {
		return core.Reply{}, err
	}
	preferences, err := accountOf(ctx, call, admin.UserRecord{}, in)
	if err != nil {
		return core.Reply{}, err
	}
	created, err := h.AdminUsers.Create(ctx, adminActor(ctx, call), call.Subject, admin.NewAccount{
		Username: in.Username.Value, Email: in.Email.Value, Password: password(in), AdminIdentityUpdate: identityUpdate(in),
	}, nil)
	if err == nil && preferences != nil {
		_, err = h.AdminUsers.SetPreferences(ctx, adminActor(ctx, call), call.Subject, created.ID, *preferences)
	}
	if err != nil {
		return core.Reply{}, h.refusedUser(ctx, call, "", in, err)
	}
	item, err := h.userItem(ctx, call, created.ID)
	if err != nil {
		return core.Reply{}, err
	}
	meta, err := h.resource(ctx, call, item.Attributes.ID)
	return core.Reply{Body: compat.ApplicationUserCreated{Attributes: item.Attributes, Meta: meta}}, err
}

// UpdateUser is A05. It changes the fields that the request has; an external ID
// of null removes it.
func (h *Handler) UpdateUser(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.User, "user")
	if err != nil {
		return core.Reply{}, err
	}
	stored, err := h.AdminUsers.Records(ctx, call.Subject, []string{id})
	if err != nil {
		return core.Reply{}, err
	}
	if _, ok := stored[id]; !ok {
		return core.Reply{}, errNotFound
	}
	in, err := h.decodeUser(ctx, call, id)
	if err != nil {
		return core.Reply{}, err
	}
	preferences, err := accountOf(ctx, call, stored[id], in)
	if err != nil {
		return core.Reply{}, err
	}
	username, email := in.Username.Value, in.Email.Value // both are required
	_, err = h.AdminUsers.Update(ctx, adminActor(ctx, call), call.Subject, id, admin.Update{
		Username: &username, Email: &email, Password: password(in), AdminIdentityUpdate: identityUpdate(in),
	})
	if err == nil && preferences != nil {
		_, err = h.AdminUsers.SetPreferences(ctx, adminActor(ctx, call), call.Subject, id, *preferences)
	}
	if err != nil {
		return core.Reply{}, h.refusedUser(ctx, call, id, in, err)
	}
	return h.user(ctx, call, id)
}

// DeleteUser is A08.
func (h *Handler) DeleteUser(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.User, "user")
	if err != nil {
		return core.Reply{}, err
	}
	if err := h.AdminUsers.Delete(ctx, adminActor(ctx, call), call.Subject, id); err != nil {
		return core.Reply{}, err
	}
	h.retire(ctx, identity.User, id)
	return core.Reply{}, nil
}

// adminActor is the key as the actor of the native account services.
func adminActor(ctx context.Context, call *core.Call) auth.AdminActor {
	client := authz.ClientFrom(ctx)
	return auth.KeyAdmin(call.Key, auth.Client{IP: client.IP, UserAgent: client.UserAgent})
}

// decodeUser reads a user for userID, "" for a new one. The native service
// says of a name that is taken only that one is; the answer names the fields.
func (h *Handler) decodeUser(ctx context.Context, call *core.Call, userID string) (compat.UserRequest, error) {
	var failed error
	in, err := core.Decode(call, func(in compat.UserRequest) (taken []core.Invalid) {
		taken, failed = h.takenNames(ctx, call, userID, in)
		return taken
	})
	return in, firstError(failed, err)
}

// takenNames refuses the names that a user other than userID has.
func (h *Handler) takenNames(ctx context.Context, call *core.Call, userID string, in compat.UserRequest) ([]core.Invalid, error) {
	taken, err := h.AdminUsers.TakenBy(ctx, call.Subject, userID, in.Username.Value, in.Email.Value, identityUpdate(in).ExternalID)
	var out []core.Invalid
	for _, f := range []struct {
		name  string
		taken bool
	}{{"email", taken.Email}, {"external_id", taken.ExternalID}, {"username", taken.Username}} {
		if f.taken {
			out = append(out, takenValue(f.name))
		}
	}
	return out, err
}

// refusedUser names the fields of a refused user. A conflict is a name that
// another request took after decodeUser looked at it.
func (h *Handler) refusedUser(ctx context.Context, call *core.Call, userID string, in compat.UserRequest, err error) error {
	if problem.CodeOf(err) == apierrors.Conflict {
		if taken, failed := h.takenNames(ctx, call, userID, in); failed != nil || len(taken) > 0 {
			return firstError(failed, core.Refuse(taken...))
		}
	}
	return core.RefuseField(err, nil)
}

// takenValue refuses a value that another entity has.
func takenValue(field string) core.Invalid {
	return core.Invalid{Field: field, Rule: "unique", Detail: "The " + readable(field) + " has already been taken."}
}

// unknownValue refuses a value that is none of the known ones.
func unknownValue(field string) core.Invalid {
	return core.Invalid{Field: field, Rule: "in", Detail: "The selected " + readable(field) + " is invalid."}
}

// readable is a field as the upstream texts name it.
func readable(field string) string { return strings.ReplaceAll(field, "_", " ") }

func password(in compat.UserRequest) *secret.Secret {
	sent, ok := in.Password.Get()
	if !ok {
		return nil
	}
	return new(secret.New(sent.Reveal()))
}

func identityUpdate(in compat.UserRequest) auth.AdminIdentityUpdate {
	return auth.AdminIdentityUpdate{
		ExternalIDSet: in.ExternalID.Set, ExternalID: sent(in.ExternalID),
		IsManagedExternally: sent(in.IsManagedExternally), FirstName: sent(in.FirstName), LastName: sent(in.LastName),
	}
}

// sent is the value of a field, nil without one.
func sent[T any](field compat.Optional[T]) *T {
	value, ok := field.Get()
	if !ok {
		return nil
	}
	return &value
}

// accountOf checks what a key cannot simply set, before anything is written.
// The root flag never changes through a key (SPEC-0016 D34). The language and
// the time zone have a native permission of their own, which is part of the
// write of users. A key can have the other part alone; then a value that is not
// the stored one is refused, and one that is needs no change. The result is the
// change, nil without one.
func accountOf(ctx context.Context, call *core.Call, stored admin.UserRecord, in compat.UserRequest) (*auth.AdminPreferences, error) {
	if root, ok := in.RootAdmin.Get(); ok && root != stored.RootAdmin {
		return nil, problem.New(apierrors.Forbidden, "")
	}
	change := auth.AdminPreferences{Language: sent(in.Language), Timezone: sent(in.Timezone)}
	if change.Language != nil && *change.Language == languageOf(stored) {
		change.Language = nil
	}
	if change.Timezone != nil && *change.Timezone == cmp.Or(text(stored.Timezone), defaultTimezone) {
		change.Timezone = nil
	}
	if change == (auth.AdminPreferences{}) {
		return nil, nil
	}
	if err := call.Require(ctx, permissions.AdminUsersPreferences); err != nil {
		return nil, err
	}
	var invalid []core.Invalid
	if change.Language != nil && !slices.Contains(userLanguages, *change.Language) {
		invalid = append(invalid, unknownValue("language"))
	}
	if change.Timezone != nil && !auth.ValidTimezone(*change.Timezone) {
		invalid = append(invalid, unknownValue("timezone"))
	}
	if len(invalid) > 0 {
		return nil, core.Refuse(invalid...)
	}
	return &change, nil
}

func languageOf(u admin.UserRecord) string { return cmp.Or(text(u.Language), defaultLanguage) }

// applicationUsers are users as the relationship of other answers; see Handler
// for the parameters.
func (h *Handler) applicationUsers(ctx context.Context, call *core.Call, next core.Includes, nativeIDs []string) (map[string]compat.ApplicationUserItem, error) {
	nativeIDs = distinct(nativeIDs)
	numbers, err := h.Identity.Assign(ctx, identity.User, nativeIDs...)
	if err != nil {
		return nil, err
	}
	out := make(map[string]compat.ApplicationUserItem, len(nativeIDs))
	for chunk := range slices.Chunk(nativeIDs, admin.MaxUserRecords) {
		records, err := h.AdminUsers.Records(ctx, call.Subject, chunk)
		if err != nil {
			return nil, err
		}
		owned := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationServerList, error) {
			return h.serversOf(ctx, call, next, keys(records))
		})
		roles := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationRoleList, error) {
			return h.rolesOf(ctx, call, next, records)
		})
		for id, u := range records {
			uuid, err := identity.UUID(id)
			if err != nil {
				return nil, err
			}
			user := compat.ApplicationUser{
				ID: numbers[id].Number, UUID: uuid, ExternalID: u.ExternalID, Username: u.Username, Email: u.Email, FirstName: u.FirstName, LastName: u.LastName,
				Language: languageOf(u), RootAdmin: u.RootAdmin, TwoFactor: u.MFAEnabled, TwoFactorEnabled: u.MFAEnabled,
				IsManagedExternally: u.IsManagedExternally, CreatedAt: u.CreatedAt, UpdatedAt: u.CreatedAt,
			}
			var relations compat.ApplicationUserRelationships
			var errServers, errRoles error
			relations.Servers, errServers = core.Relate(ctx, next, "servers", one(owned, id))
			relations.Roles, errRoles = core.Relate(ctx, next, "roles", one(roles, id))
			if err := errors.Join(errServers, errRoles); err != nil {
				return nil, err
			}
			if relations != (compat.ApplicationUserRelationships{}) {
				user.Relationships = &relations
			}
			out[id] = compat.ApplicationUserItem{Attributes: user}
		}
	}
	return out, nil
}

// serversOf returns the servers that each of the users owns.
func (h *Handler) serversOf(ctx context.Context, call *core.Call, next core.Includes, userIDs []string) (map[string]compat.ApplicationServerList, error) {
	groups := make(map[string][]string, len(userIDs))
	for _, id := range userIDs {
		groups[id] = nil
	}
	list, err := core.Walk(ctx, func(ctx context.Context, cursor string) ([]servers.AdminIndexItem, string, error) {
		page, next, err := h.Servers.AdminIndex(ctx, call.Subject, servers.AdminIndexQuery{After: cursor, Limit: servers.MaxAdminIndex, Owners: userIDs})
		if err == nil {
			err = core.CountItems[compat.ApplicationServerItem](call, len(page)) // each of them is in the answer
		}
		return page, next, err
	})
	if err != nil {
		return nil, err
	}
	for _, s := range list {
		groups[s.OwnerID] = append(groups[s.OwnerID], s.ID)
	}
	return h.serverLists(ctx, call, next, groups)
}
