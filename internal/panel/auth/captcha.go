package auth

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The captcha of login, password reset and account setup (SPEC-0009 D15,
// D48, D59, D71, D78, D94; TASK-0152; T-B01, T-B06, T-B12, T-B13, S-07,
// S-09).
//
// auth.captcha selects the kind: off (the product default, D59), pow (the
// built-in proof of work, no third party), turnstile (Cloudflare, opt-in) or
// recaptcha (Google reCAPTCHA v2, opt-in; D101). Nothing contacts Cloudflare
// or Google unless its kind is selected.
//
// Proof of work, format v1 (D48), byte-exact:
//
//	challenge = "halvo-pow-v1" ‖ purpose (1 byte) ‖ difficulty (1 byte)
//	            ‖ expires_at (8 bytes, Unix seconds, big-endian)
//	            ‖ random (16 bytes)                          = 38 bytes
//	MAC       = HMAC-SHA256(pow key, challenge)               = 32 bytes
//	wire      = base64url without padding (challenge ‖ MAC)   = 94 characters
//	proof     = an 8-byte nonce, base64url without padding    = 11 characters
//	valid     ⇔ SHA-256(challenge ‖ nonce) has ≥ difficulty leading zero bits
//
// The purpose is opaque to the client (D94): the panel binds it into the
// challenge and compares it with the redeeming operation. Verification is
// constant bounded work: the lengths of both inputs are checked before
// anything is decoded or hashed (S-07), then one HMAC, the field checks
// (magic, purpose, difficulty ≥ the current auth.captcha.pow_difficulty
// (D71), expiry), one SHA-256 and at most one redemption, a single atomic
// INSERT … ON CONFLICT DO NOTHING into auth.pow_redeemed (single use; the
// row is kept until the expiry + 1 min). It runs before the lockout check
// and the Argon2 verification of a login and before the transaction of a
// reset or setup mail request (so before any outbox write), and outside
// every transaction (lock order, rootguard.go). Issuance is limited per
// client IP (/64 for IPv6) and per browser cookie, never globally (S-09);
// the IP limit is checked first and a refused IP touches no browser
// counter (rv0152 F2).
//
// Turnstile and reCAPTCHA (D15, D78, D101): the widget token is verified with
// one POST to the provider's siteverify through the safehttp public client of
// app.go (CaptchaDoer, a RoundTripper adapter over Client.Unary()) with a 10 s
// timeout, no redirects and at most 64 KiB read; the answer counts only with
// success = true and the hostname of the public URL. Turnstile must also name
// the action of the redeeming operation (TurnstileAction: login, reset, setup;
// rv0152 F1); reCAPTCHA v2 has no action. The secret key is sent only in the
// form body and never logged or returned, and the visitor's address is not
// sent. Refused tokens are limited per client IP, checked before the request,
// for all three operations together (S-09): nobody can use up the operator's
// quota at the provider or hold connections to it. They count neither for an
// account nor for the lockouts of the password. A failure of the provider or
// of the configuration refuses the request, too, but does not count: it says
// nothing about the visitor.
//
// Every failure answers the one neutral 422 captcha_failed; the handlers
// keep their response floors (D15: the same delay as a wrong password).

// CaptchaKind is a value of auth.captcha.
type CaptchaKind string

// The kinds of auth.captcha (contracts/settings.yaml).
const (
	CaptchaOff       CaptchaKind = "off"
	CaptchaPow       CaptchaKind = "pow"
	CaptchaTurnstile CaptchaKind = "turnstile"
	CaptchaRecaptcha CaptchaKind = "recaptcha"
)

// CaptchaPurpose is the operation a challenge is bound to (D48, D94).
type CaptchaPurpose byte

// The purposes of the v1 format.
const (
	PurposeLogin CaptchaPurpose = 1
	PurposeReset CaptchaPurpose = 2
	PurposeSetup CaptchaPurpose = 3
)

// ParseCaptchaPurpose maps the purpose query parameter to its byte.
func ParseCaptchaPurpose(s string) (CaptchaPurpose, bool) {
	switch s {
	case "login":
		return PurposeLogin, true
	case "reset":
		return PurposeReset, true
	case "setup":
		return PurposeSetup, true
	}
	return 0, false
}

// Format v1 and limits (D48, § Limits).
const (
	powMagic = "halvo-pow-v1"
	// PowChallengeLen is the challenge without its MAC.
	PowChallengeLen = len(powMagic) + 1 + 1 + 8 + 16
	powMACLen       = sha256.Size
	// PowEncodedLen is the wire length of challenge ‖ MAC.
	PowEncodedLen = ((PowChallengeLen+powMACLen)*8 + 5) / 6
	// PowNonceLen and PowNonceEncodedLen are the proof's sizes.
	PowNonceLen        = 8
	PowNonceEncodedLen = 11
	// PowTTL is a challenge's lifetime; a redemption is kept PowKeep
	// longer.
	PowTTL  = 5 * time.Minute
	PowKeep = time.Minute
	// PowMinDifficulty and PowMaxDifficulty bound auth.captcha.pow_difficulty.
	PowMinDifficulty = 16
	PowMaxDifficulty = 24

	// Issuance limits (S-09): per client IP (/64) and per browser cookie.
	CaptchaIssuesPerIP        = 10
	CaptchaIssueIPWindow      = time.Minute
	CaptchaIssuesPerBrowser   = 30
	CaptchaIssueBrowserWindow = time.Hour

	// Refused tokens of Turnstile and reCAPTCHA per client IP (/64).
	CaptchaRefusalsPerIP    = 30
	CaptchaRefusalsIPWindow = 15 * time.Minute

	// TurnstileVerifyURL and RecaptchaVerifyURL are the siteverify endpoints of
	// Cloudflare and Google. They are not settings: another address could
	// accept every token (D101).
	TurnstileVerifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"
	RecaptchaVerifyURL = "https://www.google.com/recaptcha/api/siteverify"
	// SiteverifyTimeout bounds one verification, SiteverifyMaxResponse the
	// bytes read of its answer.
	SiteverifyTimeout     = 10 * time.Second
	SiteverifyMaxResponse = 64 << 10
	// TurnstileMaxToken and RecaptchaMaxToken bound the widget token.
	TurnstileMaxToken = 2048
	RecaptchaMaxToken = 4096
)

// ErrCaptchaFailed is the one answer for a missing, malformed, wrong,
// expired, replayed or unverifiable captcha.
var ErrCaptchaFailed = problem.New(apierrors.CaptchaFailed, "The captcha was not solved. Please try again.")

// Reasons of a refused proof (never sent; tests and logs).
var (
	errPowLength     = errors.New("auth: proof of work has the wrong length")
	errPowEncoding   = errors.New("auth: proof of work is not base64url")
	errPowMAC        = errors.New("auth: proof of work MAC mismatch")
	errPowFormat     = errors.New("auth: proof of work is not format v1")
	errPowWork       = errors.New("auth: proof of work too weak")
	errPowPurpose    = errors.New("auth: proof of work for another purpose")
	errPowDifficulty = errors.New("auth: proof of work below the minimum difficulty")
	errPowExpired    = errors.New("auth: proof of work expired")
	errPowReplayed   = errors.New("auth: proof of work already redeemed")
)

// PowChallenge is a decoded v1 challenge.
type PowChallenge struct {
	Purpose    CaptchaPurpose
	Difficulty uint8
	// ExpiresAt is in Unix seconds.
	ExpiresAt int64
	Random    [16]byte
}

// Bytes is the 38-byte challenge.
func (c PowChallenge) Bytes() [PowChallengeLen]byte {
	var b [PowChallengeLen]byte
	n := copy(b[:], powMagic)
	b[n] = byte(c.Purpose)
	b[n+1] = c.Difficulty
	binary.BigEndian.PutUint64(b[n+2:], uint64(c.ExpiresAt)) //nolint:gosec // Unix seconds of the injected clock, positive
	copy(b[n+10:], c.Random[:])
	return b
}

func powMAC(key []byte, challenge []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(challenge)
	return m.Sum(nil)
}

// EncodePowChallenge returns the wire form of c: base64url without padding
// of the challenge and its MAC under key.
func EncodePowChallenge(key []byte, c PowChallenge) string {
	b := c.Bytes()
	return base64.RawURLEncoding.EncodeToString(append(b[:], powMAC(key, b[:])...))
}

// PowWork counts the work of one proof check (the flood-bound seam).
type PowWork struct {
	MACs, Hashes int
}

// VerifyPowProof checks a proof against key without clock or policy: both
// lengths first (S-07: a proof of another length is never decoded or
// hashed), then the MAC in constant time, the magic and SHA-256(challenge ‖
// nonce) against the embedded difficulty. It returns the decoded challenge
// and its bytes. w (optional) receives the work done.
func VerifyPowProof(key []byte, encoded, nonce string, w *PowWork) (PowChallenge, [PowChallengeLen]byte, error) {
	var raw [PowChallengeLen + powMACLen]byte
	var nb [PowNonceLen]byte
	var cb [PowChallengeLen]byte
	if len(encoded) != PowEncodedLen || len(nonce) != PowNonceEncodedLen {
		return PowChallenge{}, cb, errPowLength
	}
	enc := base64.RawURLEncoding.Strict()
	if n, err := enc.Decode(raw[:], []byte(encoded)); err != nil || n != len(raw) {
		return PowChallenge{}, cb, errPowEncoding
	}
	if n, err := enc.Decode(nb[:], []byte(nonce)); err != nil || n != len(nb) {
		return PowChallenge{}, cb, errPowEncoding
	}
	copy(cb[:], raw[:PowChallengeLen])
	if w != nil {
		w.MACs++
	}
	if !hmac.Equal(powMAC(key, cb[:]), raw[PowChallengeLen:]) {
		return PowChallenge{}, cb, errPowMAC
	}
	if string(cb[:len(powMagic)]) != powMagic {
		return PowChallenge{}, cb, errPowFormat
	}
	n := len(powMagic)
	c := PowChallenge{
		Purpose: CaptchaPurpose(cb[n]), Difficulty: cb[n+1],
		ExpiresAt: int64(binary.BigEndian.Uint64(cb[n+2:])), //nolint:gosec // a MAC-checked value the panel wrote
	}
	copy(c.Random[:], cb[n+10:])
	if c.Difficulty > PowMaxDifficulty {
		return PowChallenge{}, cb, errPowFormat
	}
	if w != nil {
		w.Hashes++
	}
	if PowLeadingZeros(cb[:], nb[:]) < int(c.Difficulty) {
		return PowChallenge{}, cb, errPowWork
	}
	return c, cb, nil
}

// PowLeadingZeros is the number of leading zero bits of
// SHA-256(challenge ‖ nonce).
func PowLeadingZeros(challenge, nonce []byte) int {
	var in [PowChallengeLen + PowNonceLen]byte
	copy(in[:], challenge)
	copy(in[len(challenge):], nonce)
	return leadingZeroBits(sha256.Sum256(in[:len(challenge)+len(nonce)]))
}

// leadingZeroBits counts the leading zero bits of h across its four
// 64-bit words.
func leadingZeroBits(h [sha256.Size]byte) int {
	zeros := 0
	for i := 0; i < len(h); i += 8 {
		v := binary.BigEndian.Uint64(h[i:])
		if v != 0 {
			return zeros + bits.LeadingZeros64(v)
		}
		zeros += 64
	}
	return zeros
}

// SolvePow finds the first nonce (counting up from 0) that solves the
// challenge bytes at difficulty: the Go reference solver (D82; TASK-0154
// solves in the browser).
func SolvePow(challenge []byte, difficulty int) []byte {
	var nb [PowNonceLen]byte
	for n := uint64(0); ; n++ {
		binary.BigEndian.PutUint64(nb[:], n)
		if PowLeadingZeros(challenge, nb[:]) >= difficulty {
			return nb[:]
		}
	}
}

// CaptchaConfig is the captcha configuration of the settings store.
type CaptchaConfig struct {
	Kind CaptchaKind
	// Difficulty is auth.captcha.pow_difficulty.
	Difficulty int
	// SiteKey is public; SecretKey never leaves the verify request.
	SiteKey   string
	SecretKey secret.Secret
}

// CaptchaSource reads the current configuration (the settings store, wired
// in app.go).
type CaptchaSource func(ctx context.Context) (CaptchaConfig, error)

// CaptchaDoer sends the siteverify request: the safehttp public client's
// Unary() sender in production (app.go, D78), a fake-web client in tests.
type CaptchaDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

type captchaFields struct {
	source         atomic.Pointer[CaptchaSource]
	siteverify     atomic.Pointer[siteverifyClient]
	turnstileURL   string
	recaptchaURL   string
	captchaIP      *ratelimit.Limiter
	captchaBrowser *ratelimit.Limiter
	observeCaptcha func(CaptchaWork)
}

type siteverifyClient struct{ c *http.Client }

// CaptchaWork is the work of one captcha verification (the T-B13 flood
// seam, SetCaptchaObserver).
type CaptchaWork struct {
	Kind CaptchaKind
	PowWork
	// Redemptions counts the statements on auth.pow_redeemed, Calls the
	// siteverify requests.
	Redemptions, Calls int
}

// SetCaptchaSource wires the configuration (set once at startup); nil is
// the product default, auth.captcha = off (D59).
func (s *Service) SetCaptchaSource(fn CaptchaSource) {
	if fn == nil {
		s.captcha.source.Store(nil)
		return
	}
	s.captcha.source.Store(&fn)
}

// SetCaptchaClient wires the sender of the siteverify requests (app.go:
// safehttp.NewPublic with no redirects, D78). The service wraps it in an
// http.Client with SiteverifyTimeout and no redirects; nil leaves the tokens of
// Turnstile and reCAPTCHA unverifiable (every one fails).
func (s *Service) SetCaptchaClient(d CaptchaDoer) {
	if d == nil {
		s.captcha.siteverify.Store(nil)
		return
	}
	s.captcha.siteverify.Store(&siteverifyClient{c: &http.Client{
		Transport: doerTransport{d: d},
		Timeout:   SiteverifyTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("auth: siteverify redirect refused")
		},
	}})
}

