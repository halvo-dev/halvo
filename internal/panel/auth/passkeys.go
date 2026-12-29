package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Passkeys (SPEC-0009 D1, D6, D7, D9, D38, D39, D47, D64, D90, D92;
// TASK-0082; T-B01, T-A02, S-09).
//
// github.com/go-webauthn/webauthn verifies the ceremonies; Halvo keeps
// every decision the library leaves to the relying party:
//
//   - The relying party is the public URL (SetPublicURL): RP ID = its host,
//     origin = its scheme and host. Passkeys exist only over HTTPS with a
//     domain name, or on localhost (passkey_unavailable otherwise).
//   - Every ceremony is a server-side row of auth.webauthn_challenges,
//     consumed by DELETE … RETURNING in its own statement before anything
//     else (single use: a refused or failed finish never leaves it usable),
//     then compared with the finish: purpose, the browser (SHA-256 of the
//     __Host-halvo_wa cookie), the RP ID and origin, the user-verification
//     requirement of the purpose and the expiry, and — in the transaction,
//     under the user row lock — the user, the session row and the user's
//     auth_version. The library's session state is only a carrier of the
//     challenge: RP ID, origin and the user-verification requirement are
//     always set from the purpose and the current relying party, so a
//     requirement never weakens between begin and finish.
//   - Attestation is none (D6, D12): a registration whose attestation
//     statement has another format is refused before any format verifier
//     runs. No metadata provider is configured, so the library never calls
//     out (go-webauthn/x/revoke is reached only through a metadata
//     provider).
//   - The counter policy (D47; go-webauthn v0.18.2 only warns): a new count
//     above the stored one is accepted, 0 after a stored 0 is accepted
//     (authenticators without a counter), every other count marks the
//     credential suspect in its own transaction, mails the user and
//     refuses it (passkey_suspect). The new count is stored by a
//     compare-and-set on the stored one in the transaction that accepts
//     the assertion; a response that loses it is refused
//     (challenge_invalid).
//
// Lock order (D31, D58): auth.users, auth.sessions, auth.tickets, the
// attempt counters, auth.passkeys.

// Passkey limits (SPEC-0009 § Limits).
const (
	// PasskeyChallengeTTL is the lifetime of a begun ceremony (D6).
	PasskeyChallengeTTL = 5 * time.Minute
	// PasskeyLimit is the number of passkeys per user (D6).
	PasskeyLimit = 20
	// PasskeyNameMax bounds a passkey's name in characters (D6).
	PasskeyNameMax = 64
	// PasskeyRPName is the relying party's display name.
	PasskeyRPName = "Halvo"
	// PasskeyLoginBeginsPerIP bounds the usernameless challenges a client
	// IP (/64 for IPv6) may begin per PasskeyLoginBeginWindow (S-09: rows
	// of unauthenticated callers are bounded; never a global key).
	PasskeyLoginBeginsPerIP = 30
	PasskeyLoginBeginWindow = time.Minute

	// BrowserBindingLen is the base64url length of a __Host-halvo_wa
	// cookie value (32 random bytes).
	BrowserBindingLen  = 43
	browserBindingSize = 32
	webauthnHandleSize = 32
	maxSessionData     = 4096
	maxCredentialID    = 1023
	maxPublicKey       = 2048
)

// HookWebAuthnVerified runs after the assertion of a sign-in verified and
// before the transaction that takes the user row and stores the sign count
// with a compare-and-set (race tests, AC-08).
const HookWebAuthnVerified = "auth.webauthn.verified"

// Challenge purposes of auth.webauthn_challenges (D47).
const (
	passkeyLogin        = "login"
	passkeySecondFactor = "second_factor"
	passkeySudo         = "sudo"
	passkeyRegister     = "register"
)

// Errors of the passkey services.
var (
	// ErrPasskeyUnavailable: the public URL is neither HTTPS with a domain
	// name nor localhost (D6).
	ErrPasskeyUnavailable = problem.New(apierrors.PasskeyUnavailable, "Passkeys need the panel to be served over HTTPS (or on localhost).")
	// ErrPasskeySuspect: the credential's sign count went backwards (D47).
	ErrPasskeySuspect = problem.New(apierrors.PasskeySuspect, "This passkey was refused because it may have been copied. Remove it and register it again.")
	// ErrPasskeyLimit: the user has PasskeyLimit passkeys (D6).
	ErrPasskeyLimit = problem.New(apierrors.PasskeyLimitReached, "You have reached the limit of 20 passkeys.")
	// ErrPasskeyNotFound: no passkey of the user has this ID.
	ErrPasskeyNotFound = problem.New(apierrors.NotFound, "This passkey does not exist.")
	// ErrPasskeyExists: the credential is already registered.
	ErrPasskeyExists = problem.New(apierrors.Conflict, "This passkey is already registered.")
	// ErrLastLoginMethod: removing the account's last login method (D14).
	ErrLastLoginMethod = problem.New(apierrors.IdentityLastLoginMethod, "This is the last way to sign in to your account. Set a password, add another passkey or link another account first.")

	// errAssertionFailed: the assertion did not verify (signature, origin,
	// RP ID, flags, an unknown credential, a malformed response).
	errAssertionFailed = errors.New("auth: passkey assertion failed")
)

// errSuspect is a verified assertion whose credential must be refused as
// suspect; the caller marks it in a transaction of its own.
type errSuspect struct{ passkeyID string }

func (e *errSuspect) Error() string { return "auth: suspect passkey " + e.passkeyID }

// relyingParty is the passkey configuration of the public URL (D6).
type relyingParty struct {
	id     string
	origin string
	wa     *webauthn.WebAuthn
}

// SetPublicURL wires the public URL as the relying party (set once at
// startup, app.go; D6, D76): RP ID = its host, origin = scheme://host[:port].
// It is also the base of the IdP redirect URI (D13, TASK-0083).
// A URL that is neither HTTPS with a domain name nor http(s) on localhost
// (or nil) leaves passkeys unavailable (passkey_unavailable).
func (s *Service) SetPublicURL(u *url.URL) {
	s.publicURLSource.Store(nil)
	s.publicURLTxSource.Store(nil)
	if u != nil {
		c := *u
		s.publicURL.Store(&c)
	} else {
		s.publicURL.Store(nil)
	}
	rp, err := newRelyingParty(u)
	if err != nil {
		s.rp.Store(nil)
		if u != nil {
			s.logger.Warn("passkeys are unavailable", "reason", err.Error())
		}
		return
	}
	s.rp.Store(rp)
}

// SetPublicURLSource wires the current DB setting, once before serving.
// URL read failures make URL-dependent authentication fail closed.
type publicURLSource func() (*url.URL, error)

func (s *Service) SetPublicURLSource(source func() (*url.URL, error)) {
	s.publicURLTxSource.Store(nil)
	if source == nil {
		s.publicURLSource.Store(nil)
		return
	}
	fn := publicURLSource(source)
	s.publicURLSource.Store(&fn)
}

func (s *Service) currentPublicURL() *url.URL {
	if source := s.publicURLSource.Load(); source != nil {
		u, err := (*source)()
		if err != nil {
			return nil
		}
		return u
	}
	return s.publicURL.Load()
}

// PasskeyRP returns the RP ID and origin passkeys are bound to; ok is false
// while passkeys are unavailable.
func (s *Service) PasskeyRP() (rpID, origin string, ok bool) {
	rp, err := s.relyingParty()
	if err != nil {
		return "", "", false
	}
	return rp.id, rp.origin, true
}

func newRelyingParty(u *url.URL) (*relyingParty, error) {
	if u == nil {
		return nil, errors.New("no public URL")
	}
	u, err := config.CanonicalOrigin(u.Scheme + "://" + u.Host)
	if err != nil {
		return nil, err
	}
	host := u.Hostname()
	scheme := u.Scheme
	local := host == "localhost" || strings.HasSuffix(host, ".localhost")
	switch {
	case host == "" || net.ParseIP(host) != nil:
		return nil, errors.New("the public URL's host is not a domain name")
	case scheme == "https":
	case scheme == "http" && local:
	default:
		return nil, errors.New("the public URL is not HTTPS (or localhost)")
	}
	origin := scheme + "://" + host
	if p := u.Port(); p != "" && (scheme != "https" || p != "443") && (scheme != "http" || p != "80") {
		origin += ":" + p
	}
	wa, err := webauthn.New(&webauthn.Config{
		RPID: host, RPDisplayName: PasskeyRPName, RPOrigins: []string{origin},
		AttestationPreference: protocol.PreferNoAttestation,
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Timeout: PasskeyChallengeTTL, TimeoutUVD: PasskeyChallengeTTL},
			Registration: webauthn.TimeoutConfig{Timeout: PasskeyChallengeTTL, TimeoutUVD: PasskeyChallengeTTL},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("relying party: %w", err)
	}
	return &relyingParty{id: host, origin: origin, wa: wa}, nil
}

func (s *Service) relyingParty() (*relyingParty, error) {
	if s.publicURLSource.Load() != nil {
		u := s.currentPublicURL()
		if u == nil {
			return nil, ErrPasskeyUnavailable
		}
		if rp := s.rp.Load(); rp != nil && rp.origin == u.Scheme+"://"+u.Host {
			return rp, nil
		}
		rp, err := newRelyingParty(u)
		if err != nil {
			return nil, ErrPasskeyUnavailable
		}
		s.rp.Store(rp)
		return rp, nil
	}
	rp := s.rp.Load()
	if rp == nil {
		return nil, ErrPasskeyUnavailable
	}
	return rp, nil
}

// NewBrowserBinding draws the value of a new __Host-halvo_wa cookie: the
// browser a ceremony is bound to (D47).
func NewBrowserBinding() secret.Secret {
	var b [browserBindingSize]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	return secret.New(base64.RawURLEncoding.EncodeToString(b[:]))
}

// ValidBrowserBinding reports whether b is a well-formed cookie value.
func ValidBrowserBinding(b secret.Secret) bool {
	_, ok := hashBrowser(b)
	return ok
}

func hashBrowser(b secret.Secret) ([]byte, bool) {
	if b.Len() != BrowserBindingLen {
		return nil, false
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(b.Reveal()); err != nil {
		return nil, false
	}
	h := sha256.Sum256(b.RevealBytes())
	return h[:], true
}

// purposeUV is the user-verification requirement of a purpose (D47):
// preferred only as a second factor.
func purposeUV(purpose string) protocol.UserVerificationRequirement {
	if purpose == passkeySecondFactor {
		return protocol.VerificationPreferred
	}
	return protocol.VerificationRequired
}

// waUser is an account as the library sees it.
type waUser struct {
	handle []byte
	name   string
	creds  []webauthn.Credential
}

func (u waUser) WebAuthnID() []byte                         { return u.handle }
func (u waUser) WebAuthnName() string                       { return u.name }
func (u waUser) WebAuthnDisplayName() string                { return u.name }
func (u waUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

// credentialOf is the library's credential record of a stored passkey.
func credentialOf(p store.ListUserPasskeysRow) webauthn.Credential {
	transports := make([]protocol.AuthenticatorTransport, 0, len(p.Transports))
	for _, t := range p.Transports {
		transports = append(transports, protocol.AuthenticatorTransport(t))
	}
	return webauthn.Credential{
		ID: p.CredentialID, PublicKey: p.PublicKey, AttestationType: "none", AttestationFormat: "none", Transport: transports,
		Flags:         webauthn.CredentialFlags{UserPresent: true, BackupEligible: p.BackupEligible, BackupState: p.BackupState},
		Authenticator: webauthn.Authenticator{AAGUID: p.Aaguid, SignCount: uint32(max(min(p.SignCount, 1<<32-1), 0))},
	}
}

func descriptors(rows []store.ListUserPasskeysRow) []protocol.CredentialDescriptor {
	out := make([]protocol.CredentialDescriptor, 0, len(rows))
	for _, p := range rows {
		c := credentialOf(p)
		out = append(out, c.Descriptor())
	}
	return out
}

// PasskeyOptions is a begun ceremony: the challenge row's ID and expiry and
// the options for navigator.credentials (Request for an assertion,
// Creation for a registration).
type PasskeyOptions struct {
	ChallengeID string
	ExpiresAt   time.Time
	Request     *protocol.PublicKeyCredentialRequestOptions
	Creation    *protocol.PublicKeyCredentialCreationOptions
}

// challengeBinding is what a challenge row is bound to besides the browser.
type challengeBinding struct {
	purpose     string
	userID      string
	sessionID   int64
	ticketID    string
	authVersion int64
}

// storeChallenge writes the challenge of a begun ceremony; a session's
// older challenge of the same purpose is replaced (at most one open per
// session and purpose: every user-bound begin holds the session row or the
// user row FOR UPDATE, and a unique index enforces it).
func (s *Service) storeChallenge(ctx context.Context, dbtx db.DBTX, rp *relyingParty, b challengeBinding, browser []byte, sd *webauthn.SessionData) (string, time.Time, error) {
	carrier := *sd
	// The allowed credentials are the user's at the finish; RP ID, origin
	// and the user-verification requirement are set from the purpose.
	carrier.AllowedCredentialIDs = nil
	carrier.Expires = time.Time{}
	data, err := json.Marshal(carrier)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("auth: passkey session data: %w", err)
	}
	if len(data) > maxSessionData {
		return "", time.Time{}, errors.New("auth: passkey session data too large")
	}
	q := store.New(dbtx)
	if b.sessionID != 0 {
		if _, err := q.DeleteSessionWebauthnChallenges(ctx, store.DeleteSessionWebauthnChallengesParams{SessionID: &b.sessionID, Purpose: b.purpose}); err != nil {
			return "", time.Time{}, fmt.Errorf("auth: passkey challenge: %w", err)
		}
	}
	now := s.clock.Now()
	id := ids.New(ids.WebAuthnChallenge)
	exp := now.Add(PasskeyChallengeTTL)
	if err := q.InsertWebauthnChallenge(ctx, store.InsertWebauthnChallengeParams{
		ID: id, Purpose: b.purpose, UserID: optString(b.userID), SessionID: optInt(b.sessionID), TicketID: optString(b.ticketID),
		BrowserBinding: browser, AuthVersion: optInt(b.authVersion), RpID: rp.id, Origin: rp.origin,
		UserVerification: string(purposeUV(b.purpose)), SessionData: data, CreatedAt: now, ExpiresAt: exp,
	}); err != nil {
		return "", time.Time{}, fmt.Errorf("auth: passkey challenge: %w", err)
	}
	return id, exp, nil
}

// consumeChallenge uses up the challenge id in a statement of its own
// (committed at once) and checks what needs no lock: the purpose, the
// browser, the RP ID and origin of the current relying party, the
// user-verification requirement of the purpose and the expiry. The result
// carries the library session state with RP ID, origin and requirement
// set from the purpose. Every mismatch is ErrChallengeInvalid.
func (s *Service) consumeChallenge(ctx context.Context, rp *relyingParty, id, purpose string, browser secret.Secret) (store.AuthWebauthnChallenge, webauthn.SessionData, error) {
	var zero webauthn.SessionData
	bh, ok := hashBrowser(browser)
	if !ok || !ids.Valid(ids.WebAuthnChallenge, id) {
		return store.AuthWebauthnChallenge{}, zero, ErrChallengeInvalid
	}
	row, err := store.New(s.pool).ConsumeWebauthnChallenge(ctx, id)
	if db.IsNoRows(err) {
		return store.AuthWebauthnChallenge{}, zero, ErrChallengeInvalid
	}
	if err != nil {
		return store.AuthWebauthnChallenge{}, zero, fmt.Errorf("auth: passkey challenge: %w", err)
	}
	uv := purposeUV(purpose)
	if row.Purpose != purpose || subtle.ConstantTimeCompare(row.BrowserBinding, bh) != 1 || row.RpID != rp.id ||
		row.Origin != rp.origin || row.UserVerification != string(uv) || !row.ExpiresAt.After(s.clock.Now()) {
		return store.AuthWebauthnChallenge{}, zero, ErrChallengeInvalid
	}
	var sd webauthn.SessionData
	if err := json.Unmarshal(row.SessionData, &sd); err != nil || sd.Challenge == "" {
		return store.AuthWebauthnChallenge{}, zero, ErrChallengeInvalid
	}
	sd.RelyingPartyID = rp.id
	sd.Origin = rp.origin
	sd.UserVerification = uv
	sd.AllowedCredentialIDs = nil
	sd.Expires = time.Time{}
	sd.Mediation = protocol.MediationDefault
	return row, sd, nil
}

// boundTo checks the user and session binding of a consumed challenge.
func boundTo(row store.AuthWebauthnChallenge, sess Session) error {
	if deref(row.UserID) != sess.User.ID || derefInt(row.SessionID) != sess.ID || sess.ID == 0 {
		return ErrChallengeInvalid
	}
	return nil
}

// userPasskeys loads a user's handle and credentials as the library's user.
func (s *Service) userPasskeys(ctx context.Context, dbtx db.DBTX, userID, username string) (waUser, []store.ListUserPasskeysRow, error) {
	q := store.New(dbtx)
	handle, err := q.GetWebauthnHandle(ctx, userID)
	if err != nil {
		return waUser{}, nil, fmt.Errorf("auth: passkey handle: %w", err)
	}
	rows, err := q.ListUserPasskeys(ctx, userID)
	if err != nil {
		return waUser{}, nil, fmt.Errorf("auth: passkeys: %w", err)
	}
	rpID, _, _ := s.PasskeyRP()
	rows = slices.DeleteFunc(rows, func(p store.ListUserPasskeysRow) bool { return p.RpID != rpID || rpID == "" })
	u := waUser{handle: handle, name: username, creds: make([]webauthn.Credential, 0, len(rows))}
	for _, p := range rows {
		u.creds = append(u.creds, credentialOf(p))
	}
	return u, rows, nil
}

// ensureHandle returns the user's WebAuthn handle, assigning one on first
// use (the caller holds the user row FOR UPDATE).
func (s *Service) ensureHandle(ctx context.Context, tx pgx.Tx, userID string) ([]byte, error) {
	q := store.New(tx)
	h, err := q.GetWebauthnHandle(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("auth: passkey handle: %w", err)
	}
	if len(h) == webauthnHandleSize {
		return h, nil
	}
	h = make([]byte, webauthnHandleSize)
	_, _ = rand.Read(h) // crypto/rand.Read never returns an error
	if _, err := q.AssignWebauthnHandle(ctx, store.AssignWebauthnHandleParams{Handle: h, ID: userID}); err != nil {
		return nil, fmt.Errorf("auth: passkey handle: %w", err)
	}
	return q.GetWebauthnHandle(ctx, userID)
}

// verifiedAssertion is an assertion the library verified: the stored
// passkey it used, the new count and backup state.
type verifiedAssertion struct {
	passkey     store.ListUserPasskeysRow
	count       uint32
	backupState bool
}

// parseAssertion parses an AuthenticationResponseJSON; a malformed one is
// errAssertionFailed.
func parseAssertion(raw []byte) (*protocol.ParsedCredentialAssertionData, error) {
	parsed, err := protocol.ParseCredentialRequestResponseBytes(raw)
	if err != nil {
		return nil, errAssertionFailed
	}
	return parsed, nil
}

// checkAssertion verifies parsed against the user's credentials with the
// library (signature, challenge, RP ID, origin, UP and — when the purpose
// requires it — UV, backup flags), then applies Halvo's policy: a suspect
// credential and a sign count that does not advance over a stored non-zero
// one are *errSuspect; anything that did not verify is errAssertionFailed.
func (s *Service) checkAssertion(rp *relyingParty, sd webauthn.SessionData, u waUser, rows []store.ListUserPasskeysRow, parsed *protocol.ParsedCredentialAssertionData) (verifiedAssertion, error) {
	if len(u.handle) != webauthnHandleSize || len(rows) == 0 {
		return verifiedAssertion{}, errAssertionFailed
	}
	var err error
	if len(sd.UserID) == 0 {
		_, _, err = rp.wa.ValidatePasskeyLogin(func(_, userHandle []byte) (webauthn.User, error) {
			if subtle.ConstantTimeCompare(userHandle, u.handle) != 1 {
				return nil, errAssertionFailed
			}
			return u, nil
		}, sd, parsed)
	} else {
		_, err = rp.wa.ValidateLogin(u, sd, parsed)
	}
	if err != nil {
		return verifiedAssertion{}, errAssertionFailed
	}
	i := slices.IndexFunc(rows, func(p store.ListUserPasskeysRow) bool { return bytes.Equal(p.CredentialID, parsed.RawID) })
	if i < 0 {
		return verifiedAssertion{}, errAssertionFailed
	}
	p := rows[i]
	count := parsed.Response.AuthenticatorData.Counter
	if p.Suspect || !CounterAccepted(p.SignCount, count) {
		return verifiedAssertion{}, &errSuspect{passkeyID: p.ID}
	}
	return verifiedAssertion{passkey: p, count: count, backupState: parsed.Response.AuthenticatorData.Flags.HasBackupState()}, nil
}

// CounterAccepted is the counter policy of D47: a count above the stored
// one, or 0 after a stored 0 (authenticators without a counter); a count
// at or below a stored non-zero count (equal counts included) is refused.
func CounterAccepted(stored int64, count uint32) bool {
	return int64(count) > stored || (count == 0 && stored == 0)
}

// usePasskey stores the verified assertion's count with the compare-and-set
// of D47 inside tx; a lost compare-and-set is ErrChallengeInvalid.
func (s *Service) usePasskey(ctx context.Context, tx pgx.Tx, a verifiedAssertion) error {
	n, err := store.New(tx).UsePasskey(ctx, store.UsePasskeyParams{
		NewCount: int64(a.count), BackupState: a.backupState && a.passkey.BackupEligible, Now: s.clock.Now(),
		ID: a.passkey.ID, StoredCount: a.passkey.SignCount,
	})
	if err != nil {
		return fmt.Errorf("auth: passkey use: %w", err)
	}
	if n != 1 {
		return ErrChallengeInvalid
	}
	return nil
}

// markSuspect marks the passkey of a refused assertion suspect in a
// transaction of its own (the refusal must not undo it), records
// account:passkey.suspect and mails the user (D6, D47); it returns
// ErrPasskeySuspect.
func (s *Service) markSuspect(ctx context.Context, userID, passkeyID string, c Client) error {
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		locked, err := q.LockUserForShare(ctx, userID)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		name, err := q.MarkPasskeySuspect(ctx, store.MarkPasskeySuspectParams{ID: passkeyID, UserID: userID})
		if db.IsNoRows(err) {
			return nil // already suspect (or gone): refused without a second event
		}
		if err != nil {
			return err
		}
		if err := s.recordPasskey(ctx, tx, activity.AccountPasskeySuspect, userID, passkeyID, locked.RootAdmin, c,
			activity.AccountPasskeySuspectProperties{Name: name}); err != nil {
			return err
		}
		return s.noticeMail(ctx, tx, "passkey_suspect", userID, func(ctx context.Context, tx pgx.Tx) error {
			return s.mailer.SendPasskeySuspect(ctx, tx, userID, passkeyID)
		})
	})
	if err != nil {
		return fmt.Errorf("auth: mark passkey suspect: %w", err)
	}
	s.logger.WarnContext(ctx, "passkey refused as suspect (sign count did not advance)", "user_id", userID, "passkey_id", passkeyID)
	return ErrPasskeySuspect
}

