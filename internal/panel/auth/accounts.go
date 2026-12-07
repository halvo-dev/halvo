package auth

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Passwordless accounts, the CLI password and the user directory
// (SPEC-0005 D17, D23, D73, § Behavior 4.3).

// Username scheme of a passwordless account (D17, D73): the email's local
// part reduced to [a-z0-9_.-], leading characters outside [a-z0-9]
// stripped, padded to usernameMinBase, cut to usernameMaxBase, then "-" and
// usernameSuffixLen random base32 characters. The result always matches
// ^[a-z0-9][a-z0-9_.-]{2,31}$.
const (
	usernameMinBase   = 3
	usernameMaxBase   = 27
	usernameSuffixLen = 4
	// usernameAttempts bounds the collision retries of one find-or-create.
	usernameAttempts = 16

	directoryMinQuery = 2
	directoryMaxQuery = 254
)

// ErrUserNotFound answers SetPassword for an email without an account.
var ErrUserNotFound = errors.New("auth: no account with that email")

var suffixEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// randomSuffix returns usernameSuffixLen random lowercase base32 characters.
func randomSuffix() string {
	var b [5]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	return suffixEncoding.EncodeToString(b[:])[:usernameSuffixLen]
}

// UsernameBase is the part of a passwordless account's username before the
// random suffix, derived from a normalized email (D17, D73).
func UsernameBase(email string) string {
	local, _, _ := strings.Cut(email, "@")
	var b strings.Builder
	for _, r := range local {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '_' || r == '.' || r == '-':
			if b.Len() > 0 { // leading characters outside [a-z0-9] are stripped
				b.WriteRune(r)
			}
		}
	}
	base := b.String()
	for len(base) < usernameMinBase {
		base += "0"
	}
	return base[:min(len(base), usernameMaxBase)]
}

// FindOrCreateByEmail returns the user with that email or creates the
// passwordless setup_pending account of D17 inside tx (FOR KEY SHARE on the
// found row). created reports whether a row was inserted. The email is
// trimmed and lowercased; an invalid one is 422 at /email. Both paths read
// the email once under a lock; the created path inserts in addition (the
// response floor of D52 is the HTTP layer's).
func (s *Service) FindOrCreateByEmail(ctx context.Context, tx pgx.Tx, email string) (userID string, created bool, err error) {
	email = NormalizeIdentifier(email)
	if ValidateEmail(email) != nil || len(email) < 3 {
		return "", false, problem.Validation(problem.Field("/email", apierrors.ValidationFailed))
	}
	q := store.New(tx)
	base := UsernameBase(email)
	for range usernameAttempts {
		id, err := q.FindUserByEmailForKeyShare(ctx, email)
		if err == nil {
			return id, false, nil
		}
		if !db.IsNoRows(err) {
			return "", false, fmt.Errorf("auth: find user: %w", err)
		}
		// ON CONFLICT DO NOTHING waits for a concurrent insert of the same
		// email or username and then inserts nothing; the next loop pass
		// reads the committed row or tries another suffix.
		newID := ids.New(ids.User)
		n, err := q.InsertPasswordlessUser(ctx, store.InsertPasswordlessUserParams{
			ID: newID, Username: base + "-" + s.suffix(), Email: email, CreatedAt: s.clock.Now(),
		})
		if err != nil {
			return "", false, fmt.Errorf("auth: create passwordless user: %w", err)
		}
		if n == 1 {
			return newID, true, nil
		}
	}
	return "", false, errors.New("auth: no free username for a passwordless account")
}

func (s *Service) suffix() string {
	if s.suffixSource != nil {
		return s.suffixSource()
	}
	return randomSuffix()
}