// SetCaptchaObserver sets a function that receives the work of every
// captcha verification (tests); nil observes nothing.
func (s *Service) SetCaptchaObserver(fn func(CaptchaWork)) { s.captcha.observeCaptcha = fn }

// doerTransport is the RoundTripper adapter over the safehttp sender (D78).
type doerTransport struct{ d CaptchaDoer }

func (t doerTransport) RoundTrip(req *http.Request) (*http.Response, error) { return t.d.Do(req) }

// CaptchaConfig returns the current configuration; without a source the
// captcha is off.
func (s *Service) CaptchaConfig(ctx context.Context) (CaptchaConfig, error) {
	fn := s.captcha.source.Load()
	if fn == nil {
		return CaptchaConfig{Kind: CaptchaOff, Difficulty: 18}, nil
	}
	c, err := (*fn)(ctx)
	if err != nil {
		return CaptchaConfig{}, fmt.Errorf("auth: captcha settings: %w", err)
	}
	return c, nil
}

// CaptchaProvider is the current auth.captcha value: the CSP allows the
// sources of Turnstile or reCAPTCHA only while it is that kind (D94, D101).
func (s *Service) CaptchaProvider(ctx context.Context) (CaptchaKind, error) {
	c, err := s.CaptchaConfig(ctx)
	return c.Kind, err
}