// recordPasskey records an account:passkey.* event with the passkey as
// second subject.
func (s *Service) recordPasskey(ctx context.Context, tx pgx.Tx, name activity.Name, userID, passkeyID string, isAdmin bool, c Client, p interface {
	Build() (map[string]any, error)
},
) error {
	props, err := p.Build()
	if err != nil {
		return err
	}
	ev := userEvent(name, userID, c, props)
	ev.Actor.IsAdmin = isAdmin
	ev.Subjects = append(ev.Subjects, activity.Subject{Type: "passkey", ID: passkeyID})
	return s.record(ctx, tx, ev)
}

// suspectErr turns an *errSuspect into the marked refusal.
func (s *Service) suspectErr(ctx context.Context, err error, userID string, c Client) error {
	if se, ok := errors.AsType[*errSuspect](err); ok {
		return s.markSuspect(ctx, userID, se.passkeyID, c)
	}
	return err
}

// The usernameless login (D1, D6, D34, D39, S-09).

// BeginPasskeyLogin begins a usernameless login (POST
// /api/client/auth/passkey/options): a discoverable-credential challenge
// with user verification required, bound to the browser only. The same
// answer for every caller (D34); at most PasskeyLoginBeginsPerIP per
// client IP and minute.
func (s *Service) BeginPasskeyLogin(ctx context.Context, browser secret.Secret, c Client) (*PasskeyOptions, error) {
	rp, err := s.relyingParty()
	if err != nil {
		return nil, err
	}
	bh, ok := hashBrowser(browser)
	if !ok {
		return nil, errors.New("auth: malformed browser binding")
	}
	allowed, retry, err := s.passkeyIP.Allow(ctx, ipSubject(c.IP))
	if err != nil {
		return nil, fmt.Errorf("auth: passkey rate limit: %w", err)
	}
	if !allowed {
		return nil, problem.RateLimited(retry)
	}
	opts, sd, err := rp.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, fmt.Errorf("auth: begin passkey login: %w", err)
	}
	id, exp, err := s.storeChallenge(ctx, s.pool, rp, challengeBinding{purpose: passkeyLogin}, bh, sd)
	if err != nil {
		return nil, err
	}
	return &PasskeyOptions{ChallengeID: id, ExpiresAt: exp, Request: &opts.Response}, nil
}

