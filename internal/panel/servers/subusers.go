package servers

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// Subusers over HTTP (SPEC-0005 § Behavior 4, D16–D19, D52): every decision
// is authz's (the handler checks the operation's permission with
// authz.Check on the server's state, authz.Subusers re-checks inside the
// transaction and applies the granting rule); this file only orders the
// steps, holds the server row and runs the idempotency claim.

// SubuserFloor is the response floor of a create attempt (D52): status,
// body shape and timing do not tell an existing account from a new one.
const SubuserFloor = 300 * time.Millisecond

// hook point names of the subuser HTTP rollback tests.
const (
	// HookSubuserTx runs at the end of every subuser write transaction,
	// before commit (S-03 rollback at the HTTP layer).
	HookSubuserTx = "servers.subuser.tx"
)

var errNoSubusers = errors.New("servers: no subuser service wired")

// SubuserCreateInput is a parsed SubuserCreateRequest.
type SubuserCreateInput struct {
	Email       string
	Permissions []string
}

// WaitFloor blocks until floor has passed since start on the service clock
// (D52). The wait itself is the injected Wait (a timer by default), so
// tests observe the floor without sleeping.
func (s *Service) WaitFloor(ctx context.Context, start time.Time, floor time.Duration) error {
	rest := floor - s.Clock.Now().Sub(start)
	if rest <= 0 {
		return nil
	}
	if s.Wait != nil {
		return s.Wait(ctx, rest)
	}
	t := time.NewTimer(rest)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// subuserServer loads a server for a subuser operation: 404 for an
// invisible one, 409 server_suspended, then op (403) unless op is empty
// (DELETE decides between leaving and removing first).
func (s *Service) subuserServer(ctx context.Context, subj authz.Subject, serverID string, op permissions.Permission) (Server, error) {
	if s.Subusers == nil {
		return Server{}, errNoSubusers
	}
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return Server{}, err
	}
	if op != "" {
		if err := s.require(ctx, subj, srv, op); err != nil {
			return Server{}, err
		}
	}
	return srv, nil
}

// lockSubuserServer takes the server row FOR UPDATE in tx (first in the
// subuser lock order, authz D37) and re-checks the state on the locked
// row: a server that entered a deletion state is 404, a suspended one 409.
func (s *Service) lockSubuserServer(ctx context.Context, tx pgx.Tx, serverID string) (Server, error) {
	cur, err := s.lockAndLoad(ctx, tx, serverID)
	if err != nil {
		return Server{}, err
	}
	switch {
	case cur.DeletionState != nil:
		return Server{}, errNotFound
	case cur.SuspendedAt != nil:
		return Server{}, errSuspended
	}
	return cur, nil
}

// ListSubusers returns a server's memberships ordered by email
// (server.subusers.read).
func (s *Service) ListSubusers(ctx context.Context, subj authz.Subject, serverID string) ([]authz.Subuser, error) {
	srv, err := s.subuserServer(ctx, subj, serverID, permissions.ServerSubusersRead)
	if err != nil {
		return nil, err
	}
	return s.Subusers.List(ctx, s.Pool, srv.ID)
}

// GetSubuser looks up a membership using the same scope and grant filtering as the list.
func (s *Service) GetSubuser(ctx context.Context, subj authz.Subject, serverID, subuserID string) (authz.Subuser, error) {
	list, err := s.ListSubusers(ctx, subj, serverID)
	if err != nil {
		return authz.Subuser{}, err
	}
	for _, sub := range list {
		if sub.ID == subuserID {
			return sub, nil
		}
	}
	return authz.Subuser{}, errNotFound
}

// AdmitSubuserCreate runs the steps of a create before the body is read:
// 404, 409 server_suspended, server.subusers.create (403), then it charges
// the create budgets (D52), so every attempt past the permission check
// counts, whatever the body turns out to be.
func (s *Service) AdmitSubuserCreate(ctx context.Context, subj authz.Subject, serverID string) (Server, error) {
	srv, err := s.subuserServer(ctx, subj, serverID, permissions.ServerSubusersCreate)
	if err != nil {
		return Server{}, err
	}
	if err := s.Subusers.Budget(ctx, subj, srv.ID); err != nil {
		return Server{}, err
	}
	return srv, nil
}