// CaptchaChallenge is the answer of GET /api/client/auth/captcha.
type CaptchaChallenge struct {
	Kind CaptchaKind
	// Challenge, Difficulty and ExpiresAt are set for pow only, SiteKey for
	// turnstile and recaptcha only.
	Challenge  string
	Difficulty int
	ExpiresAt  time.Time
	SiteKey    string
}

// IssueCaptcha answers a challenge request for purpose. pow charges the
// issuance limit of the client IP first and, only when the IP is admitted,
// the limit of the browser (browser returns the request's well-formed
// __Host-halvo_captcha value, minting one if needed; it is called for pow
// only and never for a refused IP); the other kinds charge nothing and issue
// nothing (turnstile and recaptcha answer only the public site key, without
// contacting the provider).
func (s *Service) IssueCaptcha(ctx context.Context, purpose CaptchaPurpose, ip netip.Addr, browser func() secret.Secret) (CaptchaChallenge, error) {
	if purpose < PurposeLogin || purpose > PurposeSetup {
		return CaptchaChallenge{}, errors.New("auth: unknown captcha purpose")
	}
	cfg, err := s.CaptchaConfig(ctx)
	if err != nil {
		return CaptchaChallenge{}, err
	}
	switch cfg.Kind {
	case CaptchaTurnstile, CaptchaRecaptcha:
		return CaptchaChallenge{Kind: cfg.Kind, SiteKey: cfg.SiteKey}, nil
	case CaptchaPow:
	default:
		return CaptchaChallenge{Kind: CaptchaOff}, nil
	}
	if browser == nil {
		return CaptchaChallenge{}, errors.New("auth: captcha issuance without a browser binding")
	}
	keys, err := s.mfaKeys()
	if err != nil {
		return CaptchaChallenge{}, err
	}
	if cfg.Difficulty < PowMinDifficulty || cfg.Difficulty > PowMaxDifficulty {
		return CaptchaChallenge{}, fmt.Errorf("auth: pow difficulty %d out of range", cfg.Difficulty)
	}
	// Staged limits (rv0152 F2): the IP first; a refused IP returns at once,
	// before the browser binding is minted or read and before any browser
	// counter exists, so refused requests never grow the counter table.
	// Only an admitted request charges its browser's hourly counter. Both
	// are the limiter's atomic per-key increments; Retry-After is the
	// refusing limiter's window end.
	if ok, retry, err := s.captcha.captchaIP.Allow(ctx, ipSubject(ip)); err != nil {
		return CaptchaChallenge{}, err
	} else if !ok {
		return CaptchaChallenge{}, problem.RateLimited(retry)
	}
	bh, ok := hashBrowser(browser())
	if !ok {
		return CaptchaChallenge{}, errors.New("auth: captcha issuance without a browser binding")
	}
	if ok, retry, err := s.captcha.captchaBrowser.Allow(ctx, hex.EncodeToString(bh)); err != nil {
		return CaptchaChallenge{}, err
	} else if !ok {
		return CaptchaChallenge{}, problem.RateLimited(retry)
	}
	now := s.clock.Now()
	c := PowChallenge{Purpose: purpose, Difficulty: uint8(cfg.Difficulty), ExpiresAt: now.Add(PowTTL).Unix()}
	// crypto/rand.Read never returns an error.
	_, _ = rand.Read(c.Random[:])
	return CaptchaChallenge{
		Kind: CaptchaPow, Challenge: EncodePowChallenge(keys.powKey, c), Difficulty: cfg.Difficulty,
		ExpiresAt: time.Unix(c.ExpiresAt, 0).UTC(),
	}, nil
}