// PasskeyLoginInput is one usernameless login finish.
type PasskeyLoginInput struct {
	ChallengeID string
	// Credential is the AuthenticationResponseJSON.
	Credential []byte
	Browser    secret.Secret
	Client     Client
	// Presented is a session token the client sent along; that session is
	// replaced (§ Access matrix, primary login).
	Presented secret.Secret
}

// FinishPasskeyLogin finishes a usernameless login (POST
// /api/client/auth/passkey/verify): a user-verified passkey is both
// factors, so the session is created through EstablishSession as
// authenticated (D1, D39). An unknown credential, a failed assertion and an
// unknown user handle answer ErrInvalidCredentials after the response
// floor (D34) and count on the client IP's login lockout (S-09); a
// challenge of another purpose or browser, a used or expired one is
// ErrChallengeInvalid; a suspect credential ErrPasskeySuspect.
func (s *Service) FinishPasskeyLogin(ctx context.Context, in PasskeyLoginInput) (*LoginResult, error) {
	start := s.clock.Now()
	rp, err := s.relyingParty()
	if err != nil {
		return nil, err
	}
	q := store.New(s.pool)
	ipKey := counterKey("ip", ipSubject(in.Client.IP))
	if err := s.checkLockout(ctx, q, ipKey, ipKey); err != nil {
		return nil, err
	}
	_, sd, err := s.consumeChallenge(ctx, rp, in.ChallengeID, passkeyLogin, in.Browser)
	if err != nil {
		return nil, err
	}
	fail := func(userID string) (*LoginResult, error) {
		if err := s.recordFailure(ctx, q, ipKey, "ip", IPThreshold, s.clock.Now()); err != nil {
			return nil, err
		}
		if err := s.recordLoginFailed(ctx, userID, in.Client); err != nil {
			return nil, err
		}
		if err := s.WaitFloor(ctx, start); err != nil {
			return nil, err
		}
		return nil, ErrInvalidCredentials
	}
	parsed, err := parseAssertion(in.Credential)
	if err != nil || len(parsed.Response.UserHandle) != webauthnHandleSize {
		return fail("")
	}
	acct, err := q.UserByWebauthnHandle(ctx, parsed.Response.UserHandle)
	if db.IsNoRows(err) {
		return fail("")
	}
	if err != nil {
		return nil, fmt.Errorf("auth: passkey user: %w", err)
	}
	u, rows, err := s.userPasskeys(ctx, s.pool, acct.ID, acct.Username)
	if err != nil {
		return nil, err
	}
	a, err := s.checkAssertion(rp, sd, u, rows, parsed)
	if errors.Is(err, errAssertionFailed) {
		return fail(acct.ID)
	}
	if err != nil {
		return nil, s.suspectErr(ctx, err, acct.ID, in.Client)
	}
	s.Hooks.Run(ctx, HookWebAuthnVerified)
	var res *LoginResult
	user := User{ID: acct.ID, Username: acct.Username, Email: acct.Email, RootAdmin: acct.RootAdmin}
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		locked, err := store.New(tx).LockUserForSignIn(ctx, acct.ID)
		if db.IsNoRows(err) || (err == nil && locked.AuthVersion != acct.AuthVersion) {
			return errVersionRace
		}
		if err != nil {
			return err
		}
		if err := s.usePasskey(ctx, tx, a); err != nil {
			return err
		}
		res, err = s.EstablishSession(ctx, tx, EstablishInput{
			User: user, Method: MethodPasskey, Satisfied: FactorSet{SatisfiedPasskeyUV},
			Client: in.Client, AuthVersion: acct.AuthVersion, Replace: in.Presented,
		})
		if err != nil {
			return err
		}
		props, err := activity.AuthLoginProperties{Method: MethodPasskey}.Build()
		if err != nil {
			return err
		}
		ev := userEvent(activity.AuthLogin, acct.ID, in.Client, props)
		ev.Actor.IsAdmin = locked.RootAdmin
		return s.record(ctx, tx, ev)
	})
	if errors.Is(err, errVersionRace) {
		// A password change or revocation committed after the snapshot: the
		// answer of a wrong credential, not counted (as Login, SPEC-0003 D28).
		if err := s.WaitFloor(ctx, start); err != nil {
			return nil, err
		}
		return nil, ErrInvalidCredentials
	}
	if errors.Is(err, ErrAccountSuspended) {
		// SPEC-0009 D51 (TASK-0155): a suspended account answers after the
		// same floor as a failed assertion.
		if err := s.WaitFloor(ctx, start); err != nil {
			return nil, err
		}
		return nil, ErrAccountSuspended
	}
	if err != nil {
		return nil, mfaErr(err)
	}
	return res, nil
}

