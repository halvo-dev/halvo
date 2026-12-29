package auth

import (
	"context"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/shared/secret"
)

// SetSuffixSource replaces the random username suffix of passwordless
// accounts (SPEC-0005 AC-05 collision retry).
func SetSuffixSource(s *Service, fn func() string) { s.suffixSource = fn }

// DummyHash is the hash an unknown or passwordless login verifies against
// (T-B06 timing seam).
func DummyHash(s *Service) string { return s.dummyHash }

// PasswordWorkInUse observes reservations while a barrier holds a test hasher.
func PasswordWorkInUse() int { return len(passwordWork.active) }

// TotpCheck runs the TOTP check of a user (factor read, RFC 6238 verify,
// the D53 compare-and-set on the last step) inside tx without the attempt
// gate, so a test can reach the compare-and-set with a stale read.
func TotpCheck(ctx context.Context, s *Service, tx pgx.Tx, userID string, code secret.Secret) (bool, error) {
	return s.totpCheck(userID, code)(ctx, tx)
}

// SetAdapterEndpoints points the fixed Discord, GitHub and Steam
// endpoints at base (the idptest server; TASK-0083).
func SetAdapterEndpoints(s *Service, base string) {
	s.endpoints = adapterEndpoints{
		private: s.endpoints.private, caPEM: s.endpoints.caPEM,
		discordAuth: base + "/discord/oauth2/authorize", discordExchange: base + "/discord/oauth2/token",
		discordUser: base + "/discord/users/@me", githubAuth: base + "/github/login/oauth/authorize",
		githubExchange: base + "/github/login/oauth/access_token", githubUser: base + "/github/user",
		githubEmails: base + "/github/user/emails", steamLogin: base + "/steam/openid/login",
	}
}

// SetSocialEndpoints points the Facebook, X and Bitbucket endpoints at the
// command test/e2e/tools/fakeidp: "https://" becomes "<issuer>/", so the host and
// the path of every production constant are the ones the fake answers
// (TASK-0547).
func SetSocialEndpoints(s *Service, issuer string) {
	at := func(u string) string { return strings.Replace(u, "https://", issuer+"/", 1) }
	f := fixedEndpoints
	e := &s.endpoints
	e.facebookAuth, e.facebookExchange, e.facebookUser = at(f.facebookAuth), at(f.facebookExchange), at(f.facebookUser)
	e.xAuth, e.xExchange, e.xUser = at(f.xAuth), at(f.xExchange), at(f.xUser)
	e.bitbucketAuth, e.bitbucketExchange = at(f.bitbucketAuth), at(f.bitbucketExchange)
	e.bitbucketUser, e.bitbucketEmails = at(f.bitbucketUser), at(f.bitbucketEmails)
}

// SetFixedKindNetwork lets the kinds with fixed endpoints (not Steam) reach a
// server on this machine, and trust the certificates of caPEM instead of the
// system's. Their providers have no setting for either (D99).
func SetFixedKindNetwork(s *Service, private bool, caPEM *string) {
	s.endpoints.private, s.endpoints.caPEM = private, caPEM
}

// ProductionNetwork reports what the production endpoints allow of it.
func ProductionNetwork() (private bool, caPEM *string) {
	return fixedEndpoints.private, fixedEndpoints.caPEM
}

// AdapterIdentity runs only the adapter of a provider, with consent as the user's
// browser, and returns what the flow would get about the user.
func AdapterIdentity(ctx context.Context, s *Service, idpID string, consent func(loc string) url.Values) (subject, email string, verified bool, err error) {
	p, err := s.loadProvider(ctx, s.pool, idpID)
	if err != nil {
		return "", "", false, err
	}
	a, err := s.adapterFor(p)
	if err != nil {
		return "", "", false, err
	}
	r := authRequest{state: NewBrowserBinding().Reveal(), verifier: NewBrowserBinding().Reveal(), redirect: s.RedirectURI(idpID)}
	loc, err := a.authURL(nil, r)
	if err != nil {
		return "", "", false, err
	}
	ext, err := a.exchange(ctx, callbackRequest{query: consent(loc), state: r.state, verifier: r.verifier, redirect: r.redirect})
	return ext.subject, ext.email, ext.emailVerified, err
}

// FixedSteamEndpoint is the production Steam OP endpoint (D44).
func FixedSteamEndpoint() string { return fixedEndpoints.steamLogin }

// NewKey draws a fresh API key of kind (TASK-0084 format tests).
func NewKey(kind KeyKind) (secret.Secret, ParsedKey) { return newKey(kind) }

// SetKeySource replaces the API key generator (prefix collision tests);
// nil restores the random one.
func SetKeySource(s *Service, fn func(KeyKind) (secret.Secret, ParsedKey)) {
	if fn == nil {
		fn = newKey
	}
	s.keySource = fn
}

// KeyChecksum is the D56 checksum of body.
func KeyChecksum(body string) string { return keyChecksum(body) }

// Dominates is the dominance rule of auth.Admin (TASK-0155, D25, D52).
func Dominates(actor AdminGrants, humanRoot bool, target AdminGrants, serverNodes []string, class DominanceClass) bool {
	return dominates(actor, humanRoot, target, serverNodes, class)
}

// KeyGrants are an application key's effective grants (D30).
func KeyGrants(creator AdminGrants, scopes []string) AdminGrants { return keyGrants(creator, scopes) }

// SetTurnstileURL points the siteverify endpoint at the fake web server
// (TASK-0152; production: TurnstileVerifyURL).
func SetTurnstileURL(s *Service, u string) { s.captcha.turnstileURL = u }

// SetRecaptchaURL is SetTurnstileURL for reCAPTCHA (TASK-0548; production:
// RecaptchaVerifyURL).
func SetRecaptchaURL(s *Service, u string) { s.captcha.recaptchaURL = u }

// PowKey is the proof-of-work HMAC key derived from the master key
// (format vectors and forged-field tests).
func PowKey(s *Service) []byte {
	k, err := s.mfaKeys()
	if err != nil {
		return nil
	}
	return k.powKey
}

// LeadingZeroBits is the bit counter of PowLeadingZeros on a given digest
// (word-boundary vectors, rv0152).
func LeadingZeroBits(h [32]byte) int { return leadingZeroBits(h) }
