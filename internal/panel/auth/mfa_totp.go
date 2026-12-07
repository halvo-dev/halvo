package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"rsc.io/qr"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/auth/totp"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TOTP (SPEC-0009 D2, D36, D38, D53; S-10).
//
// The secret is 20 random bytes, envelope-encrypted with the master key
// (identity auth.totp/<user_id>), shown once at enrollment as base32, as an
// otpauth URI and as a QR code rendered by the panel (rsc.io/qr, PNG). An
// enrollment is pending until one correct code confirms it. The confirming
// code's step becomes the factor's last accepted step, and every later use
// advances it with a compare-and-set, so a code is never accepted twice.

// HookTotpVerified runs after a TOTP code verified and before its step's
// compare-and-set (race tests, AC-24).
const HookTotpVerified = "auth.totp.verified"

// ErrTotpEnrolled: TOTP is already enrolled (409 conflict).
var ErrTotpEnrolled = problem.New(apierrors.Conflict, "TOTP is already set up.")

// errNoEnrollment: no pending TOTP setup of this session (409 conflict).
var errNoEnrollment = problem.New(apierrors.Conflict, "Begin the TOTP setup first, or begin it again.")

// TotpSetup is an enrollment shown once: the base32 secret, its otpauth
// URI and the QR code PNG of the URI.
type TotpSetup struct {
	Secret secret.Secret
	URI    secret.Secret
	QRPNG  []byte
}

func totpIdentity(userID string) string { return "auth.totp/" + userID }

// newTotpEnrollment draws a secret and seals it for userID.
func (s *Service) newTotpEnrollment(userID, username string) (*TotpSetup, []byte, error) {
	k, err := s.mfaKeys()
	if err != nil {
		return nil, nil, err
	}
	raw := totp.NewSecret()
	env, err := keys.Seal(k.master, totpIdentity(userID), secret.FromBytes(raw))
	if err != nil {
		return nil, nil, fmt.Errorf("auth: seal totp secret: %w", err)
	}
	uri := totp.URI(TotpIssuer, username, raw)
	code, err := qr.Encode(uri, qr.M)
	if err != nil {
		return nil, nil, fmt.Errorf("auth: totp qr code: %w", err)
	}
	code.Scale = 4
	return &TotpSetup{Secret: secret.New(totp.Encoding.EncodeToString(raw)), URI: secret.New(uri), QRPNG: code.PNG()}, env, nil
}

// openTotp opens a sealed TOTP secret of userID.
func (s *Service) openTotp(userID string, env []byte) ([]byte, error) {
	k, err := s.mfaKeys()
	if err != nil {
		return nil, err
	}
	sec, err := keys.Open(k.master, totpIdentity(userID), env)
	if err != nil {
		return nil, fmt.Errorf("auth: open totp secret: %w", err)
	}
	return sec.RevealBytes(), nil
}

// totpCheck verifies code against the user's active factor and advances
// its last step with the compare-and-set of D53 (a lost race is a wrong
// code).
func (s *Service) totpCheck(userID string, code secret.Secret) codeCheck {
	return func(ctx context.Context, tx pgx.Tx) (bool, error) {
		q := store.New(tx)
		f, err := q.GetTotpFactor(ctx, userID)
		if db.IsNoRows(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		raw, err := s.openTotp(userID, f.SecretEnvelope)
		if err != nil {
			return false, err
		}
		last := uint64(max(f.LastStep, 0))
		step, ok := totp.Verify(raw, code.Reveal(), s.clock.Now(), last)
		if !ok {
			return false, nil
		}
		s.Hooks.Run(ctx, HookTotpVerified)
		n, err := q.AdvanceTotpStep(ctx, store.AdvanceTotpStepParams{UserID: userID, Step: int64(step)}) //nolint:gosec // a step fits int64 until year 2^63·30 s
		if err != nil {
			return false, err
		}
		return n == 1, nil
	}
}

// VerifyMfaTotp completes the pending session with a TOTP code
// (POST /api/client/auth/mfa/totp).
func (s *Service) VerifyMfaTotp(ctx context.Context, sess Session, code secret.Secret, c Client) (*LoginResult, error) {
	return s.mfaStep(ctx, sess, FactorTOTP, SatisfiedTOTP, string(FactorTOTP), c, s.totpCheck(sess.User.ID, code), nil)
}

// BeginTotpSetup starts a TOTP enrollment of the sudo session's user
// (POST /api/client/account/mfa/totp/setup): a user with TOTP gets 409
// conflict; a new begin replaces an older pending one.
func (s *Service) BeginTotpSetup(ctx context.Context, sess Session) (*TotpSetup, error) {
	var setup *TotpSetup
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		u, err := s.lockForAccountChange(ctx, tx, sess)
		if err != nil {
			return err
		}
		q := store.New(tx)
		if _, err := q.GetTotpFactor(ctx, u.ID); err == nil {
			return ErrTotpEnrolled
		} else if !db.IsNoRows(err) {
			return err
		}
		var env []byte
		if setup, env, err = s.newTotpEnrollment(u.ID, u.Username); err != nil {
			return err
		}
		now := s.clock.Now()
		return q.UpsertTotpEnrollment(ctx, store.UpsertTotpEnrollmentParams{
			UserID: u.ID, SessionPublicID: sess.PublicID, AuthVersion: u.AuthVersion, SecretEnvelope: env,
			CreatedAt: now, ExpiresAt: now.Add(TotpEnrollmentTTL),
		})
	})
	if err != nil {
		return nil, mfaErr(err)
	}
	return setup, nil
}

