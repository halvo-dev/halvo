package authz

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/halvo/halvo/internal/panel/authz/store"
)

// The role side of auth.Admin's dominance rule (TASK-0155, SPEC-0010 D25,
// D27, D50, D52): app.go adapts these to auth.AdminRoles.

// UserRoleAdminGrants returns the admin grants userID holds through its
// roles (implications expanded, per permission and node scope, D27, D30),
// read through dbtx without the per-request cache: auth.Admin reads them
// inside its transaction after it locked the user rows, so the result is
// the one under those locks. The root flag is auth's; it is not part of
// these grants.
func UserRoleAdminGrants(ctx context.Context, dbtx DBTX, logger *slog.Logger, userID string) (AdminGrants, error) {
	if logger == nil {
		logger = slog.Default()
	}
	return adminGrantsFor(ctx, dbtx, logger, Subject{UserID: userID})
}

// RoleHolderIDs returns every user holding at least one role, ascending.
func RoleHolderIDs(ctx context.Context, dbtx DBTX) ([]string, error) {
	ids, err := store.New(dbtx).RoleHolderIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("authz: role holders: %w", err)
	}
	return ids, nil
}