// CreateSubuser adds a membership on an admitted server in one transaction
// (§ Behavior 4.2): the server row FOR UPDATE, the idempotency claim, then
// authz.Subusers.Create (D16–D18, the account of D17). encode renders the
// 201 body, which is stored for an Idempotency-Key replay.
func (s *Service) CreateSubuser(ctx context.Context, subj authz.Subject, srv Server, in SubuserCreateInput, idemKey *string,
	encode func(authz.Subuser) ([]byte, error),
) (CreateResult, error) {
	if s.Subusers == nil {
		return CreateResult{}, errNoSubusers
	}
	reqHash, err := subuserRequestHash(srv.ID, in)
	if err != nil {
		return CreateResult{}, err
	}
	var res CreateResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var cur Server
		replay, err := s.withIdempotencyKey(ctx, tx, subj, idemKey, reqHash, func() (err error) {
			if cur, err = s.lockSubuserServer(ctx, tx, srv.ID); err != nil {
				return err
			}
			// A new account gets the highest ID.
			_, err = tx.Exec(ctx, `SELECT id FROM auth.users WHERE id = $1 OR email = $2 ORDER BY id FOR KEY SHARE`, subj.UserID, auth.NormalizeIdentifier(in.Email))
			return dbErr2("lock caller and subuser", err)
		})
		if err != nil {
			return err
		}
		if replay != nil {
			res = *replay
			return errReplay
		}
		sub, err := s.Subusers.Create(ctx, tx, subj, cur.resource(), authz.SubuserInput{
			ServerID: cur.ID, Email: in.Email, Permissions: in.Permissions,
		})
		if err != nil {
			return err
		}
		body, err := encode(sub)
		if err != nil {
			return err
		}
		if err := s.storeIdempotency(ctx, tx, subj, idemKey, body); err != nil {
			return err
		}
		res = CreateResult{Body: body}
		s.Hooks.Run(ctx, HookSubuserTx)
		return s.runBeforeCommit(ctx, tx)
	})
	if errors.Is(err, errReplay) {
		return res, nil
	}
	if err != nil {
		return CreateResult{}, err
	}
	return res, nil
}

// UpdateSubuser changes a membership's permissions (server.subusers.update;
// D16 on the difference, D19 revocation inside authz.Subusers in this
// transaction).
func (s *Service) UpdateSubuser(ctx context.Context, subj authz.Subject, serverID, subuserID string, perms []string) (authz.Subuser, error) {
	return s.changeSubuser(ctx, subj, serverID, subuserID, func(pgx.Tx, Server) ([]string, error) { return perms, nil })
}

// ChangeSubuser is UpdateSubuser with a set that depends on the present one:
// next gets the permissions of the membership while its server is locked, so
// a change at the same time is never lost (TASK-0531). next runs only for a
// subject with server.subusers.update.
func (s *Service) ChangeSubuser(ctx context.Context, subj authz.Subject, serverID, subuserID string, next func(present []permissions.Permission) []string) (authz.Subuser, error) {
	return s.changeSubuser(ctx, subj, serverID, subuserID, func(tx pgx.Tx, cur Server) ([]string, error) {
		if err := s.recheckClient(ctx, tx, subj, cur, permissions.ServerSubusersUpdate); err != nil {
			return nil, err
		}
		list, err := s.Subusers.List(ctx, tx, serverID)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(list, func(m authz.Subuser) bool { return m.ID == subuserID })
		if i < 0 {
			return nil, errNotFound
		}
		return next(list[i].Permissions), nil
	})
}

func (s *Service) changeSubuser(ctx context.Context, subj authz.Subject, serverID, subuserID string, set func(pgx.Tx, Server) ([]string, error)) (authz.Subuser, error) {
	srv, err := s.subuserServer(ctx, subj, serverID, permissions.ServerSubusersUpdate)
	if err != nil {
		return authz.Subuser{}, err
	}
	var out authz.Subuser
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		cur, err := s.lockSubuserServer(ctx, tx, srv.ID)
		if err != nil {
			return err
		}
		perms, err := set(tx, cur)
		if err != nil {
			return err
		}
		if out, err = s.Subusers.Update(ctx, tx, subj, cur.resource(), subuserID, perms); err != nil {
			return err
		}
		s.Hooks.Run(ctx, HookSubuserTx)
		return s.runBeforeCommit(ctx, tx)
	})
	if err != nil {
		return authz.Subuser{}, err
	}
	return out, nil
}

// DeleteSubuser removes a membership (server.subusers.delete, or the
// subuser itself leaving through Server.subuser_id, D16) and revokes in the
// same transaction (D19).
func (s *Service) DeleteSubuser(ctx context.Context, subj authz.Subject, serverID, subuserID string) error {
	srv, err := s.subuserServer(ctx, subj, serverID, "")
	if err != nil {
		return err
	}
	// Leaving needs no permission (D16); removing someone else needs
	// server.subusers.delete, checked here through authz.Check (S-01) and
	// again by authz.Subusers.Delete in the transaction.
	own, err := s.Subusers.MembershipID(ctx, s.Pool, srv.ID, subj.UserID)
	if err != nil {
		return err
	}
	if own == "" || own != subuserID {
		if err := s.require(ctx, subj, srv, permissions.ServerSubusersDelete); err != nil {
			return err
		}
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		cur, err := s.lockSubuserServer(ctx, tx, srv.ID)
		if err != nil {
			return err
		}
		if err := s.Subusers.Delete(ctx, tx, subj, cur.resource(), subuserID); err != nil {
			return err
		}
		s.Hooks.Run(ctx, HookSubuserTx)
		return s.runBeforeCommit(ctx, tx)
	})
}

// subuserRequestHash binds an Idempotency-Key to the server and the request
// as entered.
func subuserRequestHash(serverID string, in SubuserCreateInput) ([32]byte, error) {
	b, err := json.Marshal(struct {
		Op, Server, Email string
		Permissions       []string
	}{"createSubuser", serverID, in.Email, in.Permissions})
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(b), nil
}