// The second factor (D1, D4, D7, D38, D39).

// BeginMfaPasskey begins a passkey second-factor assertion of an
// mfa_pending session (POST /api/client/auth/mfa/passkey/options): user
// verification preferred, bound to the session, the user, the browser and
// the user's auth_version. A user without passkeys is ErrMfaRequired; a
// locked attempt gate mfa_locked (D4).
func (s *Service) BeginMfaPasskey(ctx context.Context, sess Session, browser secret.Secret, c Client) (*PasskeyOptions, error) {
	if sess.ID == 0 || sess.State != StateMfaPending {
		return nil, ErrMfaRequired
	}
	return s.beginAssertion(ctx, sess, browser, c, passkeySecondFactor, func(q *store.Queries, now time.Time) (int64, error) {
		row, err := q.LockSessionForUpdate(ctx, store.LockSessionForUpdateParams{ID: sess.ID, UserID: sess.User.ID, Now: now})
		if db.IsNoRows(err) {
			return 0, ErrUnauthorized
		}
		if err != nil {
			return 0, err
		}
		if row.State != StateMfaPending {
			return 0, ErrMfaRequired
		}
		return row.AuthVersion, nil
	})
}

// BeginSudoPasskey begins a passkey sudo assertion of an authenticated
// session (POST /api/client/auth/sudo/passkey/options, D9, D64): user
// verification required; finished through EnterSudoPasskey.
func (s *Service) BeginSudoPasskey(ctx context.Context, sess Session, browser secret.Secret, c Client) (*PasskeyOptions, error) {
	if sess.ID == 0 || sess.State != StateAuthenticated {
		return nil, ErrMfaRequired
	}
	return s.beginAssertion(ctx, sess, browser, c, passkeySudo, func(q *store.Queries, now time.Time) (int64, error) {
		row, err := q.LockSessionForUpdate(ctx, store.LockSessionForUpdateParams{ID: sess.ID, UserID: sess.User.ID, Now: now})
		if db.IsNoRows(err) {
			return 0, ErrUnauthorized
		}
		if err != nil {
			return 0, err
		}
		if row.State != StateAuthenticated {
			return 0, ErrMfaRequired
		}
		return row.AuthVersion, nil
	})
}

