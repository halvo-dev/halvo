package mail

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/mail/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The SPEC-0009 auth mails (D68, D77, D81, D82, D85, D96): the mail side of
// auth.AuthMailer, which app.go adapts. Every mail is written inside the
// caller's transaction. The email code and the email change link travel
// only as the secret of EnqueueAuth into mail.auth_payloads (envelope
// encrypted, deleted after the send); outbox data holds only the
// allowlisted values of templateKeys, never a code or a token, and nothing
// here logs either (D54, D82, S-13). Mails render in the recipient's
// language (D25, D81). The per-user security_notices toggle (auth-owned,
// D96) gates factor_added, factor_removed and email_change_notice;
// recovery_code_used and passkey_suspect cannot be turned off (§ Contract
// delta, Mail templates).

// AccountPrefs is the auth-owned per-user mail state (D96; 00075: the mail
// module reads it through auth, never the table).
type AccountPrefs interface {
	SecurityNotices(ctx context.Context, q db.DBTX, userID string) (bool, error)
	// StoredLanguage is the user's chosen language; ok is false without
	// a stored choice (auth.Service.StoredLanguage).
	StoredLanguage(ctx context.Context, q db.DBTX, userID string) (lang string, ok bool, err error)
}

// AuthMails writes the SPEC-0009 auth mails.
type AuthMails struct {
	Outbox *Outbox
	Prefs  AccountPrefs
}

// Email code purposes (SPEC-0009 D5, D64; auth.EmailCodeMfa, EmailCodeSudo).
const (
	CodePurposeMfa  = "mfa"
	CodePurposeSudo = "sudo"
)

// Factor kinds of factor_added and factor_removed (auth.FactorKind).
var factorKinds = []string{"totp", "email", "passkey"}

// errNoRecipient: the user is gone; the notice is not written.
var errNoRecipient = errors.New("mail: no recipient")

// locale is the user's mail language (D25, D81; SPEC-0013 D16).
func (a AuthMails) locale(ctx context.Context, tx pgx.Tx, userID string) (string, error) {
	return RecipientLocale(ctx, tx, a.Prefs, a.Outbox.Settings, userID, "")
}

// notices reports the user's security_notices toggle (default on).
func (a AuthMails) notices(ctx context.Context, tx pgx.Tx, userID string) (bool, error) {
	if a.Prefs == nil {
		return true, nil
	}
	on, err := a.Prefs.SecurityNotices(ctx, tx, userID)
	if err != nil {
		return false, fmt.Errorf("mail: security notices: %w", err)
	}
	return on, nil
}

// address is the user's current address, read through tx.
func address(ctx context.Context, tx pgx.Tx, userID string) (string, error) {
	row, err := store.New(tx).GetUserAddress(ctx, userID)
	if db.IsNoRows(err) {
		return "", errNoRecipient
	}
	if err != nil {
		return "", fmt.Errorf("mail: recipient: %w", err)
	}
	return row.Email, nil
}

// notice writes one token-less notice to the user (or to addr when set).
func (a AuthMails) notice(ctx context.Context, tx pgx.Tx, template, userID, addr string, data map[string]any) error {
	if addr == "" {
		var err error
		if addr, err = address(ctx, tx, userID); err != nil {
			return err
		}
	}
	loc, err := a.locale(ctx, tx, userID)
	if err != nil {
		return err
	}
	_, err = a.Outbox.Enqueue(ctx, tx, Message{Template: template, RecipientUserID: userID, RecipientAddress: addr, Locale: loc, Data: data, CauseActorID: userID})
	return err
}

// EmailCode mails an email MFA or sudo code to addr (email_mfa_code, auth
// lane; D5: no link). The code goes only into mail.auth_payloads.
func (a AuthMails) EmailCode(ctx context.Context, tx pgx.Tx, userID, addr, purpose string, code secret.Secret) error {
	if purpose != CodePurposeMfa && purpose != CodePurposeSudo {
		return fmt.Errorf("%w: email code purpose", ErrInvalidMessage)
	}
	if !emailCodePattern.MatchString(code.Reveal()) {
		return fmt.Errorf("%w: email code", ErrInvalidMessage)
	}
	loc, err := a.locale(ctx, tx, userID)
	if err != nil {
		return err
	}
	_, err = a.Outbox.EnqueueAuth(ctx, tx, Message{
		Template: "email_mfa_code", RecipientUserID: userID, RecipientAddress: addr, Locale: loc,
		Data: map[string]any{"purpose": purpose}, CauseActorID: userID,
	}, code)
	return err
}

// RecoveryCodeUsed tells the user a recovery code was used (D3; not
// subject to security_notices).
func (a AuthMails) RecoveryCodeUsed(ctx context.Context, tx pgx.Tx, userID string) error {
	return a.ignoreGone(a.notice(ctx, tx, "recovery_code_used", userID, "", nil))
}

// PasskeySuspect tells the user a passkey was refused as a possible clone
// (D6, D47; not subject to security_notices). The passkey is not named:
// its ID means nothing to the user, the security page lists it as suspect.
func (a AuthMails) PasskeySuspect(ctx context.Context, tx pgx.Tx, userID, _ string) error {
	return a.ignoreGone(a.notice(ctx, tx, "passkey_suspect", userID, "", nil))
}

// FactorChanged tells the user a second factor was added or removed,
// unless the user turned security notices off (D96).
func (a AuthMails) FactorChanged(ctx context.Context, tx pgx.Tx, userID, kind string, added bool) error {
	if !slices.Contains(factorKinds, kind) {
		return fmt.Errorf("%w: factor kind", ErrInvalidMessage)
	}
	on, err := a.notices(ctx, tx, userID)
	if err != nil || !on {
		return err
	}
	template := "factor_removed"
	if added {
		template = "factor_added"
	}
	return a.ignoreGone(a.notice(ctx, tx, template, userID, "", map[string]any{"factor_kind": kind}))
}

// EmailChange mails the confirmation link of an email change to the new
// address (email_change_confirm, auth lane, D46); the token goes only into
// mail.auth_payloads.
func (a AuthMails) EmailChange(ctx context.Context, tx pgx.Tx, userID, newAddress string, token secret.Secret) error {
	loc, err := a.locale(ctx, tx, userID)
	if err != nil {
		return err
	}
	_, err = a.Outbox.EnqueueAuth(ctx, tx, Message{
		Template: "email_change_confirm", RecipientUserID: userID, RecipientAddress: newAddress, Locale: loc, CauseActorID: userID,
	}, token)
	return err
}

// EmailChangeNotice tells the old address about a requested change (D33),
// unless the user turned security notices off (D96).
func (a AuthMails) EmailChangeNotice(ctx context.Context, tx pgx.Tx, userID, oldAddress, newAddress string) error {
	on, err := a.notices(ctx, tx, userID)
	if err != nil || !on {
		return err
	}
	data := map[string]any{}
	if ValidAddress(newAddress) {
		data["new_address"] = newAddress
	}
	return a.notice(ctx, tx, "email_change_notice", userID, oldAddress, data)
}

// ignoreGone drops a notice for a user that no longer exists.
func (AuthMails) ignoreGone(err error) error {
	if errors.Is(err, errNoRecipient) {
		return nil
	}
	return err
}