// CaptchaSolution is the captcha member of a login, reset or setup
// request; the zero value is "none sent".
type CaptchaSolution struct {
	Kind      CaptchaKind
	Challenge string
	Nonce     string
	// Token is the widget token of turnstile or recaptcha.
	Token secret.Secret
}

// VerifyCaptcha checks sol for purpose under the current auth.captcha: off
// accepts everything (a sent captcha is ignored), the other kinds refuse
// every failure with ErrCaptchaFailed, and an ip with too many refused tokens
// with rate_limited. Callers run it before any other work of the request
// (D48).
func (s *Service) VerifyCaptcha(ctx context.Context, purpose CaptchaPurpose, sol CaptchaSolution, ip netip.Addr) error {
	cfg, err := s.CaptchaConfig(ctx)
	if err != nil {
		return err
	}
	w := CaptchaWork{Kind: cfg.Kind}
	defer func() {
		if s.captcha.observeCaptcha != nil {
			s.captcha.observeCaptcha(w)
		}
	}()
	switch cfg.Kind {
	case CaptchaOff:
		return nil
	case CaptchaPow:
		if sol.Kind != CaptchaPow {
			return ErrCaptchaFailed
		}
		return s.verifyPow(ctx, cfg, purpose, sol, &w)
	case CaptchaTurnstile, CaptchaRecaptcha:
		if sol.Kind != cfg.Kind {
			return ErrCaptchaFailed
		}
		return s.verifyToken(ctx, cfg, purpose, sol, ip, &w)
	default:
		s.logger.ErrorContext(ctx, "unknown captcha kind; refusing", "kind", string(cfg.Kind))
		return ErrCaptchaFailed
	}
}