// beginAssertion is the begin of a user-bound assertion: the attempt gate
// must be open, the session (session locks its row FOR UPDATE and returns
// its auth_version, so concurrent begins of one session serialize and the
// replacement leaves one open challenge) must still be valid with the
// user's auth_version, and the user must have passkeys.
func (s *Service) beginAssertion(ctx context.Context, sess Session, browser secret.Secret, c Client, purpose string,
	session func(*store.Queries, time.Time) (int64, error),
) (*PasskeyOptions, error) {
	rp, err := s.relyingParty()
	if err != nil {
		return nil, err
	}
	bh, ok := hashBrowser(browser)
	if !ok {
		return nil, errors.New("auth: malformed browser binding")
	}
	if err := s.mfaLockedCheck(ctx, s.pool, sess.User.ID, c.IP); err != nil {
		return nil, err
	}
	var out *PasskeyOptions
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		locked, err := q.LockUserForShare(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		av, err := session(q, s.clock.Now())
		if err != nil {
			return err
		}
		if av != locked.AuthVersion {
			return ErrUnauthorized
		}
		u, rows, err := s.userPasskeys(ctx, tx, sess.User.ID, sess.User.Username)
		if err != nil {
			return err
		}
		if len(rows) == 0 || len(u.handle) != webauthnHandleSize {
			return ErrMfaRequired
		}
		opts, sd, err := rp.wa.BeginLogin(u, webauthn.WithUserVerification(purposeUV(purpose)))
		if err != nil {
			return fmt.Errorf("auth: begin passkey assertion: %w", err)
		}
		id, exp, err := s.storeChallenge(ctx, tx, rp, challengeBinding{
			purpose: purpose, userID: sess.User.ID, sessionID: sess.ID, authVersion: locked.AuthVersion,
		}, bh, sd)
		if err != nil {
			return err
		}
		out = &PasskeyOptions{ChallengeID: id, ExpiresAt: exp, Request: &opts.Response}
		return nil
	})
	if err != nil {
		return nil, mfaErr(err)
	}
	return out, nil
}

// assertionCheck is the codeCheck of a passkey assertion for the MFA step
// and sudo: the challenge's auth_version must be the locked one (else
// ErrChallengeInvalid), then the assertion must verify (false: a failed
// attempt, counted) and the count is stored by the compare-and-set.
func (s *Service) assertionCheck(rp *relyingParty, row store.AuthWebauthnChallenge, sd webauthn.SessionData, sess Session, parsed *protocol.ParsedCredentialAssertionData) codeCheck {
	return func(ctx context.Context, tx pgx.Tx) (bool, error) {
		q := store.New(tx)
		locked, err := q.LockUserForShare(ctx, sess.User.ID)
		if err != nil {
			return false, err
		}
		if derefInt(row.AuthVersion) != locked.AuthVersion {
			return false, ErrChallengeInvalid
		}
		if parsed == nil {
			return false, nil
		}
		u, rows, err := s.userPasskeys(ctx, tx, sess.User.ID, sess.User.Username)
		if err != nil {
			return false, err
		}
		a, err := s.checkAssertion(rp, sd, u, rows, parsed)
		if errors.Is(err, errAssertionFailed) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return true, s.usePasskey(ctx, tx, a)
	}
}

// VerifyMfaPasskey completes the pending session with a passkey assertion
// (POST /api/client/auth/mfa/passkey/verify): the challenge must be a
// second_factor challenge of this session, browser and user; a failed
// assertion counts on the attempt gate (D4) and answers
// ErrChallengeInvalid.
func (s *Service) VerifyMfaPasskey(ctx context.Context, sess Session, challengeID string, credential []byte, browser secret.Secret, c Client) (*LoginResult, error) {
	if sess.ID == 0 || sess.State != StateMfaPending {
		return nil, ErrMfaRequired
	}
	rp, err := s.relyingParty()
	if err != nil {
		return nil, err
	}
	row, sd, err := s.consumeChallenge(ctx, rp, challengeID, passkeySecondFactor, browser)
	if err != nil {
		return nil, err
	}
	if err := boundTo(row, sess); err != nil {
		return nil, err
	}
	parsed, _ := parseAssertion(credential) // nil: a failed attempt
	res, err := s.mfaStep(ctx, sess, FactorPasskey, SatisfiedPasskey, string(FactorPasskey), c, s.assertionCheck(rp, row, sd, sess, parsed), nil)
	if errors.Is(err, ErrMfaInvalid) {
		return nil, ErrChallengeInvalid
	}
	if err != nil {
		return nil, s.suspectErr(ctx, unwrapSuspect(err), sess.User.ID, c)
	}
	return res, nil
}

