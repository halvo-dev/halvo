package auth

import (
	"context"
	"fmt"
	"net/url"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/jackc/pgx/v5"
)

// LockPublicOriginChange is the first transaction lock (SPEC-0012 D58).
func (s *Service) LockPublicOriginChange(ctx context.Context, tx pgx.Tx) error {
	return lockLoginMethods(ctx, tx)
}

// CheckPublicOriginChange refuses before writing if any active root would
// lose its usable login on the new RP. Old credentials remain enrolled and
// visibly require re-registration; they never become password-only accounts.
func (s *Service) CheckPublicOriginChange(ctx context.Context, tx pgx.Tx, next *url.URL, passwordLogin *bool) error {
	rp, rpErr := newRelyingParty(next)
	rpID := ""
	if rpErr == nil {
		rpID = rp.id
	}
	pol, err := s.Policy(ctx, tx)
	if err != nil {
		return err
	}
	if passwordLogin != nil {
		pol.PasswordLogin = *passwordLogin
	}
	// FOR SHARE also serializes factor mutations that hold their user's row.
	rows, err := tx.Query(ctx, `SELECT id FROM auth.users WHERE root_admin AND suspended_at IS NULL ORDER BY id FOR SHARE`)
	if err != nil {
		return err
	}
	var roots []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		roots = append(roots, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range roots {
		var o store.OtherRootLoginsRow
		o.ID = id
		err := tx.QueryRow(ctx, `SELECT password_hash IS NOT NULL,
    EXISTS(SELECT 1 FROM auth.passkeys WHERE user_id=$1 AND rp_id=$2 AND NOT suspect),
    EXISTS(SELECT 1 FROM auth.identities i JOIN auth.identity_providers p ON p.id=i.idp_id WHERE i.user_id=$1 AND p.enabled)
    FROM auth.users WHERE id=$1`, id, rpID).Scan(&o.HasPassword, &o.HasPasskey, &o.HasIdentity)
		if err != nil {
			return fmt.Errorf("auth: public origin root: %w", err)
		}
		ok, err := s.RootGuard().canLogIn(ctx, tx, o, pol, rpErr == nil)
		if err != nil {
			return err
		}
		if !ok {
			return problem.New(apierrors.PublicUrlRootLoginRequired, "Register and verify a fallback login method for every active root administrator before changing the public domain.")
		}
	}
	return nil
}

// publicURLTxSource avoids opening a second pool connection while an invariant
// transaction holds the login-method/user locks (D58, R7).
type publicURLTxSource func(context.Context, db.DBTX) (*url.URL, error)

// SetPublicURLInTxSource is wired with SetPublicURLSource before serving.
func (s *Service) SetPublicURLInTxSource(source func(context.Context, db.DBTX) (*url.URL, error)) {
	if source == nil {
		s.publicURLTxSource.Store(nil)
		return
	}
	fn := publicURLTxSource(source)
	s.publicURLTxSource.Store(&fn)
}

func (s *Service) loginRP(ctx context.Context, q db.DBTX) (string, bool, error) {
	var u *url.URL
	if source := s.publicURLTxSource.Load(); source != nil {
		var err error
		u, err = (*source)(ctx, q)
		if err != nil {
			return "", false, err
		}
	} else if source := s.publicURLSource.Load(); source != nil {
		var err error
		u, err = (*source)()
		if err != nil {
			return "", false, err
		}
	} else {
		u = s.publicURL.Load()
	}
	// A validated URL can intentionally disable WebAuthn (an IP origin).
	// Only the optional RP is needed here; URL read errors above abort.
	rp, _ := newRelyingParty(u)
	if rp == nil {
		return "", false, nil
	}
	return rp.id, true, nil
}

// loginState counts usable current-RP credentials separately from enrolled
// credentials. It is also used for a non-root account: another usable root
// cannot justify stranding this account (R7).
func (s *Service) loginState(ctx context.Context, tx pgx.Tx, userID, rpID string) (store.OtherRootLoginsRow, error) {
	o := store.OtherRootLoginsRow{ID: userID}
	err := tx.QueryRow(ctx, `SELECT password_hash IS NOT NULL,
 EXISTS(SELECT 1 FROM auth.passkeys WHERE user_id=$1 AND rp_id=$2 AND NOT suspect),
 EXISTS(SELECT 1 FROM auth.identities i JOIN auth.identity_providers p ON p.id=i.idp_id WHERE i.user_id=$1 AND p.enabled)
 FROM auth.users WHERE id=$1`, userID, rpID).Scan(&o.HasPassword, &o.HasPasskey, &o.HasIdentity)
	return o, err
}