func (s *Service) verifyPow(ctx context.Context, cfg CaptchaConfig, purpose CaptchaPurpose, sol CaptchaSolution, w *CaptchaWork) error {
	keys, err := s.mfaKeys()
	if err != nil {
		return err
	}
	c, cb, err := VerifyPowProof(keys.powKey, sol.Challenge, sol.Nonce, &w.PowWork)
	if err == nil {
		err = s.checkPowPolicy(c, cfg, purpose)
	}
	if err != nil {
		s.logger.DebugContext(ctx, "captcha refused", "reason", err.Error())
		return ErrCaptchaFailed
	}
	h := sha256.Sum256(cb[:])
	w.Redemptions++
	n, err := store.New(s.pool).RedeemPowChallenge(ctx, store.RedeemPowChallengeParams{
		ChallengeSha256: h[:], KeepUntil: time.Unix(c.ExpiresAt, 0).Add(PowKeep),
	})
	if err != nil {
		return fmt.Errorf("auth: redeem proof of work: %w", err)
	}
	if n != 1 {
		s.logger.DebugContext(ctx, "captcha refused", "reason", errPowReplayed.Error())
		return ErrCaptchaFailed
	}
	return nil
}

// checkPowPolicy checks a MAC-valid challenge against the redeeming
// purpose (D94), the current minimum difficulty (D71) and the clock.
func (s *Service) checkPowPolicy(c PowChallenge, cfg CaptchaConfig, purpose CaptchaPurpose) error {
	if c.Purpose != purpose {
		return errPowPurpose
	}
	if int(c.Difficulty) < cfg.Difficulty || int(c.Difficulty) < PowMinDifficulty {
		return errPowDifficulty
	}
	now := s.clock.Now()
	if c.ExpiresAt <= now.Unix() || c.ExpiresAt > now.Add(PowTTL).Unix() {
		return errPowExpired
	}
	return nil
}