// EnterSudoPasskey enters sudo mode with a user-verified passkey assertion
// (POST /api/client/auth/sudo, method passkey; D9, D64, D92: a passkey is a
// sudo method also with password login switched off). The challenge must
// be a sudo challenge of this session, browser and user; a failed
// assertion counts on the attempt gate (D4) and answers
// ErrChallengeInvalid.
func (s *Service) EnterSudoPasskey(ctx context.Context, sess Session, challengeID string, credential []byte, browser secret.Secret, c Client) (*SudoGrant, error) {
	if sess.ID == 0 || sess.State != StateAuthenticated {
		return nil, ErrMfaRequired
	}
	rp, err := s.relyingParty()
	if err != nil {
		return nil, err
	}
	row, sd, err := s.consumeChallenge(ctx, rp, challengeID, passkeySudo, browser)
	if err != nil {
		return nil, err
	}
	if err := boundTo(row, sess); err != nil {
		return nil, err
	}
	parsed, _ := parseAssertion(credential)
	g, err := s.sudoStep(ctx, sess, FactorPasskey, SudoMethodPasskey, c, s.assertionCheck(rp, row, sd, sess, parsed), nil)
	if errors.Is(err, ErrMfaInvalid) {
		return nil, ErrChallengeInvalid
	}
	if err != nil {
		return nil, s.suspectErr(ctx, unwrapSuspect(err), sess.User.ID, c)
	}
	return g, nil
}

// unwrapSuspect finds an *errSuspect behind mfaErr's wrapping.
func unwrapSuspect(err error) error {
	if se, ok := errors.AsType[*errSuspect](err); ok {
		return se
	}
	return err
}

// Registration (D3, D6, D9, D38).

var passkeyAlgorithms = []protocol.CredentialParameter{
	{Type: protocol.PublicKeyCredentialType, Algorithm: webauthncose.AlgES256},
	{Type: protocol.PublicKeyCredentialType, Algorithm: webauthncose.AlgEdDSA},
	{Type: protocol.PublicKeyCredentialType, Algorithm: webauthncose.AlgRS256},
}

// checkPasskeyLimit counts all stored credentials, including old RP IDs.
// Callers hold the user's row lock; an unusable credential still consumes a
// slot and cannot turn the global per-user bound into a per-domain bound.
func (s *Service) checkPasskeyLimit(ctx context.Context, q db.DBTX, userID string) error {
	n, err := store.New(q).CountUserPasskeys(ctx, userID)
	if err != nil {
		return fmt.Errorf("auth: passkey count: %w", err)
	}
	if n >= PasskeyLimit {
		return ErrPasskeyLimit
	}
	return nil
}

// beginRegistration builds the creation options: a discoverable credential
// (usernameless login), user verification required, attestation none, the
// user's credentials excluded.
func (s *Service) beginRegistration(ctx context.Context, tx pgx.Tx, rp *relyingParty, userID, username string) (*protocol.CredentialCreation, *webauthn.SessionData, error) {
	handle, err := s.ensureHandle(ctx, tx, userID)
	if err != nil {
		return nil, nil, err
	}
	u, rows, err := s.userPasskeys(ctx, tx, userID, username)
	if err != nil {
		return nil, nil, err
	}
	if err := s.checkPasskeyLimit(ctx, tx, userID); err != nil {
		return nil, nil, err
	}
	u.handle = handle
	rk := true
	opts, sd, err := rp.wa.BeginRegistration(u,
		webauthn.WithCredentialParameters(passkeyAlgorithms),
		webauthn.WithExclusions(descriptors(rows)),
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey: protocol.ResidentKeyRequirementRequired, RequireResidentKey: &rk, UserVerification: protocol.VerificationRequired,
		}),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("auth: begin passkey registration: %w", err)
	}
	return opts, sd, nil
}

// BeginPasskeyRegistration begins a registration of the sudo session's user
// (POST /api/client/account/passkeys/options, D9): at most PasskeyLimit
// passkeys (ErrPasskeyLimit).
func (s *Service) BeginPasskeyRegistration(ctx context.Context, sess Session, browser secret.Secret) (*PasskeyOptions, error) {
	rp, err := s.relyingParty()
	if err != nil {
		return nil, err
	}
	bh, ok := hashBrowser(browser)
	if !ok {
		return nil, errors.New("auth: malformed browser binding")
	}
	var out *PasskeyOptions
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		u, err := s.lockForAccountChange(ctx, tx, sess)
		if err != nil {
			return err
		}
		opts, sd, err := s.beginRegistration(ctx, tx, rp, u.ID, u.Username)
		if err != nil {
			return err
		}
		id, exp, err := s.storeChallenge(ctx, tx, rp, challengeBinding{
			purpose: passkeyRegister, userID: u.ID, sessionID: sess.ID, authVersion: u.AuthVersion,
		}, bh, sd)
		if err != nil {
			return err
		}
		out = &PasskeyOptions{ChallengeID: id, ExpiresAt: exp, Creation: &opts.Response}
		return nil
	})
	if err != nil {
		return nil, mfaErr(err)
	}
	return out, nil
}

// PasskeyRegistrationInput is one registration finish.
type PasskeyRegistrationInput struct {
	ChallengeID string
	// Credential is the RegistrationResponseJSON.
	Credential []byte
	// Name is the passkey's name (1–64 characters, D6).
	Name    string
	Browser secret.Secret
	Client  Client
}

// Passkey is a stored passkey as its owner sees it (never the public key or
// the sign count).
type Passkey struct {
	ID                     string
	Name                   string
	CreatedAt              time.Time
	LastUsedAt             *time.Time
	BackupEligible         bool
	BackupState            bool
	Suspect                bool
	RequiresReregistration bool
}

func passkeyOf(id, name string, created time.Time, used *time.Time, be, bs, suspect bool) Passkey {
	return Passkey{ID: id, Name: name, CreatedAt: created, LastUsedAt: used, BackupEligible: be, BackupState: bs, Suspect: suspect}
}

// ValidPasskeyName reports whether name is a passkey name: 1–64
// characters of valid UTF-8 without NUL (D6).
func ValidPasskeyName(name string) bool {
	n := utf8.RuneCountInString(name)
	return utf8.ValidString(name) && n >= 1 && n <= PasskeyNameMax && !strings.ContainsRune(name, 0)
}

var knownTransports = []string{"usb", "nfc", "ble", "smart-card", "hybrid", "internal"}

// createCredential verifies a registration response against the consumed
// challenge with the library (challenge, RP ID, origin, UP, UV, algorithm)
// after refusing every attestation format but none; anything that does not
// verify is ErrChallengeInvalid.
func (s *Service) createCredential(rp *relyingParty, sd webauthn.SessionData, u waUser, raw []byte) (*webauthn.Credential, error) {
	parsed, err := protocol.ParseCredentialCreationResponseBytes(raw)
	if err != nil || parsed.Response.AttestationObject.Format != string(protocol.AttestationFormatNone) {
		return nil, ErrChallengeInvalid
	}
	cred, err := rp.wa.CreateCredential(u, sd, parsed)
	if err != nil || len(cred.ID) == 0 || len(cred.ID) > maxCredentialID || len(cred.PublicKey) == 0 || len(cred.PublicKey) > maxPublicKey {
		return nil, ErrChallengeInvalid
	}
	return cred, nil
}

