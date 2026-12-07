package auth

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// MFA enforcement, the password-login switch and the factor interface
// (SPEC-0009 D7, D8, D12, D40, D82, D84; ADR-0029).

// Values of auth.mfa_required (contracts/settings.yaml).
const (
	MfaRequiredNone   = "none"
	MfaRequiredAdmins = "admins"
	MfaRequiredAll    = "all"
)

// Policy is the auth policy of the settings store.
type Policy struct {
	// MfaRequired is auth.mfa_required (MfaRequired*).
	MfaRequired string
	// PasswordLogin is auth.password_login = enabled.
	PasswordLogin bool
}

// covers reports whether the policy requires a second factor of u (D8):
// all users, or under admins the root admins and the holders of an admin
// role (SPEC-0010; D82, TASK-0091), read through dbtx.
func (p Policy) covers(ctx context.Context, dbtx db.DBTX, u User) (bool, error) {
	switch p.MfaRequired {
	case MfaRequiredAll:
		return true, nil
	case MfaRequiredAdmins:
		if u.RootAdmin {
			return true, nil
		}
		held, err := store.New(dbtx).HoldsAdminRole(ctx, u.ID)
		if err != nil {
			return false, fmt.Errorf("auth: admin roles: %w", err)
		}
		return held, nil
	default:
		return false, nil
	}
}

// PolicySource reads the current policy through dbtx (the settings store,
// wired in app.go).
type PolicySource func(ctx context.Context, dbtx db.DBTX) (Policy, error)

// SetPolicy wires the policy source (set once at startup); nil restores
// the product default (auth.mfa_required = none, password login enabled,
// ADR-0029).
func (s *Service) SetPolicy(fn PolicySource) {
	if fn == nil {
		s.policy.Store(nil)
		return
	}
	s.policy.Store(&fn)
}

// Policy returns the current policy read through dbtx (nil: the pool).
func (s *Service) Policy(ctx context.Context, dbtx db.DBTX) (Policy, error) {
	fn := s.policy.Load()
	if fn == nil {
		return Policy{MfaRequired: MfaRequiredNone, PasswordLogin: true}, nil
	}
	if dbtx == nil {
		dbtx = s.pool
	}
	p, err := (*fn)(ctx, dbtx)
	if err != nil {
		return Policy{}, fmt.Errorf("auth: policy: %w", err)
	}
	return p, nil
}

// BumpPolicy increments the policy version inside the caller's
// transaction (D40, D84); the settings update calls it for every change of
// auth.mfa_required (wired by TASK-0086). Every session's next request then
// re-evaluates its compliance.
func (s *Service) BumpPolicy(ctx context.Context, tx pgx.Tx) (int64, error) {
	v, err := store.New(tx).BumpPolicy(ctx)
	if err != nil {
		return 0, fmt.Errorf("auth: bump policy: %w", err)
	}
	return v, nil
}

// FactorKind is a second factor a user can have (D7).
type FactorKind string

// The factor kinds of MfaFactorKind.
const (
	FactorTOTP    FactorKind = "totp"
	FactorEmail   FactorKind = "email"
	FactorPasskey FactorKind = "passkey"
)

// FactorSource lists the second factors a user has, read through dbtx.
// The default is the stored factors of this package (TOTP and email MFA,
// TASK-0150; passkeys, TASK-0082; mfa.go).
type FactorSource func(ctx context.Context, dbtx db.DBTX, userID string) ([]FactorKind, error)

// SetFactors replaces the factor source (tests); nil restores the stored
// factors.
func (s *Service) SetFactors(fn FactorSource) {
	if fn == nil {
		s.factors.Store(nil)
		return
	}
	s.factors.Store(&fn)
}

// SecondFactorSource answers whether a user has a second factor enrolled
// (SPEC-0003 D33).
type SecondFactorSource func(ctx context.Context, dbtx db.DBTX, userID string) (bool, error)

// SetSecondFactor is SetFactors for a yes/no source (a yes counts as TOTP);
// nil restores the stored factors.
func (s *Service) SetSecondFactor(fn SecondFactorSource) {
	if fn == nil {
		s.SetFactors(nil)
		return
	}
	s.SetFactors(func(ctx context.Context, dbtx db.DBTX, userID string) ([]FactorKind, error) {
		ok, err := fn(ctx, dbtx, userID)
		if err != nil || !ok {
			return nil, err
		}
		return []FactorKind{FactorTOTP}, nil
	})
}

// UserFactors returns the second factors the user has (D7).
func (s *Service) UserFactors(ctx context.Context, dbtx db.DBTX, userID string) ([]FactorKind, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	src := s.storedFactors
	if fn := s.factors.Load(); fn != nil {
		src = *fn
	}
	kinds, err := src(ctx, dbtx, userID)
	if err != nil {
		return nil, fmt.Errorf("auth: factors: %w", err)
	}
	return kinds, nil
}

// HasSecondFactor reports whether the user has a second factor (D33):
// password SFTP is refused for such accounts, and a password login yields
// mfa_pending (SPEC-0009 D1).
func (s *Service) HasSecondFactor(ctx context.Context, dbtx db.DBTX, userID string) (bool, error) {
	kinds, err := s.UserFactors(ctx, dbtx, userID)
	return len(kinds) > 0, err
}

// Compliant reports whether u complies with the current policy (D40): not
// covered by auth.mfa_required, or with a second factor. Every credential
// issuance refuses a non-compliant user with mfa_required.
func (s *Service) Compliant(ctx context.Context, dbtx db.DBTX, u User) (bool, error) {
	covered, err := s.Covered(ctx, dbtx, u)
	if err != nil || !covered {
		return !covered, err
	}
	return s.HasSecondFactor(ctx, dbtx, u.ID)
}

// Covered reports whether auth.mfa_required applies to u (D8). It is the
// one place that decides coverage: compliance (D40), the login state, the
// last-factor refusal (D90) and the MFA status all ask it; under admins it
// covers root admins and admin role holders (D82, TASK-0091).
func (s *Service) Covered(ctx context.Context, dbtx db.DBTX, u User) (bool, error) {
	pol, err := s.Policy(ctx, dbtx)
	if err != nil {
		return false, err
	}
	if dbtx == nil {
		dbtx = s.pool
	}
	return pol.covers(ctx, dbtx, u)
}

// FactorReset removes every factor and recovery code of a user inside the
// recovery transaction (D45); the factor services plug in here.
type FactorReset func(ctx context.Context, tx pgx.Tx, userID string) error

// SetFactorReset wires the removal of the factors of other factor
// services for the recovery CLI and `halvo user disable-mfa`; the stored
// factors of this package (TOTP, email MFA, passkeys) are always removed
// (resetFactors, mfa.go); nil removes nothing else.
func (s *Service) SetFactorReset(fn FactorReset) {
	if fn == nil {
		s.factorReset.Store(nil)
		return
	}
	s.factorReset.Store(&fn)
}

func parseAddr(s string) (netip.Addr, error) { return netip.ParseAddr(s) }