// siteverifyAnswer is the part of a siteverify answer the panel reads; only
// Turnstile sends an action.
type siteverifyAnswer struct {
	Success    bool     `json:"success"`
	Hostname   string   `json:"hostname"`
	Action     string   `json:"action"`
	ErrorCodes []string `json:"error-codes"`
}

// noVerdictCodes are the error codes of a siteverify answer that say nothing
// about the token: the secret key is missing or wrong, or Turnstile failed.
// Google names a wrong secret key in its documentation only; its answer of
// 2026-12-28 for one was invalid-input-response, like for a wrong token.
var noVerdictCodes = []string{"missing-input-secret", "invalid-input-secret", "internal-error"}

// errSiteverifyRejected is a siteverify request that the provider rejected
// with a 4xx status. The token is the only part of it that a visitor chooses,
// so it counts as refused.
var errSiteverifyRejected = errors.New("siteverify rejected the request")

// TurnstileAction is the widget action of purpose (rv0152 F1): the web
// widget renders with it and siteverify must answer it.
func TurnstileAction(purpose CaptchaPurpose) (string, bool) {
	switch purpose {
	case PurposeLogin:
		return "login", true
	case PurposeReset:
		return "reset", true
	case PurposeSetup:
		return "setup", true
	}
	return "", false
}