// storeCredential inserts a verified credential for userID; a credential ID
// that is already stored is ErrPasskeyExists.
func (s *Service) storeCredential(ctx context.Context, tx pgx.Tx, userID, name, rpID string, cred *webauthn.Credential) (Passkey, error) {
	transports := []string{}
	for _, t := range cred.Transport {
		if v := string(t); slices.Contains(knownTransports, v) && !slices.Contains(transports, v) {
			transports = append(transports, v)
		}
	}
	aaguid := cred.Authenticator.AAGUID
	if len(aaguid) != 16 {
		aaguid = make([]byte, 16)
	}
	now := s.clock.Now()
	p := Passkey{ID: ids.New(ids.Passkey), Name: name, CreatedAt: now, BackupEligible: cred.Flags.BackupEligible, BackupState: cred.Flags.BackupState}
	n, err := store.New(tx).InsertPasskey(ctx, store.InsertPasskeyParams{
		ID: p.ID, UserID: userID, CredentialID: cred.ID, PublicKey: cred.PublicKey, SignCount: int64(cred.Authenticator.SignCount),
		Transports: transports, BackupEligible: p.BackupEligible, BackupState: p.BackupState, Aaguid: aaguid, Name: name, CreatedAt: now, RpID: rpID,
	})
	if err != nil {
		return Passkey{}, fmt.Errorf("auth: store passkey: %w", err)
	}
	if n != 1 {
		return Passkey{}, ErrPasskeyExists
	}
	return p, nil
}

// passkeyAdded records account:passkey.add and queues the factor_added
// notice.
func (s *Service) passkeyAdded(ctx context.Context, tx pgx.Tx, userID string, isAdmin bool, c Client, p Passkey) error {
	if err := s.recordPasskey(ctx, tx, activity.AccountPasskeyAdd, userID, p.ID, isAdmin, c, activity.AccountPasskeyAddProperties{Name: p.Name}); err != nil {
		return err
	}
	return s.noticeMail(ctx, tx, "factor_changed", userID, func(ctx context.Context, tx pgx.Tx) error {
		return s.mailer.SendFactorChanged(ctx, tx, userID, FactorPasskey, true)
	})
}

// RegisterPasskey finishes a registration of the sudo session's user (POST
// /api/client/account/passkeys, D3, D9): the challenge must be a register
// challenge of this session, browser, user and auth_version (not a setup
// one); the credential is stored with its name and the recovery codes are
// returned when the user had none. Records account:passkey.add.
func (s *Service) RegisterPasskey(ctx context.Context, sess Session, in PasskeyRegistrationInput) (Passkey, []secret.Secret, error) {
	if !ValidPasskeyName(in.Name) {
		return Passkey{}, nil, problem.Validation(problem.Field("/name", apierrors.ValidationFailed))
	}
	rp, err := s.relyingParty()
	if err != nil {
		return Passkey{}, nil, err
	}
	row, sd, err := s.consumeChallenge(ctx, rp, in.ChallengeID, passkeyRegister, in.Browser)
	if err != nil {
		return Passkey{}, nil, err
	}
	if err := boundTo(row, sess); err != nil || row.TicketID != nil {
		return Passkey{}, nil, ErrChallengeInvalid
	}
	var p Passkey
	var codes []secret.Secret
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		u, err := s.lockForAccountChange(ctx, tx, sess)
		if err != nil {
			return err
		}
		if derefInt(row.AuthVersion) != u.AuthVersion {
			return ErrChallengeInvalid
		}
		wu, _, err := s.userPasskeys(ctx, tx, u.ID, u.Username)
		if err != nil {
			return err
		}
		if err := s.checkPasskeyLimit(ctx, tx, u.ID); err != nil {
			return err
		}
		cred, err := s.createCredential(rp, sd, wu, in.Credential)
		if err != nil {
			return err
		}
		if p, err = s.storeCredential(ctx, tx, u.ID, in.Name, rp.id, cred); err != nil {
			return err
		}
		if codes, err = s.recoveryCodesIfNone(ctx, tx, u.ID); err != nil {
			return err
		}
		return s.passkeyAdded(ctx, tx, u.ID, u.RootAdmin, in.Client, p)
	})
	if err != nil {
		return Passkey{}, nil, mfaErr(err)
	}
	return p, codes, nil
}

// BeginSetupPasskey begins the first-factor passkey registration of an
// mfa_setup_required session (POST /api/client/auth/setup/passkey/options,
// D38): a new setup ticket bound to session, user and auth_version, and the
// register challenge on it.
func (s *Service) BeginSetupPasskey(ctx context.Context, sess Session, browser secret.Secret) (*PasskeyOptions, error) {
	rp, err := s.relyingParty()
	if err != nil {
		return nil, err
	}
	bh, ok := hashBrowser(browser)
	if !ok {
		return nil, errors.New("auth: malformed browser binding")
	}
	var out *PasskeyOptions
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		u, row, err := s.lockSetupSession(ctx, tx, sess)
		if err != nil {
			return err
		}
		t, err := s.newSetupTicket(ctx, tx, u.ID, row.ID, u.AuthVersion)
		if err != nil {
			return err
		}
		opts, sd, err := s.beginRegistration(ctx, tx, rp, u.ID, u.Username)
		if err != nil {
			return err
		}
		id, exp, err := s.storeChallenge(ctx, tx, rp, challengeBinding{
			purpose: passkeyRegister, userID: u.ID, sessionID: row.ID, ticketID: t.ID, authVersion: u.AuthVersion,
		}, bh, sd)
		if err != nil {
			return err
		}
		out = &PasskeyOptions{ChallengeID: id, ExpiresAt: exp, Creation: &opts.Response}
		return nil
	})
	if err != nil {
		return nil, mfaErr(err)
	}
	return out, nil
}

// FinishSetupPasskey completes the first-factor passkey registration (POST
// /api/client/auth/setup/passkey, D38, D39): the challenge must hang on the
// session's current setup ticket; the passkey is stored, the setup ticket
// consumed, fresh recovery codes issued, account:passkey.add recorded and
// the session completes the factor (authenticated on a new ID).
func (s *Service) FinishSetupPasskey(ctx context.Context, sess Session, in PasskeyRegistrationInput) (*SetupResult, error) {
	if !ValidPasskeyName(in.Name) {
		return nil, problem.Validation(problem.Field("/name", apierrors.ValidationFailed))
	}
	rp, err := s.relyingParty()
	if err != nil {
		return nil, err
	}
	row, sd, err := s.consumeChallenge(ctx, rp, in.ChallengeID, passkeyRegister, in.Browser)
	if err != nil {
		return nil, err
	}
	if err := boundTo(row, sess); err != nil || row.TicketID == nil {
		return nil, ErrChallengeInvalid
	}
	var out *SetupResult
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		u, srow, err := s.lockSetupSession(ctx, tx, sess)
		if err != nil {
			return err
		}
		ticketID, err := s.setupTicket(ctx, tx, u.ID, srow.ID, u.AuthVersion)
		if err != nil {
			return err
		}
		if ticketID != *row.TicketID || derefInt(row.AuthVersion) != u.AuthVersion {
			return ErrChallengeInvalid
		}
		wu, _, err := s.userPasskeys(ctx, tx, u.ID, u.Username)
		if err != nil {
			return err
		}
		if err := s.checkPasskeyLimit(ctx, tx, u.ID); err != nil {
			return err
		}
		cred, err := s.createCredential(rp, sd, wu, in.Credential)
		if err != nil {
			return err
		}
		p, err := s.storeCredential(ctx, tx, u.ID, in.Name, rp.id, cred)
		if errors.Is(err, ErrPasskeyExists) {
			return ErrChallengeInvalid
		}
		if err != nil {
			return err
		}
		if _, err := store.New(tx).DeleteTicketByID(ctx, ticketID); err != nil {
			return err
		}
		codes, err := s.replaceRecoveryCodes(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		if err := s.passkeyAdded(ctx, tx, u.ID, u.RootAdmin, in.Client, p); err != nil {
			return err
		}
		res, err := s.CompleteFactor(ctx, tx, sess, SatisfiedPasskey)
		if err != nil {
			return err
		}
		out = &SetupResult{LoginResult: *res, RecoveryCodes: codes}
		return nil
	})
	if err != nil {
		return nil, mfaErr(err)
	}
	return out, nil
}

