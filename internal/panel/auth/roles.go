package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// The auth side of admin roles (SPEC-0010 D6, D25; SPEC-0009 D58;
// TASK-0091). authz.Roles writes the role tables; it locks and revokes the
// affected accounts through these two methods, so auth.users stays written
// only by this package (01 §4).
//
// Lock order (D58; rootguard.go): a role transaction locks its auth.users
// rows first, as one set in ascending ID (LockUsersForRoles), then the role
// rows and assignments, and revokes (RevokeUsers) with the revocation log
// head last. It takes no login-method lock.

// ErrRoleUserGone answers a role change whose locked set lost an account
// (deleted concurrently).
var ErrRoleUserGone = errors.New("auth: a user of the role change is gone")

// LockUsersForRoles locks the users FOR UPDATE in ascending ID order in tx
// and returns each one's current root flag; a user that does not exist is
// absent from the result. It must be the first auth.users lock of tx.
func (s *Service) LockUsersForRoles(ctx context.Context, tx pgx.Tx, userIDs []string) (map[string]bool, error) {
	ids := slices.Clone(userIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	rows, err := store.New(tx).LockUsersForUpdate(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("auth: lock users: %w", err)
	}
	out := make(map[string]bool, len(rows))
	for _, r := range rows {
		out[r.ID] = r.RootAdmin
	}
	return out, nil
}

// RevokeUsers bumps auth_version of every user in tx and records a
// SPEC-0003 user revocation for each (SPEC-0010 D6, S-03): panel sessions
// log in again under the new grants and MFA coverage (SPEC-0009 D40),
// data-path tokens end. The caller holds the users' rows
// (LockUsersForRoles). Without a wired revoker it fails closed.
func (s *Service) RevokeUsers(ctx context.Context, tx pgx.Tx, userIDs []string) error {
	if s.revoker == nil {
		return errors.New("auth: no revoker wired; refusing a role change without revocation")
	}
	ids := slices.Clone(userIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	q := store.New(tx)
	versions := make([]int64, len(ids))
	for i, id := range ids {
		v, err := q.BumpAuthVersion(ctx, id)
		if err != nil {
			if db.IsNoRows(err) {
				return ErrRoleUserGone
			}
			return fmt.Errorf("auth: bump auth_version: %w", err)
		}
		versions[i] = v
	}
	for i, id := range ids {
		if err := s.revoker.RevokeUser(ctx, tx, id, versions[i]); err != nil {
			return fmt.Errorf("auth: revoke user: %w", err)
		}
	}
	return nil
}