// verifyToken asks the provider of cfg.Kind (Turnstile or reCAPTCHA) whether
// the widget token of sol is valid.
func (s *Service) verifyToken(ctx context.Context, cfg CaptchaConfig, purpose CaptchaPurpose, sol CaptchaSolution, ip netip.Addr, w *CaptchaWork) error {
	action, ok := TurnstileAction(purpose)
	if !ok {
		return ErrCaptchaFailed
	}
	endpoint, maxToken := cmp.Or(s.captcha.turnstileURL, TurnstileVerifyURL), TurnstileMaxToken
	if cfg.Kind == CaptchaRecaptcha {
		endpoint, maxToken = cmp.Or(s.captcha.recaptchaURL, RecaptchaVerifyURL), RecaptchaMaxToken
	}
	tok := sol.Token.Reveal()
	if len(tok) < 1 || len(tok) > maxToken || strings.IndexFunc(tok, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return ErrCaptchaFailed
	}
	pub := s.currentPublicURL()
	client := s.captcha.siteverify.Load()
	if cfg.SecretKey.IsZero() || pub == nil || pub.Hostname() == "" || client == nil {
		s.logger.WarnContext(ctx, "captcha is not configured (secret key, public URL or client missing); refusing", "kind", string(cfg.Kind))
		return ErrCaptchaFailed
	}
	window, err := s.countCaptchaRefusal(ctx, ip)
	if err != nil {
		return err
	}
	form := url.Values{"secret": {cfg.SecretKey.Reveal()}, "response": {tok}}
	callCtx, cancel := context.WithTimeout(ctx, SiteverifyTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("auth: siteverify request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w.Calls++
	ans, err := siteverify(client.c, req)
	if err != nil {
		// The error names the fixed endpoint at most; the secret is in the
		// body only.
		s.logger.WarnContext(ctx, "captcha verification failed; refusing", "kind", string(cfg.Kind), "reason", err.Error())
		// Without a verdict about the token it does not count, unless the
		// visitor left: closing the connection early must not be a way around
		// the limit.
		if ctx.Err() == nil && !errors.Is(err, errSiteverifyRejected) {
			if err := s.takeBackCaptchaRefusal(ctx, ip, window); err != nil {
				return err
			}
		}
		return ErrCaptchaFailed
	}
	// rv0152 F1: a Turnstile token must also carry the action of the operation
	// the server selected (a token of another widget on the same site key and
	// hostname is refused); a missing action fails closed. reCAPTCHA v2 has no
	// action: its token counts once, for whichever form it is sent with.
	actionMatches := cfg.Kind == CaptchaRecaptcha || ans.Action == action
	if !ans.Success || !strings.EqualFold(ans.Hostname, pub.Hostname()) || !actionMatches {
		s.logger.DebugContext(ctx, "captcha token refused", "kind", string(cfg.Kind), "success", ans.Success, "action_matches", actionMatches)
		return ErrCaptchaFailed
	}
	return s.takeBackCaptchaRefusal(ctx, ip, window)
}

// captchaIPKey is the key of ip's refused tokens. The counter is a row of
// auth.mfa_counters, the attempt counters with a fixed window; its own key
// keeps it apart from those of the second factor.
func captchaIPKey(ip netip.Addr) []byte { return counterKey("captcha_ip", ipSubject(ip)) }

// countCaptchaRefusal counts a token of ip as refused before the provider is
// asked, so that many tokens at the same time cannot exceed the limit either.
// An ip that has reached it gets rate_limited and changes nothing. It returns
// the window for takeBackCaptchaRefusal.
func (s *Service) countCaptchaRefusal(ctx context.Context, ip netip.Addr) (time.Time, error) {
	var window time.Time
	var limited error
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		now := s.clock.Now().Truncate(time.Microsecond) // as PostgreSQL keeps it
		q, key := store.New(tx), captchaIPKey(ip)
		row, err := lockCounter(ctx, q, key, "ip", now)
		if err != nil {
			return err
		}
		n := row.Failures
		if window = row.WindowStart; now.Sub(window) >= CaptchaRefusalsIPWindow {
			window, n = now, 0
		}
		if n >= CaptchaRefusalsPerIP {
			limited = problem.RateLimited(window.Add(CaptchaRefusalsIPWindow).Sub(now))
			return nil
		}
		return q.SetMfaCounter(ctx, store.SetMfaCounterParams{Key: key, Failures: n + 1, WindowStart: window, LastFailure: now})
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("auth: captcha refusals: %w", err)
	}
	return window, limited
}

// takeBackCaptchaRefusal takes back what countCaptchaRefusal counted, for a
// token that the provider accepted or did not judge. A window that ended since
// then is gone with everything in it.
func (s *Service) takeBackCaptchaRefusal(ctx context.Context, ip netip.Addr, window time.Time) error {
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q, key := store.New(tx), captchaIPKey(ip)
		row, err := q.LockMfaCounter(ctx, key)
		if db.IsNoRows(err) || err == nil && (row.Failures == 0 || !row.WindowStart.Equal(window)) {
			return nil
		}
		if err != nil {
			return err
		}
		return q.SetMfaCounter(ctx, store.SetMfaCounterParams{Key: key, Failures: row.Failures - 1, WindowStart: window, LastFailure: row.LastFailure})
	})
	if err != nil {
		return fmt.Errorf("auth: captcha refusals: %w", err)
	}
	return nil
}