// Management (D6, D7, D9, D14, D90).

// ListPasskeys returns the session user's passkeys (GET
// /api/client/account/passkeys), oldest first.
func (s *Service) ListPasskeys(ctx context.Context, sess Session) ([]Passkey, error) {
	if sess.User.ID == "" {
		return nil, ErrUnauthorized
	}
	return s.listPasskeys(ctx, sess.User.ID)
}

func (s *Service) listPasskeys(ctx context.Context, userID string) ([]Passkey, error) {
	rows, err := store.New(s.pool).ListUserPasskeys(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("auth: passkeys: %w", err)
	}
	out := make([]Passkey, 0, len(rows))
	rpID, _, _ := s.PasskeyRP()
	for _, p := range rows {
		v := passkeyOf(p.ID, p.Name, p.CreatedAt, p.LastUsedAt, p.BackupEligible, p.BackupState, p.Suspect)
		v.RequiresReregistration = p.RpID != rpID
		out = append(out, v)
	}
	return out, nil
}

// RenamePasskey renames a passkey of the sudo session's user (PATCH
// /api/client/account/passkeys/{id}, D9) and records
// account:passkey.rename.
func (s *Service) RenamePasskey(ctx context.Context, sess Session, passkeyID, name string, c Client) (Passkey, error) {
	if !ValidPasskeyName(name) {
		return Passkey{}, problem.Validation(problem.Field("/name", apierrors.ValidationFailed))
	}
	var p Passkey
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		u, err := s.lockForAccountChange(ctx, tx, sess)
		if err != nil {
			return err
		}
		r, err := store.New(tx).RenamePasskey(ctx, store.RenamePasskeyParams{Name: name, ID: passkeyID, UserID: u.ID})
		if db.IsNoRows(err) {
			return ErrPasskeyNotFound
		}
		if err != nil {
			return err
		}
		p = passkeyOf(r.ID, r.Name, r.CreatedAt, r.LastUsedAt, r.BackupEligible, r.BackupState, r.Suspect)
		rpID, _, _ := s.PasskeyRP()
		var storedRP string
		if err := tx.QueryRow(ctx, `SELECT rp_id FROM auth.passkeys WHERE id=$1`, r.ID).Scan(&storedRP); err != nil {
			return err
		}
		p.RequiresReregistration = storedRP != rpID
		return s.recordPasskey(ctx, tx, activity.AccountPasskeyRename, u.ID, r.ID, u.RootAdmin, c,
			activity.AccountPasskeyRenameProperties{OldName: r.OldName, NewName: r.Name})
	})
	if err != nil {
		return Passkey{}, mfaErr(err)
	}
	return p, nil
}

// DeletePasskey removes a passkey of the sudo session's user (DELETE
// /api/client/account/passkeys/{id}, D9): the last second factor under
// auth.mfa_required is refused (ErrMfaLastFactor, D7, D90), and so is the
// last login method of an account without a password and without an
// identity of an enabled provider (ErrLastLoginMethod, D14). Without any
// factor left, the recovery codes go too. Records account:passkey.remove.
func (s *Service) DeletePasskey(ctx context.Context, sess Session, passkeyID string, c Client) error {
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		// TASK-0083 review R2: the shared login-method lock first (D70), so
		// a concurrent unlink or provider deletion cannot rely on this
		// passkey while it goes.
		if err := lockLoginMethods(ctx, tx); err != nil {
			return err
		}
		u, err := s.lockForAccountChange(ctx, tx, sess)
		if err != nil {
			return err
		}
		q := store.New(tx)
		rows, err := q.ListUserPasskeys(ctx, u.ID)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(rows, func(p store.ListUserPasskeysRow) bool { return p.ID == passkeyID }) {
			return ErrPasskeyNotFound
		}
		kinds, err := s.UserFactors(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		lastPasskey := len(rows) == 1
		if lastPasskey && len(kinds) == 1 && kinds[0] == FactorPasskey {
			covered, err := s.Covered(ctx, tx, User{ID: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin})
			if err != nil {
				return err
			}
			if covered {
				return ErrMfaLastFactor
			}
		}
		if lastPasskey {
			st, err := q.GetUserState(ctx, u.ID)
			if err != nil {
				return err
			}
			if !st.HasPassword {
				// TASK-0083: a linked identity of an enabled provider is
				// a login method; a disabled provider's is not.
				linked, err := hasEnabledIdentity(ctx, q, u.ID)
				if err != nil {
					return err
				}
				if !linked {
					return ErrLastLoginMethod
				}
			}
		}
		rpID, available, err := s.loginRP(ctx, tx)
		if err != nil {
			return err
		}
		removingUsable := available && slices.ContainsFunc(rows, func(p store.ListUserPasskeysRow) bool { return p.ID == passkeyID && p.RpID == rpID && !p.Suspect })
		remainingUsable := available && slices.ContainsFunc(rows, func(p store.ListUserPasskeysRow) bool { return p.ID != passkeyID && p.RpID == rpID && !p.Suspect })
		before, err := s.loginState(ctx, tx, u.ID, rpID)
		if err != nil {
			return err
		}
		pol, err := s.Policy(ctx, tx)
		if err != nil {
			return err
		}
		usableBefore, err := s.RootGuard().canLogIn(ctx, tx, before, pol, available)
		if err != nil {
			return err
		}
		s.Hooks.Run(ctx, HookLoginMethodsChecked)
		var name string
		remove := func() error {
			var err error
			name, err = q.DeletePasskey(ctx, store.DeletePasskeyParams{ID: passkeyID, UserID: u.ID})
			if db.IsNoRows(err) {
				return ErrPasskeyNotFound
			}
			return err
		}
		if u.RootAdmin {
			err = s.RootGuard().keepUsableRoot(ctx, tx, ErrLastLoginMethod, remove)
		} else {
			err = remove()
		}
		if err != nil {
			return err
		}
		after, err := s.loginState(ctx, tx, u.ID, rpID)
		if err != nil {
			return err
		}
		usableAfter, err := s.RootGuard().canLogIn(ctx, tx, after, pol, available)
		if err != nil {
			return err
		}
		if usableBefore && !usableAfter {
			if !after.HasPasskey && !after.HasIdentity && (!after.HasPassword || !pol.PasswordLogin) {
				return ErrLastLoginMethod
			}
			return ErrMfaLastFactor
		}
		if removingUsable && !remainingUsable && len(rows) > 1 {
			covered, err := s.Covered(ctx, tx, User{ID: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin})
			if err != nil {
				return err
			}
			if covered {
				other, err := s.usableEnrolledSecondFactor(ctx, tx, u.ID, false, kinds, false)
				if err != nil {
					return err
				}
				if !other {
					return ErrMfaLastFactor
				}
			}
		}
		if lastPasskey && len(kinds) == 1 {
			if _, err := q.DeleteRecoveryCodes(ctx, u.ID); err != nil {
				return err
			}
		}
		if err := s.recordPasskey(ctx, tx, activity.AccountPasskeyRemove, u.ID, passkeyID, u.RootAdmin, c,
			activity.AccountPasskeyRemoveProperties{Name: name}); err != nil {
			return err
		}
		return s.noticeMail(ctx, tx, "factor_changed", u.ID, func(ctx context.Context, tx pgx.Tx) error {
			return s.mailer.SendFactorChanged(ctx, tx, u.ID, FactorPasskey, false)
		})
	})
	return mfaErr(err)
}
