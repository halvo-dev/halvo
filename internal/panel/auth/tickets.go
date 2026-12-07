package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Purpose-bound tickets (SPEC-0009 D38, D45, D46, D63, D64).
//
// A ticket is a row of auth.tickets bound to a purpose and, as the purpose
// needs, to a user, a session and the user's auth_version. A token-bearing
// ticket is 256 random bits (base64url, 43 characters) of which only the
// SHA-256 is stored; the lookup is an equality match on a unique index of
// the digest, so the comparison never depends on the token's characters.
// Consuming is DELETE … RETURNING (single use, D31), then the binding is
// compared: a ticket presented for another purpose, session, user or
// auth_version, or after its expiry, is refused with ErrChallengeInvalid
// (whether the refused ticket is used up is the caller's transaction's
// decision: a caller that commits on the refusal burns it). A sudo ticket has no token: it belongs to
// its session (one per session) and dies with the session row.

// Ticket purposes (D38, D63, D64).
const (
	PurposeSudo            = "sudo"
	PurposeFirstFactor     = "first_factor"
	PurposeMfaChallenge    = "mfa_challenge"
	PurposePasskeyLogin    = "passkey_login"
	PurposePasskeyRegister = "passkey_register"
	PurposeEmailChange     = "email_change"
	PurposeRecoveryLogin   = "recovery_login"
	PurposeOAuthLogin      = "oauth_login"
	PurposeOAuthLink       = "oauth_link"
	PurposeOAuthSudo       = "oauth_sudo"
	PurposeSudoEmail       = "sudo_email"
)

// Ticket limits (SPEC-0009 § Limits).
const (
	SudoLifetime      = 15 * time.Minute
	RecoveryTicketTTL = 15 * time.Minute
	ticketBytes       = 32
	// TicketTokenLen is the base64url length of a ticket token.
	TicketTokenLen = 43
)

// TicketBinding is what a ticket is bound to. Zero fields are unbound; a
// consumer must present exactly the binding the ticket was issued with.
type TicketBinding struct {
	Purpose     string
	UserID      string
	SessionID   int64
	AuthVersion int64
}

// Ticket is an issued ticket; Token is shown to its holder once.
type Ticket struct {
	ID        string
	Token     secret.Secret
	ExpiresAt time.Time
}

// IssueTicket writes a token-bearing ticket with binding b, valid for ttl,
// inside the caller's transaction (which holds the user row of b.UserID
// FOR UPDATE when the ticket is bound to a user, D31).
func (s *Service) IssueTicket(ctx context.Context, tx pgx.Tx, b TicketBinding, ttl time.Duration) (Ticket, error) {
	if b.Purpose == PurposeSudo || b.Purpose == "" || ttl <= 0 {
		return Ticket{}, fmt.Errorf("auth: invalid ticket %q", b.Purpose)
	}
	var raw [ticketBytes]byte
	_, _ = rand.Read(raw[:]) // crypto/rand.Read never returns an error
	tok := secret.New(base64.RawURLEncoding.EncodeToString(raw[:]))
	h := sha256.Sum256(tok.RevealBytes())
	now := s.clock.Now()
	t := Ticket{ID: ids.New(ids.Ticket), Token: tok, ExpiresAt: now.Add(ttl)}
	if err := store.New(tx).InsertTicket(ctx, store.InsertTicketParams{
		ID: t.ID, Purpose: b.Purpose, UserID: optString(b.UserID), SessionID: optInt(b.SessionID),
		AuthVersion: optInt(b.AuthVersion), TokenSha256: h[:], CreatedAt: now, ExpiresAt: t.ExpiresAt,
	}); err != nil {
		return Ticket{}, fmt.Errorf("auth: issue ticket: %w", err)
	}
	return t, nil
}

// ConsumeTicket uses up the ticket of token inside the caller's
// transaction and returns its binding when it equals want exactly and has
// not expired; every other case is ErrChallengeInvalid.
func (s *Service) ConsumeTicket(ctx context.Context, tx pgx.Tx, token secret.Secret, want TicketBinding) (TicketBinding, error) {
	h, ok := hashTicket(token)
	if !ok {
		return TicketBinding{}, ErrChallengeInvalid
	}
	row, err := store.New(tx).ConsumeTicket(ctx, h)
	if db.IsNoRows(err) {
		return TicketBinding{}, ErrChallengeInvalid
	}
	if err != nil {
		return TicketBinding{}, fmt.Errorf("auth: consume ticket: %w", err)
	}
	got := TicketBinding{Purpose: row.Purpose, UserID: deref(row.UserID), SessionID: derefInt(row.SessionID), AuthVersion: derefInt(row.AuthVersion)}
	if got != want || !row.ExpiresAt.After(s.clock.Now()) {
		return TicketBinding{}, ErrChallengeInvalid
	}
	return got, nil
}

// insertSudoTicket writes the sudo ticket of a session (no token, D9).
func (s *Service) insertSudoTicket(ctx context.Context, tx pgx.Tx, userID string, sessionID, authVersion int64, until time.Time) error {
	q := store.New(tx)
	if _, err := q.DeleteSessionSudo(ctx, &sessionID); err != nil {
		return err
	}
	if err := q.InsertTicket(ctx, store.InsertTicketParams{
		ID: ids.New(ids.Ticket), Purpose: PurposeSudo, UserID: &userID, SessionID: &sessionID,
		AuthVersion: &authVersion, CreatedAt: s.clock.Now(), ExpiresAt: until,
	}); err != nil {
		return fmt.Errorf("auth: sudo ticket: %w", err)
	}
	return nil
}

// requireSudo re-validates the acting session inside a transaction that
// holds the user row (av is the locked auth_version): it still exists, is
// authenticated with the user's auth_version (else ErrUnauthorized) and has
// a sudo ticket valid at now (else ErrSudoRequired).
func (s *Service) requireSudo(ctx context.Context, tx pgx.Tx, sess Session, av int64, now time.Time) error {
	q := store.New(tx)
	sv, err := q.ValidSessionVersion(ctx, store.ValidSessionVersionParams{ID: sess.ID, UserID: sess.User.ID, Now: now})
	if db.IsNoRows(err) || (err == nil && sv != av) {
		return ErrUnauthorized
	}
	if err != nil {
		return err
	}
	until, err := q.SessionSudo(ctx, &sess.ID)
	if db.IsNoRows(err) || (err == nil && !until.After(now)) {
		return ErrSudoRequired
	}
	return err
}

// hashTicket returns the SHA-256 of a well-formed ticket token.
func hashTicket(t secret.Secret) ([]byte, bool) {
	if t.Len() != TicketTokenLen {
		return nil, false
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(t.Reveal()); err != nil {
		return nil, false
	}
	h := sha256.Sum256(t.RevealBytes())
	return h[:], true
}

func optString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func optInt(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefInt(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}
