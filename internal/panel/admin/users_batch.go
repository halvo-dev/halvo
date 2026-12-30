package admin

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/admin/store"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
)

// Reads of many users at once for the compatible application API (SPEC-0016
// D34, TASK-0528).

// MaxUserRecords and MaxUserIndex bound one call of Records and of Index.
const (
	MaxUserRecords = 100
	MaxUserIndex   = 1000
)

// UserRecord is a user with the language and the time zone of their account,
// nil without a choice.
type UserRecord struct {
	User
	Language, Timezone *string
}

// Records returns the users with these IDs (admin.users.read) in a fixed
// number of statements. An unknown ID is left out.
func (u *Users) Records(ctx context.Context, subj authz.Subject, userIDs []string) (map[string]UserRecord, error) {
	if err := u.requireRead(ctx, subj); err != nil {
		return nil, err
	}
	if len(userIDs) > MaxUserRecords {
		return nil, fmt.Errorf("admin: %d users in one read, at most %d", len(userIDs), MaxUserRecords)
	}
	rows, err := u.Pool.Query(ctx, `SELECT u.id, u.username, u.email, u.email_verified, u.root_admin, u.suspended_at, u.setup_pending,
	u.password_hash IS NOT NULL, u.created_at, u.external_id, u.is_managed_externally, u.first_name, u.last_name,
	EXISTS (SELECT 1 FROM auth.totp_factors f WHERE f.user_id = u.id) OR EXISTS (SELECT 1 FROM auth.email_mfa f WHERE f.user_id = u.id)
		OR EXISTS (SELECT 1 FROM auth.passkeys f WHERE f.user_id = u.id),
	p.language, p.timezone
FROM auth.users u LEFT JOIN auth.account_preferences p ON p.user_id = u.id WHERE u.id = ANY($1::text[])`, userIDs)
	if err != nil {
		return nil, fmt.Errorf("admin: user records: %w", err)
	}
	out := make(map[string]UserRecord, len(userIDs))
	var r UserRecord
	if _, err := pgx.ForEachRow(rows, []any{
		&r.ID, &r.Username, &r.Email, &r.EmailVerified, &r.RootAdmin, &r.SuspendedAt, &r.SetupPending, &r.HasPassword, &r.CreatedAt,
		&r.ExternalID, &r.IsManagedExternally, &r.FirstName, &r.LastName, &r.MFAEnabled, &r.Language, &r.Timezone,
	}, func() error {
		out[r.ID] = r
		return nil
	}); err != nil {
		return nil, fmt.Errorf("admin: user records: %w", err)
	}
	roles, err := u.rolesOf(ctx, store.New(u.Pool), userIDs)
	if err != nil {
		return nil, err
	}
	for id, r := range out {
		r.Roles = roles[id]
		out[id] = r
	}
	return out, nil
}

// UserIndexItem is what a list of all users is filtered by.
type UserIndexItem struct {
	ID, Username, Email string
	ExternalID          *string
}

// Index returns a page of all users (admin.users.read), ordered by ID. next is
// the ID to continue after, "" on the last page.
func (u *Users) Index(ctx context.Context, subj authz.Subject, after string, limit int) (list []UserIndexItem, next string, err error) {
	if err := u.requireRead(ctx, subj); err != nil {
		return nil, "", err
	}
	limit = min(max(limit, 1), MaxUserIndex)
	rows, err := u.Pool.Query(ctx, `SELECT id, username, email, external_id FROM auth.users WHERE id > $1 ORDER BY id LIMIT $2`, after, limit+1)
	if err != nil {
		return nil, "", fmt.Errorf("admin: user index: %w", err)
	}
	if list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[UserIndexItem]); err != nil {
		return nil, "", fmt.Errorf("admin: user index: %w", err)
	}
	if len(list) > limit {
		list = list[:limit]
		next = list[limit-1].ID
	}
	return list, next, nil
}

// Taken are the names of a new account that another one has.
type Taken struct{ Username, Email, ExternalID bool }

// Any reports whether a name is taken.
func (t Taken) Any() bool { return t.Username || t.Email || t.ExternalID }

// TakenBy reports which of the names the accounts other than userID ("" for a
// new account) have; "" and nil are not looked up. It explains the conflict of
// Create and Update, which name no field, and needs admin.users.manage as they
// do.
func (u *Users) TakenBy(ctx context.Context, subj authz.Subject, userID, username, email string, externalID *string) (Taken, error) {
	if err := adminCheck(u.Authz.CheckAdminNode(ctx, subj, permissions.AdminUsersManage, "")); err != nil {
		return Taken{}, err
	}
	qs := store.New(u.Pool)
	var out Taken
	for _, c := range []struct {
		name  string
		taken *bool
	}{{username, &out.Username}, {email, &out.Email}} {
		if c.name = auth.NormalizeIdentifier(c.name); c.name == "" {
			continue
		}
		var err error
		if *c.taken, err = qs.IdentifierTaken(ctx, store.IdentifierTakenParams{ID: userID, Identifier: c.name}); err != nil {
			return Taken{}, fmt.Errorf("admin: identifier: %w", err)
		}
	}
	if externalID != nil {
		var err error
		if out.ExternalID, err = qs.UserExternalIDTaken(ctx, store.UserExternalIDTakenParams{ID: userID, ExternalID: externalID}); err != nil {
			return Taken{}, fmt.Errorf("admin: external ID: %w", err)
		}
	}
	return out, nil
}