// SetPassword sets a password for the CLI (`halvo user set-password`, D17,
// P-BASE-10), clears setup_pending, bumps auth_version and revokes like a
// password change (SPEC-0003 § Behavior 6.1): in one transaction the user
// row FOR UPDATE, the new hash with auth_version + 1, every session of the
// user deleted and the user revocation recorded. Without a wired revoker it
// fails closed.
func (s *Service) SetPassword(ctx context.Context, email string, password secret.Secret) error {
	if s.revoker == nil {
		return errors.New("auth: no revoker wired; refusing to set a password without revocation")
	}
	email = NormalizeIdentifier(email)
	if err := ValidateEmail(email); err != nil {
		return err
	}
	if err := ValidatePassword(password); err != nil {
		return err
	}
	hash, err := s.hashPassword(ctx, password)
	if err != nil {
		return err
	}
	var userID string
	var next int64
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		tq := store.New(tx)
		u, err := tq.LockUserByEmailForUpdate(ctx, email)
		if db.IsNoRows(err) {
			return ErrUserNotFound
		}
		if err != nil {
			return err
		}
		userID = u.ID
		now := s.clock.Now()
		next, err = tq.SetPassword(ctx, store.SetPasswordParams{PasswordHash: &hash, Now: &now, ID: u.ID, AuthVersion: u.AuthVersion})
		if err != nil {
			return err
		}
		if _, err := tq.DeleteUserSessions(ctx, u.ID); err != nil {
			return err
		}
		// SPEC-0008 D35: every open setup and reset token goes with it.
		if _, err := tq.DeleteOpenTokens(ctx, u.ID); err != nil {
			return err
		}
		return s.revoker.RevokeUser(ctx, tx, u.ID, next)
	})
	if errors.Is(err, ErrUserNotFound) {
		return ErrUserNotFound
	}
	if err != nil {
		return fmt.Errorf("auth: set password: %w", err)
	}
	s.logger.InfoContext(ctx, "password set by an administrator; every session and credential of the user revoked", "user_id", userID, "auth_version", next)
	return nil
}

// DirectoryUser is one entry of the user directory (D23).
type DirectoryUser struct {
	ID           string
	Username     string
	Email        string
	RootAdmin    bool
	SetupPending bool
	CreatedAt    time.Time
}

// Directory serves D23: a prefix search on username and email (trimmed and
// lowercased; empty lists every user, one character is 422 at /query),
// ordered by ID, at most 100 per page (limit 0 is the default page size).
// cursor is the opaque next cursor of the previous page ("" for the first);
// the returned cursor is "" on the last page.
func (s *Service) Directory(ctx context.Context, query, cursor string, limit int) ([]DirectoryUser, string, error) {
	q := NormalizeIdentifier(query)
	var fields []problem.FieldError
	if n := utf8.RuneCountInString(q); (n > 0 && n < directoryMinQuery) || len(q) > directoryMaxQuery || !utf8.ValidString(q) {
		fields = append(fields, problem.Field("/query", apierrors.ValidationFailed))
	}
	var limitPtr *int
	var cursorPtr *string
	if limit != 0 {
		limitPtr = &limit
	}
	if cursor != "" {
		cursorPtr = &cursor
	}
	after, n, err := page.Params(limitPtr, cursorPtr, ids.User)
	var pe *problem.Error
	if errors.As(err, &pe) {
		fields = append(fields, pe.Fields...)
	} else if err != nil {
		return nil, "", err
	}
	if len(fields) > 0 {
		return nil, "", problem.Validation(fields...)
	}
	rows, err := store.New(s.pool).DirectoryUsers(ctx, store.DirectoryUsersParams{
		Prefix: escapeLike(q), After: after, Max: int32(n + 1), //nolint:gosec // n ≤ page.MaxLimit
	})
	if err != nil {
		return nil, "", fmt.Errorf("auth: directory: %w", err)
	}
	next := ""
	if len(rows) > n {
		rows = rows[:n]
		next = *page.Cursor(rows[n-1].ID)
	}
	out := make([]DirectoryUser, 0, len(rows))
	for _, r := range rows {
		out = append(out, DirectoryUser{
			ID: r.ID, Username: r.Username, Email: r.Email, RootAdmin: r.RootAdmin, SetupPending: r.SetupPending, CreatedAt: r.CreatedAt,
		})
	}
	return out, next, nil
}

// escapeLike escapes the LIKE wildcards of a prefix (ESCAPE '\').
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
