package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Recovery codes (SPEC-0009 D3, D53; S-10).
//
// Ten codes of ten lowercase base32 characters (50 bits each), shown once
// grouped as xxxxx-xxxxx and stored as HMAC-SHA256(recovery key, user ID ‖
// 0 ‖ the ten characters), the key derived from the master key (D95: a copy
// of the table cannot be searched offline without the master key). A use
// deletes its row (DELETE … RETURNING semantics: of two racing uses one
// wins); a regeneration deletes every code and inserts new ones under the
// user row lock, so a use racing it either consumed an old code before or
// finds nothing after.

// HookRecoveryCodeChecked runs before a recovery code's row is deleted
// (race tests, AC-24).
const HookRecoveryCodeChecked = "auth.recovery_code.checked"

const base32Lower = "abcdefghijklmnopqrstuvwxyz234567"

// ErrNoFactor: recovery codes need a second factor (409 conflict).
var ErrNoFactor = problem.New(apierrors.Conflict, "Set up a second factor first.")

// newRecoveryCode draws one code: ten characters of the lowercase base32
// alphabet (each from a uniform 5-bit value).
func newRecoveryCode() string {
	var b [recoveryCodeChars]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	out := make([]byte, 0, recoveryCodeChars+1)
	for i, x := range b {
		if i == recoveryCodeChars/2 {
			out = append(out, '-')
		}
		out = append(out, base32Lower[x&31])
	}
	return string(out)
}

// recoveryCodeMAC normalizes a presented code (case-insensitive, the
// hyphen optional) and returns its stored form for userID; false for
// anything that is not ten base32 characters.
func (s *Service) recoveryCodeMAC(userID string, code secret.Secret) ([]byte, bool, error) {
	k, err := s.mfaKeys()
	if err != nil {
		return nil, false, err
	}
	c := code.Reveal()
	if len(c) == recoveryCodeChars+1 && c[recoveryCodeChars/2] == '-' {
		c = c[:recoveryCodeChars/2] + c[recoveryCodeChars/2+1:]
	}
	if len(c) != recoveryCodeChars {
		return nil, false, nil
	}
	c = strings.ToLower(c)
	for i := 0; i < len(c); i++ {
		if !strings.ContainsRune(base32Lower, rune(c[i])) {
			return nil, false, nil
		}
	}
	m := hmac.New(sha256.New, k.recoveryKey)
	m.Write([]byte(userID))
	m.Write([]byte{0})
	m.Write([]byte(c))
	return m.Sum(nil), true, nil
}

// replaceRecoveryCodes deletes the user's codes and inserts
// RecoveryCodeCount new ones (the caller holds the user row FOR UPDATE)
// and returns them once.
func (s *Service) replaceRecoveryCodes(ctx context.Context, tx pgx.Tx, userID string) ([]secret.Secret, error) {
	q := store.New(tx)
	if _, err := q.DeleteRecoveryCodes(ctx, userID); err != nil {
		return nil, err
	}
	now := s.clock.Now()
	codes := make([]secret.Secret, 0, RecoveryCodeCount)
	seen := map[string]bool{}
	for len(codes) < RecoveryCodeCount {
		c := newRecoveryCode()
		if seen[c] {
			continue
		}
		seen[c] = true
		sc := secret.New(c)
		h, _, err := s.recoveryCodeMAC(userID, sc)
		if err != nil {
			return nil, err
		}
		if err := q.InsertRecoveryCode(ctx, store.InsertRecoveryCodeParams{UserID: userID, CodeHmac: h, CreatedAt: now}); err != nil {
			return nil, err
		}
		codes = append(codes, sc)
	}
	return codes, nil
}

// recoveryCodesIfNone issues codes when the user has none left (D3: shown
// at enrollment when the user had none); nil otherwise.
func (s *Service) recoveryCodesIfNone(ctx context.Context, tx pgx.Tx, userID string) ([]secret.Secret, error) {
	f, err := store.New(tx).StoredFactors(ctx, userID)
	if err != nil {
		return nil, err
	}
	if f.RecoveryCodes > 0 {
		return nil, nil
	}
	return s.replaceRecoveryCodes(ctx, tx, userID)
}

// IssueRecoveryCodesIfNone is recoveryCodesIfNone for the other factor
// services (TASK-0082 passkey registration) inside their transaction,
// which holds the user row FOR UPDATE.
func (s *Service) IssueRecoveryCodesIfNone(ctx context.Context, tx pgx.Tx, userID string) ([]secret.Secret, error) {
	return s.recoveryCodesIfNone(ctx, tx, userID)
}

// recoveryCheck uses up the code of hash h.
func (s *Service) recoveryCheck(userID string, h []byte) codeCheck {
	return func(ctx context.Context, tx pgx.Tx) (bool, error) {
		s.Hooks.Run(ctx, HookRecoveryCodeChecked)
		n, err := store.New(tx).UseRecoveryCode(ctx, store.UseRecoveryCodeParams{UserID: userID, CodeHmac: h})
		return n == 1, err
	}
}

// recoveryUsed records auth:recovery-code.use and queues the
// recovery_code_used notice (D3).
func (s *Service) recoveryUsed(userID string, isAdmin bool, c Client) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := s.recordUser(ctx, tx, activity.AuthRecoveryCodeUse, userID, isAdmin, c, nil); err != nil {
			return err
		}
		return s.noticeMail(ctx, tx, "recovery_code_used", userID, func(ctx context.Context, tx pgx.Tx) error {
			return s.mailer.SendRecoveryCodeUsed(ctx, tx, userID)
		})
	}
}

// VerifyMfaRecoveryCode completes the pending session with a recovery code
// (POST /api/client/auth/mfa/recovery).
func (s *Service) VerifyMfaRecoveryCode(ctx context.Context, sess Session, code secret.Secret, c Client) (*LoginResult, error) {
	h, ok, err := s.recoveryCodeMAC(sess.User.ID, code)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrMfaInvalid
	}
	return s.mfaStep(ctx, sess, "", SatisfiedRecoveryCode, "recovery_code", c, s.recoveryCheck(sess.User.ID, h), s.recoveryUsed(sess.User.ID, sess.User.RootAdmin, c))
}

// RegenerateRecoveryCodes replaces every recovery code of the sudo
// session's user (POST /api/client/account/mfa/recovery-codes, D3, D53);
// a user without a second factor gets 409 conflict. It records
// account:recovery-codes.regenerate.
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, sess Session, c Client) ([]secret.Secret, error) {
	var codes []secret.Secret
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		u, err := s.lockForAccountChange(ctx, tx, sess)
		if err != nil {
			return err
		}
		has, err := s.HasSecondFactor(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		if !has {
			return ErrNoFactor
		}
		if codes, err = s.replaceRecoveryCodes(ctx, tx, u.ID); err != nil {
			return err
		}
		return s.recordUser(ctx, tx, activity.AccountRecoveryCodesRegenerate, u.ID, u.RootAdmin, c, nil)
	})
	if err != nil {
		return nil, mfaErr(err)
	}
	return codes, nil
}
