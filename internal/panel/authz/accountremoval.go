package authz

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/authz/store"
)

// Account deletion (SPEC-0009 D26, D96; TASK-0085): auth.Service.
// DeleteAccount calls these inside its transaction, after the login-method
// advisory lock and before it locks the user row, so the server rows come
// before the user row as in every subuser transaction (D37).

// LockMemberships locks the servers the user is a subuser of
// (servers.servers FOR UPDATE, ascending) and returns their IDs.
func (s *Subusers) LockMemberships(ctx context.Context, tx pgx.Tx, userID string) ([]string, error) {
	out, err := store.New(tx).LockUserMembershipServers(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("authz: lock membership servers: %w", err)
	}
	return out, nil
}

// Memberships returns the servers the user is a subuser of, without locks
// (the deletion re-reads them under the user row lock: a membership needs
// that row FOR KEY SHARE, so none can be added any more).
func (s *Subusers) Memberships(ctx context.Context, tx pgx.Tx, userID string) ([]string, error) {
	out, err := store.New(tx).UserMembershipServers(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("authz: membership servers: %w", err)
	}
	return out, nil
}

// OwnsServers reports whether the user owns a server (account_owns_servers).
func (s *Subusers) OwnsServers(ctx context.Context, tx pgx.Tx, userID string) (bool, error) {
	owns, err := store.New(tx).UserOwnsServers(ctx, userID)
	if err != nil {
		return false, fmt.Errorf("authz: owned servers: %w", err)
	}
	return owns, nil
}

// RemoveMemberships deletes the user's memberships on serverIDs, which the
// caller locked through LockMemberships, and returns the servers they were
// removed from (ascending); memberships on other servers stay. The caller
// revokes them with RevokeServers last in its transaction (the revocation
// log head is the last lock, SPEC-0009 D58).
func (s *Subusers) RemoveMemberships(ctx context.Context, tx pgx.Tx, userID string, serverIDs []string) ([]string, error) {
	removed, err := store.New(tx).DeleteUserSubusers(ctx, store.DeleteUserSubusersParams{UserID: userID, ServerIds: serverIDs})
	if err != nil {
		return nil, fmt.Errorf("authz: remove memberships: %w", err)
	}
	slices.Sort(removed)
	for _, id := range removed {
		invalidateServer(ctx, id)
	}
	return removed, nil
}

// RevokeServers writes the server revocation of each server (D19:
// RevokeServer bumps the grant generation under the server row lock the
// caller holds and writes the server entry of the revocation log).
func (s *Subusers) RevokeServers(ctx context.Context, tx pgx.Tx, serverIDs []string) error {
	for _, id := range serverIDs {
		if _, _, err := s.d.Revoker.RevokeServer(ctx, tx, id); err != nil {
			return err
		}
		invalidateServer(ctx, id)
	}
	return nil
}

// ServerAccessNodes returns the nodes (ascending, distinct) of every
// server the user owns or holds subuser grants on, whatever the server's
// state: the server-scope access that auth.Admin's dominance rule
// compares (SPEC-0010 D52, TASK-0155). The caller holds the user row FOR
// UPDATE, so no ownership or membership of the user can be added until it
// commits (both inserts need that row FOR KEY SHARE).
func (s *Subusers) ServerAccessNodes(ctx context.Context, tx pgx.Tx, userID string) ([]string, error) {
	out, err := store.New(tx).UserServerNodes(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("authz: server access nodes: %w", err)
	}
	return out, nil
}