// ConfirmTotpSetup activates the pending TOTP enrollment of the sudo
// session with one correct code (POST /api/client/account/mfa/totp/confirm)
// and returns the new recovery codes when the user had none (D3). It
// records account:mfa.enable (kind totp).
func (s *Service) ConfirmTotpSetup(ctx context.Context, sess Session, code secret.Secret, c Client) ([]secret.Secret, error) {
	var codes []secret.Secret
	err := s.inTxKeeping(ctx, func(tx pgx.Tx) error {
		u, err := s.lockForAccountChange(ctx, tx, sess)
		if err != nil {
			return err
		}
		q := store.New(tx)
		if _, err := q.GetTotpFactor(ctx, u.ID); err == nil {
			return ErrTotpEnrolled
		} else if !db.IsNoRows(err) {
			return err
		}
		enr, err := q.GetTotpEnrollment(ctx, u.ID)
		if db.IsNoRows(err) {
			return errNoEnrollment
		}
		if err != nil {
			return err
		}
		if enr.TicketID != nil || enr.SessionPublicID != sess.PublicID || enr.AuthVersion != u.AuthVersion || !enr.ExpiresAt.After(s.clock.Now()) {
			return errNoEnrollment
		}
		step, err := s.confirmEnrollmentCode(ctx, tx, u.ID, enr.SecretEnvelope, code, c)
		if err != nil {
			return err
		}
		if err := s.activateTotp(ctx, tx, u.ID, enr.SecretEnvelope, step); err != nil {
			return err
		}
		if codes, err = s.recoveryCodesIfNone(ctx, tx, u.ID); err != nil {
			return err
		}
		return s.factorChanged(ctx, tx, u.ID, u.RootAdmin, c, FactorTOTP, true)
	})
	if errors.Is(err, errAttemptFailed) {
		return nil, ErrMfaInvalid
	}
	if err != nil {
		return nil, mfaErr(err)
	}
	return codes, nil
}

// confirmEnrollmentCode verifies the confirming code of a pending secret
// under the attempt gate and returns its step; a wrong code is a committed
// failure (errAttemptFailed).
func (s *Service) confirmEnrollmentCode(ctx context.Context, tx pgx.Tx, userID string, env []byte, code secret.Secret, c Client) (uint64, error) {
	g, err := s.beginAttempt(ctx, tx, userID, c.IP)
	if err != nil {
		return 0, err
	}
	raw, err := s.openTotp(userID, env)
	if err != nil {
		return 0, err
	}
	step, ok := totp.Verify(raw, code.Reveal(), s.clock.Now(), 0)
	if !ok {
		if err := s.attemptFailed(ctx, tx, g); err != nil {
			return 0, err
		}
		return 0, errAttemptFailed
	}
	return step, s.attemptSucceeded(ctx, tx, g)
}

// activateTotp makes the confirmed secret the user's factor with the
// confirming step as the last accepted one and drops the enrollment.
func (s *Service) activateTotp(ctx context.Context, tx pgx.Tx, userID string, env []byte, step uint64) error {
	q := store.New(tx)
	n, err := q.InsertTotpFactor(ctx, store.InsertTotpFactorParams{
		UserID: userID, SecretEnvelope: env, LastStep: int64(step), CreatedAt: s.clock.Now(), //nolint:gosec // see totpCheck
	})
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrTotpEnrolled
	}
	_, err = q.DeleteTotpEnrollment(ctx, userID)
	return err
}

