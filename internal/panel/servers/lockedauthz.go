package servers

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// Locked re-checks (S-01, S-03; SPEC-0005 D15, D20, D30). A request checks
// its permissions before it waits for its row locks; a permission reduction,
// subuser removal, owner change, suspension or deletion can commit in
// between (each holds the server row FOR UPDATE until commit). Every write
// and every credential issuance therefore re-decides on the locked row with
// fresh grants: read inside the caller's transaction and never from the
// request's grant cache, whose entries may predate the change.

// TxGrants builds the grant source of one transaction (authz.NewGrants(tx)
// in production). nil falls back to the service's authorizer without the
// request cache (tests that inject a fixed grant source).
type TxGrants func(dbtx db.DBTX) authz.GrantSource

// SetTxGrants wires the transaction-backed grant source (set once at
// startup).
func (s *Service) SetTxGrants(f TxGrants) { s.txGrants = f }

// uncached is ctx without its values: no request grant cache reaches the
// grant source, so every check reads the current grants. Cancellation and
// the deadline stay those of ctx.
type uncached struct{ context.Context }

func (uncached) Value(any) any { return nil }

// lockedCheck decides on a locked row: an authorizer over the transaction's
// grants and a context without the request cache.
type lockedCheck struct {
	ctx context.Context
	az  *authz.Authorizer
	// q reads state that belongs to the decision: the locked transaction,
	// or the pool before the locks (requestCheck).
	q db.DBTX
}

func (s *Service) lockedCheck(ctx context.Context, tx pgx.Tx) lockedCheck {
	az := s.Authz
	if s.txGrants != nil {
		az = authz.New(s.txGrants(tx))
	}
	return lockedCheck{ctx: uncached{ctx}, az: az, q: tx}
}

// requestCheck decides before the locks, with the request's cached grants
// (the early 404/403; every decision is repeated under the lock).
func (s *Service) requestCheck(ctx context.Context) lockedCheck {
	return lockedCheck{ctx: ctx, az: s.Authz, q: s.Pool}
}

func (c lockedCheck) check(subj authz.Subject, p permissions.Permission, r authz.Resource) error {
	return c.az.Check(c.ctx, subj, p, r)
}

func (c lockedCheck) has(subj authz.Subject, p permissions.Permission, r authz.Resource) bool {
	return c.az.Has(c.ctx, subj, p, r)
}

// recheckAdmin binds an admin mutation to the locked server's current node
// (S-01, SPEC-0010 D4/D27). Grants are read through tx without the request
// cache; no grant anywhere is 403, a grant on other nodes only is 404.
// Call immediately after lockAndLoad, before state checks or writes. This
// takes no account or role row locks after the server lock (panel lock order).
func (s *Service) recheckAdmin(ctx context.Context, tx pgx.Tx, subj authz.Subject, cur Server, perms ...permissions.Permission) error {
	c := s.lockedCheck(ctx, tx)
	for _, p := range perms {
		if err := c.adminOnNode(subj, p, cur.NodeID); err != nil {
			return adminDecision(err)
		}
	}
	return nil
}

// recheckClient re-decides a client write on the locked current row cur
// (SPEC-0005 D15, D21, D30): no server.details.read or a deletion state is
// 404, a suspension 409 server_suspended, a missing operation permission
// 403.
func (s *Service) recheckClient(ctx context.Context, tx pgx.Tx, subj authz.Subject, cur Server, perms ...permissions.Permission) error {
	c := s.lockedCheck(ctx, tx)
	res := cur.resource()
	switch err := c.check(subj, permissions.ServerDetailsRead, res); {
	case errors.Is(err, authz.ErrDenied):
		return errNotFound
	case err != nil:
		return err
	}
	if cur.DeletionState != nil {
		return errNotFound
	}
	if cur.SuspendedAt != nil {
		return errSuspended
	}
	for _, p := range perms {
		if err := c.check(subj, p, res); err != nil {
			return denied(err)
		}
	}
	for _, p := range perms {
		if p == permissions.ServerStartupUpdate || p == permissions.ServerStartupImage || p == permissions.ServerSettingsReinstall {
			return restoreConflict(ctx, tx, cur.ID, false)
		}
	}
	return nil
}