// siteverify sends req and returns the provider's verdict about the token. An
// error is no verdict, or errSiteverifyRejected. Cloudflare answers a wrong
// secret key with status 400 and the error code, so the body of a 4xx is read,
// too.
func siteverify(c *http.Client, req *http.Request) (siteverifyAnswer, error) {
	resp, err := c.Do(req)
	if err != nil {
		return siteverifyAnswer{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	rejected := resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests
	if resp.StatusCode != http.StatusOK && !rejected {
		return siteverifyAnswer{}, fmt.Errorf("siteverify status %d", resp.StatusCode)
	}
	ans, err := readSiteverify(resp.Body)
	if i := slices.IndexFunc(noVerdictCodes, func(code string) bool { return slices.Contains(ans.ErrorCodes, code) }); i >= 0 {
		return siteverifyAnswer{}, fmt.Errorf("siteverify answered %s", noVerdictCodes[i])
	}
	if rejected {
		return siteverifyAnswer{}, fmt.Errorf("%w: status %d", errSiteverifyRejected, resp.StatusCode)
	}
	return ans, err
}

func readSiteverify(r io.Reader) (siteverifyAnswer, error) {
	body, err := io.ReadAll(io.LimitReader(r, SiteverifyMaxResponse+1))
	if err != nil {
		return siteverifyAnswer{}, fmt.Errorf("siteverify read: %w", err)
	}
	if len(body) > SiteverifyMaxResponse {
		return siteverifyAnswer{}, errors.New("siteverify answer too large")
	}
	var ans siteverifyAnswer
	if err := json.Unmarshal(body, &ans); err != nil {
		return siteverifyAnswer{}, errors.New("siteverify answer is not JSON")
	}
	return ans, nil
}