// BeginSetupTotp starts the first-factor TOTP enrollment of an
// mfa_setup_required session (POST /api/client/auth/setup/totp, D38): a new
// setup ticket bound to session, user and auth_version, and the pending
// secret on it.
func (s *Service) BeginSetupTotp(ctx context.Context, sess Session) (*TotpSetup, error) {
	var setup *TotpSetup
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		u, row, err := s.lockSetupSession(ctx, tx, sess)
		if err != nil {
			return err
		}
		t, err := s.newSetupTicket(ctx, tx, u.ID, row.ID, u.AuthVersion)
		if err != nil {
			return err
		}
		var env []byte
		if setup, env, err = s.newTotpEnrollment(u.ID, u.Username); err != nil {
			return err
		}
		return store.New(tx).UpsertTotpEnrollment(ctx, store.UpsertTotpEnrollmentParams{
			UserID: u.ID, SessionPublicID: row.PublicID, AuthVersion: u.AuthVersion, TicketID: &t.ID, SecretEnvelope: env,
			CreatedAt: s.clock.Now(), ExpiresAt: t.ExpiresAt,
		})
	})
	if err != nil {
		return nil, mfaErr(err)
	}
	return setup, nil
}

// SetupResult is a completed first-factor enrollment: the session, now
// authenticated on a new ID, and the recovery codes shown once.
type SetupResult struct {
	LoginResult
	RecoveryCodes []secret.Secret
}

// ConfirmSetupTotp completes the first-factor TOTP enrollment
// (POST /api/client/auth/setup/totp/confirm, D38, D39): one correct code
// activates TOTP and consumes the setup ticket, the recovery codes are
// issued and the session moves to authenticated through CompleteFactor.
func (s *Service) ConfirmSetupTotp(ctx context.Context, sess Session, code secret.Secret, c Client) (*SetupResult, error) {
	var out *SetupResult
	err := s.inTxKeeping(ctx, func(tx pgx.Tx) error {
		u, row, err := s.lockSetupSession(ctx, tx, sess)
		if err != nil {
			return err
		}
		ticketID, err := s.setupTicket(ctx, tx, u.ID, row.ID, u.AuthVersion)
		if err != nil {
			return err
		}
		q := store.New(tx)
		enr, err := q.GetTotpEnrollment(ctx, u.ID)
		if db.IsNoRows(err) {
			return ErrChallengeInvalid
		}
		if err != nil {
			return err
		}
		if deref(enr.TicketID) != ticketID || enr.SessionPublicID != row.PublicID || enr.AuthVersion != u.AuthVersion || !enr.ExpiresAt.After(s.clock.Now()) {
			return ErrChallengeInvalid
		}
		step, err := s.confirmEnrollmentCode(ctx, tx, u.ID, enr.SecretEnvelope, code, c)
		if err != nil {
			return err
		}
		if err := s.activateTotp(ctx, tx, u.ID, enr.SecretEnvelope, step); err != nil {
			return err
		}
		out, err = s.completeSetup(ctx, tx, sess, u, ticketID, FactorTOTP, SatisfiedTOTP, c)
		return err
	})
	if errors.Is(err, errAttemptFailed) {
		return nil, ErrMfaInvalid
	}
	if err != nil {
		return nil, mfaErr(err)
	}
	return out, nil
}

// completeSetup ends a first-factor enrollment after the factor was
// stored: the setup ticket goes, fresh recovery codes replace any old
// ones, account:mfa.enable is recorded and the session completes the
// factor (authenticated on a new ID).
func (s *Service) completeSetup(ctx context.Context, tx pgx.Tx, sess Session, u store.LockMfaUserForUpdateRow, ticketID string, kind FactorKind, satisfied string, c Client) (*SetupResult, error) {
	if _, err := store.New(tx).DeleteTicketByID(ctx, ticketID); err != nil {
		return nil, err
	}
	codes, err := s.replaceRecoveryCodes(ctx, tx, u.ID)
	if err != nil {
		return nil, err
	}
	if err := s.factorChanged(ctx, tx, u.ID, u.RootAdmin, c, kind, true); err != nil {
		return nil, err
	}
	res, err := s.CompleteFactor(ctx, tx, sess, satisfied)
	if err != nil {
		return nil, err
	}
	return &SetupResult{LoginResult: *res, RecoveryCodes: codes}, nil
}
