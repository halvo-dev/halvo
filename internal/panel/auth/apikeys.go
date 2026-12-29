package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Account and application API keys (SPEC-0009 D16–D20, D38, D40, D41,
// D56, D72, D85; TASK-0084; T-B10, T-B02, T-D02, S-01, S-03, S-09, S-13).
//
// A key is created in sudo mode (D9) by a compliant user (D40), shown
// once and stored as SHA-256 with its public prefix (apikey_format.go).
// AuthenticateKey turns a presented bearer key into an APIKey: format and
// checksum, the prefix lookup and a constant-time hash comparison, then
// the IP allowlist before anything else (D18), expiry and the password
// binding (D20), the per-key rate limit (D19, S-09: never a global key),
// the access matrix for the key's kind (D38) and compliance (D8, D40). No
// result is cached across requests (D20). The authz subject of the
// request is authz.NewKeySubject, whose grants are the intersection of
// the key's scopes with its user's (creator's) current grants.
//
// Lock order (rootguard.go): auth.users rows ascending → auth.sessions →
// auth.tickets → the application-key instance lock → auth.api_keys → the
// revocation log head last. A creation locks its user FOR UPDATE (the
// per-user limit), then (application keys) the instance lock, then inserts
// the key. LockForIssueKey takes the user row FOR SHARE, then the key row
// FOR SHARE. A deletion locks the user rows FOR UPDATE (actor and key
// user, ascending), bumps auth_version, rotates the acting session, deletes
// the key and writes RevokeUser (D41, D72). None of them takes the
// login-method lock, so none waits on a lock to the left of one it holds.

// Limits of D56 and SPEC-0009 § Limits.
const (
	AccountKeysPerUser         = 25
	ApplicationKeysPerCreator  = 25
	ApplicationKeysPerInstance = 500
	MaxKeyAllowedIPs           = 50
	MaxKeyScopes               = 64
	MaxKeyDescription          = 191
	// KeyTouchInterval bounds the last-use writes (D16).
	KeyTouchInterval = time.Minute
	// KeyRateWindow is the window of the per-key request limits (D19).
	KeyRateWindow = time.Minute
	// Default per-key request limits per KeyRateWindow (api.rate_limit.*).
	DefaultClientKeyRate      = 240
	DefaultApplicationKeyRate = 600
	// KeyIPDeniedEvents bounds the auth:api-key.ip-denied events per key
	// and KeyRateWindow: a key that leaked keeps its refusals, but cannot
	// flood the activity log (S-09).
	KeyIPDeniedEvents = 10
)

// applicationKeyLock is the advisory lock key of the instance-wide
// application key count ("halvoapk"); it is taken after the creator's
// user row and before any auth.api_keys row.
const applicationKeyLock int64 = 0x68616c766f61706b

// Hook points of the API-key race tests.
const (
	// HookKeyCreateLocked: a creation holds its user row (and the instance
	// lock), before the insert.
	HookKeyCreateLocked = "auth.api_key.create.locked"
	// HookKeyIssueLocked: LockForIssueKey holds the user and key rows FOR
	// SHARE, before it returns.
	HookKeyIssueLocked = "auth.api_key.issue.locked"
	// HookKeyAuthenticated: RequireSession authenticated a key request,
	// before the handler runs.
	HookKeyAuthenticated = "auth.api_key.authenticated"
	// HookKeyDeleted: a deletion deleted the key, bumped auth_version and
	// wrote the revocation, before commit.
	HookKeyDeleted = "auth.api_key.deleted"
)

var (
	// ErrKeyInvalid answers an unknown, malformed, expired or ended key
	// (D18: 401 token_invalid). It never names the presented key.
	ErrKeyInvalid = problem.New(apierrors.TokenInvalid, "The API key is invalid, expired or revoked.")
	// ErrKeyIPDenied answers a key presented from an address outside its
	// allowlist (D18).
	ErrKeyIPDenied = problem.New(apierrors.ApiKeyIpDenied, "This API key is not allowed from this address.")
	// ErrKeyNotAllowed answers an API key on a route its kind never
	// reaches (D38).
	ErrKeyNotAllowed = problem.New(apierrors.ApiKeyNotAllowed, "API keys cannot use this route.")
	// ErrKeyLimit answers a creation beyond the D56 limits.
	ErrKeyLimit = problem.New(apierrors.ApiKeyLimitReached, "The API key limit is reached.")
	// ErrKeyNotFound answers an unknown key ID (or another user's key).
	ErrKeyNotFound = problem.New(apierrors.NotFound, "No such API key.")
)

// APIKey is the API key that authenticated a request.
type APIKey struct {
	ID     string
	Kind   KeyKind
	Format KeyFormat
	// User is the account key's user or the application key's creator,
	// with the root flag read in this request (the base of its grants,
	// never a root bypass of the key).
	User User
	// Scopes are the key's scopes; nil is an account key with every
	// server permission of its user (D56).
	Scopes []string
	// AuthVersion is the user's auth_version when the key was
	// authenticated; LockForIssueKey refuses an issuance once it moved
	// (the request's authorization snapshot is stale).
	AuthVersion int64
	// creatorAllowed is the request's check of the application key
	// creator's admin.api_keys.manage (KeyRequest.CreatorAllowed),
	// repeated by LockForIssueKey under the user row lock.
	creatorAllowed func(ctx context.Context, creator User) (bool, error)
}

type apiKeyCtx struct{}

// WithAPIKey returns ctx carrying the API key that authenticated the
// request (RequireSession).
func WithAPIKey(ctx context.Context, k APIKey) context.Context {
	return context.WithValue(ctx, apiKeyCtx{}, k)
}

// APIKeyFrom returns the API key of ctx; ok is false for a request that
// was not authenticated by a key.
func APIKeyFrom(ctx context.Context) (APIKey, bool) {
	k, ok := ctx.Value(apiKeyCtx{}).(APIKey)
	if !ok || k.ID == "" || k.User.ID == "" {
		return APIKey{}, false
	}
	return k, true
}

// KeyInfo is a stored key without its secret (ApiKey, S-13).
type KeyInfo struct {
	ID     string
	Kind   KeyKind
	Format KeyFormat
	UserID string
	// Identifier is the first 16 characters of the key (SPEC-0016 D5).
	Identifier  string
	Prefix      string
	Description string
	Scopes      []string
	AllowedIPs  []string
	ExpiresAt   *time.Time
	LastUsedAt  *time.Time
	LastUsedIP  *string
	CreatedAt   time.Time
}

// KeyRates are the per-key request limits per minute (api.rate_limit.client
// and .application, D19).
type KeyRates struct {
	Client      int
	Application int
}

// KeyRateSource reads the current limits (the settings store, app.go).
type KeyRateSource func(ctx context.Context) (KeyRates, error)

// SetKeyRates wires the per-key limits (set once at startup); nil restores
// the defaults (240 and 600 per minute).
func (s *Service) SetKeyRates(fn KeyRateSource) {
	if fn == nil {
		s.keyRates.Store(nil)
		return
	}
	s.keyRates.Store(&fn)
}

func (s *Service) currentKeyRates(ctx context.Context) (KeyRates, error) {
	rates := KeyRates{Client: DefaultClientKeyRate, Application: DefaultApplicationKeyRate}
	if fn := s.keyRates.Load(); fn != nil {
		r, err := (*fn)(ctx)
		if err != nil {
			return KeyRates{}, fmt.Errorf("auth: api key rates: %w", err)
		}
		rates = r
	}
	return rates, nil
}

// keyFields are the API-key fields of Service.
type keyFields struct {
	keyRates atomic.Pointer[KeyRateSource]
	// keySource draws new keys (newKey; prefix collision tests replace it,
	// export_test.go).
	keySource func(KeyKind) (secret.Secret, ParsedKey)
	// compatKeySource is keySource for the formats of other panels
	// (newCompatKey).
	compatKeySource func(KeyKind, KeyFormat) (secret.Secret, ParsedKey)
	// keyIPDenied bounds the ip-denied events per key.
	keyIPDenied *ratelimit.Limiter
}

func newKeyFields(dbtx db.DBTX, s *Service) error {
	lim, err := ratelimit.New(dbtx, s.clock, "auth.api_key.ip_denied", KeyIPDeniedEvents, KeyRateWindow)
	if err != nil {
		return err
	}
	s.keyIPDenied = lim
	s.keySource = newKey
	s.compatKeySource = newCompatKey
	return nil
}

// CreateKeyInput is one key creation (createAccountApiKey,
// createApplicationApiKey). Scopes nil means omitted, Format "" FormatHalvo.
type CreateKeyInput struct {
	Kind        KeyKind
	Format      KeyFormat
	Description string
	Scopes      []string
	AllowedIPs  []string
	ExpiresAt   *time.Time
	Client      Client
}

// ValidateKeyInput checks the fields of a creation (D16, D17, D56) and
// returns the normalized scopes and allowlist: description ≤ 191
// characters without NUL; scopes omitted only for account keys, otherwise
// 1–64 distinct, key-grantable catalog permissions of the kind's scope
// (server.* for account keys, admin.* for application keys), for an
// application key of another panel only those of its resource matrix
// (checkCompatScopes); a known format; ≤ 50 allowlist entries,
// each an IPv4 or IPv6 address or CIDR (stored as its canonical prefix,
// duplicates once); an expiry in the future.
func ValidateKeyInput(in CreateKeyInput, now time.Time) (scopes, allowed []string, err error) {
	var fields []problem.FieldError
	if utf8.RuneCountInString(in.Description) > MaxKeyDescription || !utf8.ValidString(in.Description) || strings.ContainsRune(in.Description, 0) {
		fields = append(fields, problem.Field("/description", apierrors.ValidationFailed))
	}
	want := permissions.ServerScope
	if in.Kind == KeyApplication {
		want = permissions.AdminScope
	}
	switch {
	case in.Kind != KeyAccount && in.Kind != KeyApplication:
		return nil, nil, errors.New("auth: unknown key kind")
	case in.Scopes == nil && in.Kind == KeyApplication:
		fields = append(fields, problem.Field("/scopes", apierrors.ValidationFailed))
	case in.Scopes != nil && (len(in.Scopes) < 1 || len(in.Scopes) > MaxKeyScopes):
		fields = append(fields, problem.Field("/scopes", apierrors.ValidationFailed))
	case in.Scopes != nil:
		seen := map[string]bool{}
		scopes = []string{}
		for i, sc := range in.Scopes {
			d, ok := permissions.Describe(permissions.Permission(sc))
			if !ok || d.Scope != want || !slices.Contains(d.GrantableTo, permissions.APIKey) || seen[sc] {
				fields = append(fields, problem.Field(fmt.Sprintf("/scopes/%d", i), apierrors.ValidationFailed))
				continue
			}
			seen[sc] = true
			scopes = append(scopes, sc)
		}
	}
	switch in.Format {
	case "", FormatHalvo:
	case FormatPterodactyl, FormatPelican:
		if in.Kind == KeyApplication && len(fields) == 0 {
			fields = append(fields, checkCompatScopes(in.Format, scopes)...)
		}
	default:
		fields = append(fields, problem.Field("/format", apierrors.ValidationFailed))
	}
	allowed = []string{}
	if len(in.AllowedIPs) > MaxKeyAllowedIPs {
		fields = append(fields, problem.Field("/allowed_ips", apierrors.ValidationFailed))
	} else {
		for i, raw := range in.AllowedIPs {
			p, ok := parseAllowed(raw)
			if !ok {
				fields = append(fields, problem.Field(fmt.Sprintf("/allowed_ips/%d", i), apierrors.ValidationFailed))
				continue
			}
			if c := p.String(); !slices.Contains(allowed, c) {
				allowed = append(allowed, c)
			}
		}
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(now) {
		fields = append(fields, problem.Field("/expires_at", apierrors.ValidationFailed))
	}
	if len(fields) > 0 {
		return nil, nil, problem.Validation(fields...)
	}
	return scopes, allowed, nil
}

// parseAllowed reads one allowlist entry: an address (its single-address
// prefix) or a CIDR, masked to its canonical form. Zones and IPv4-mapped
// IPv6 forms are refused (an entry must say what it matches).
func parseAllowed(raw string) (netip.Prefix, bool) {
	if len(raw) == 0 || len(raw) > 43 || strings.ContainsAny(raw, "%") {
		return netip.Prefix{}, false
	}
	if strings.Contains(raw, "/") {
		p, err := netip.ParsePrefix(raw)
		if err != nil || p.Addr().Is4In6() {
			return netip.Prefix{}, false
		}
		return p.Masked(), true
	}
	a, err := netip.ParseAddr(raw)
	if err != nil || a.Is4In6() {
		return netip.Prefix{}, false
	}
	return netip.PrefixFrom(a, a.BitLen()), true
}

// keyAllows reports whether ip is in the stored allowlist (an empty list
// allows every address).
func keyAllows(allowed []string, ip netip.Addr) bool {
	if len(allowed) == 0 {
		return true
	}
	ip = ip.Unmap()
	if !ip.IsValid() {
		return false
	}
	for _, raw := range allowed {
		p, err := netip.ParsePrefix(raw)
		if err == nil && p.Contains(ip) {
			return true
		}
	}
	return false
}

// CreateKey creates a key of in.Kind for sess's user (account keys) or
// with sess's user as the creator (application keys; the caller checked
// admin.api_keys.manage and that the creator holds every scope, D17) in
// sudo mode (D9): one transaction holds the user row FOR UPDATE, re-checks
// the session and its sudo ticket and the user's compliance (D40), counts
// the keys against D56 (application keys also instance-wide under the
// instance lock), inserts the key (a prefix collision draws a new one,
// D56) and records account:api-key.create or admin:api-key.create. The
// result carries the key once.
func (s *Service) CreateKey(ctx context.Context, sess Session, in CreateKeyInput) (KeyInfo, secret.Secret, error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return KeyInfo{}, secret.Secret{}, ErrUnauthorized
	}
	now := s.clock.Now()
	scopes, allowed, err := ValidateKeyInput(in, now)
	if err != nil {
		return KeyInfo{}, secret.Secret{}, err
	}
	if in.Scopes == nil {
		scopes = nil
	}
	format := in.Format
	if format == "" {
		format = FormatHalvo
	}
	var info KeyInfo
	var key secret.Secret
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		av, err := q.LockUserForUpdate(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		// The sudo ticket is checked against the clock after the user row
		// lock, never a time read before a lock wait (rv0155 F1).
		now := s.clock.Now()
		if err := s.requireSudo(ctx, tx, sess, av, now); err != nil {
			return err
		}
		u, err := q.GetUserState(ctx, sess.User.ID)
		if err != nil {
			return err
		}
		ok, err := s.Compliant(ctx, tx, User{ID: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin})
		if err != nil {
			return err
		}
		if !ok {
			return ErrMfaRequired
		}
		n, err := q.CountApiKeys(ctx, store.CountApiKeysParams{UserID: sess.User.ID, Kind: string(in.Kind)})
		if err != nil {
			return err
		}
		limit := AccountKeysPerUser
		if in.Kind == KeyApplication {
			limit = ApplicationKeysPerCreator
		}
		if n >= int64(limit) {
			return ErrKeyLimit
		}
		if in.Kind == KeyApplication {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", applicationKeyLock); err != nil {
				return fmt.Errorf("auth: application key lock: %w", err)
			}
			total, err := q.CountApiKeysOfKind(ctx, string(KeyApplication))
			if err != nil {
				return err
			}
			if total >= ApplicationKeysPerInstance {
				return ErrKeyLimit
			}
		}
		s.Hooks.Run(ctx, HookKeyCreateLocked)
		id := ids.New(ids.Key)
		for attempt := 0; ; attempt++ {
			if attempt == 8 {
				return errors.New("auth: no free API key prefix after 8 draws")
			}
			k, parsed := s.drawKey(in.Kind, format)
			rows, err := q.InsertApiKey(ctx, store.InsertApiKeyParams{
				ID: id, Kind: string(in.Kind), Format: string(format), Identifier: storedIdentifier(parsed), Prefix: parsed.Prefix, KeySha256: parsed.Hash[:], Description: in.Description,
				Scopes: scopes, AllowedIps: allowed, ExpiresAt: in.ExpiresAt, CreatedAt: now, UserID: sess.User.ID,
			})
			if err != nil {
				return fmt.Errorf("auth: insert api key: %w", err)
			}
			if rows == 1 {
				key = k
				info = KeyInfo{ID: id, Kind: in.Kind, Format: format, UserID: sess.User.ID, Identifier: parsed.Identifier, Prefix: parsed.Prefix, Description: in.Description,
					Scopes: scopes, AllowedIPs: allowed, ExpiresAt: in.ExpiresAt, CreatedAt: now}
				break
			}
		}
		name := activity.AccountApiKeyCreate
		if in.Kind == KeyApplication {
			name = activity.AdminApiKeyCreate
		}
		ev := userEvent(name, sess.User.ID, in.Client, noProps())
		ev.Subjects = append(ev.Subjects, activity.Subject{Type: "api_key", ID: id})
		ev.Actor.IsAdmin = in.Kind == KeyApplication
		return s.record(ctx, tx, ev)
	})
	switch {
	case errors.Is(err, ErrUnauthorized), errors.Is(err, ErrSudoRequired), errors.Is(err, ErrMfaRequired), errors.Is(err, ErrKeyLimit):
		return KeyInfo{}, secret.Secret{}, err
	case err != nil:
		return KeyInfo{}, secret.Secret{}, fmt.Errorf("auth: create api key: %w", err)
	}
	s.logger.InfoContext(ctx, "API key created", "user_id", sess.User.ID, "key_id", info.ID, "kind", string(in.Kind), "format", string(format), "prefix", info.Prefix)
	return info, key, nil
}

// drawKey draws a new key of kind in format.
func (s *Service) drawKey(kind KeyKind, format KeyFormat) (secret.Secret, ParsedKey) {
	if format == FormatHalvo {
		return s.keySource(kind)
	}
	return s.compatKeySource(kind, format)
}

// storedIdentifier is the identifier column of a key: NULL for a native key,
// which is looked up by its prefix.
func storedIdentifier(k ParsedKey) *string {
	if k.Format == FormatHalvo {
		return nil
	}
	return &k.Identifier
}

// keyIdentity returns the format and the identifier of a stored key.
func keyIdentity(kind, format, prefix string, identifier *string) (KeyFormat, string) {
	if identifier != nil {
		return KeyFormat(format), *identifier
	}
	return KeyFormat(format), nativeIdentifier(KeyKind(kind), prefix)
}

// KeyRequest is one bearer authentication (D18): the presented key, the
// request's client and the access-matrix class of its route; SessionOnly
// marks an operation of a key class whose handler refuses every key (the
// application class's resetAdminUserMfa, TASK-0090 F6).
type KeyRequest struct {
	Presented   secret.Secret
	Client      Client
	Class       permissions.RouteClass
	SessionOnly bool
	// CreatorAllowed reports whether an application key's creator still
	// holds admin.api_keys.manage (D20; the authorizer of the HTTP layer);
	// nil leaves it to the grant model (authz.KeyGrant).
	CreatorAllowed func(ctx context.Context, creator User) (bool, error)
}

// dummyKeyHash is compared when no key has the presented prefix, so both
// refusals cost one comparison.
var dummyKeyHash = make([]byte, 32)

// AuthenticateKey authenticates a bearer key (D16–D20, D38, D40): in
// order the format and checksum, the prefix lookup with a constant-time
// comparison of the SHA-256 (ErrKeyInvalid), the IP allowlist (D18:
// before anything else of the key's use; ErrKeyIPDenied and
// auth:api-key.ip-denied), the expiry, the password binding and the
// application key creator's admin.api_keys.manage (ErrKeyInvalid, D20),
// the per-key rate limit (problem.RateLimited), the
// access matrix for the key's kind (ErrKeyNotAllowed) and the compliance
// of the user (ErrMfaRequired). An admitted key's last use is written at
// most once per minute. Nothing is cached across requests (D20). A key in the
// format of another panel is ErrKeyInvalid here (T-A06); its counterpart is
// AuthenticateCompatKey.
func (s *Service) AuthenticateKey(ctx context.Context, in KeyRequest) (APIKey, error) {
	parsed, ok := ParseKey(in.Presented)
	if !ok {
		return APIKey{}, ErrKeyInvalid
	}
	row, err := store.New(s.pool).ApiKeyByPrefix(ctx, parsed.Prefix)
	found := err == nil
	if err != nil && !db.IsNoRows(err) {
		return APIKey{}, fmt.Errorf("auth: api key: %w", err)
	}
	stored := dummyKeyHash
	if found {
		stored = row.KeySha256
	}
	if subtle.ConstantTimeCompare(parsed.Hash[:], stored) != 1 || !found || KeyKind(row.Kind) != parsed.Kind {
		return APIKey{}, ErrKeyInvalid
	}
	return s.admitKey(ctx, row, in)
}

// admitKey runs the checks behind the hash comparison (AuthenticateKey,
// AuthenticateCompatKey) for the key of row, which the presented secret
// matched.
func (s *Service) admitKey(ctx context.Context, row store.ApiKeyByPrefixRow, in KeyRequest) (APIKey, error) {
	key := APIKey{
		ID: row.ID, Kind: KeyKind(row.Kind), Format: KeyFormat(row.Format), Scopes: row.Scopes, AuthVersion: row.AuthVersion,
		User: User{ID: row.UserID, Username: row.Username, Email: row.Email, RootAdmin: row.RootAdmin},
	}
	now := s.clock.Now()
	if !keyAllows(row.AllowedIps, in.Client.IP) {
		if err := s.recordIPDenied(ctx, key, in.Client); err != nil {
			return APIKey{}, err
		}
		return APIKey{}, ErrKeyIPDenied
	}
	if (row.ExpiresAt != nil && !now.Before(*row.ExpiresAt)) || !row.PasswordCurrent {
		return APIKey{}, ErrKeyInvalid
	}
	// SPEC-0009 D51, SPEC-0010 D9 (TASK-0155): the key of a suspended user
	// (an account key's user, an application key's creator) is refused;
	// the hash comparison above ran as for every key.
	if row.Suspended {
		return APIKey{}, ErrAccountSuspended
	}
	key.creatorAllowed = in.CreatorAllowed
	if key.Kind == KeyApplication && in.CreatorAllowed != nil {
		ok, err := in.CreatorAllowed(ctx, key.User)
		if err != nil {
			return APIKey{}, err
		}
		if !ok {
			return APIKey{}, ErrKeyInvalid
		}
	}
	if err := s.limitKey(ctx, key); err != nil {
		return APIKey{}, err
	}
	if in.SessionOnly {
		return APIKey{}, ErrKeyNotAllowed
	}
	if err := AdmitKey(in.Class, key.Kind); err != nil {
		return APIKey{}, err
	}
	compliant, err := s.Compliant(ctx, nil, key.User)
	if err != nil {
		return APIKey{}, err
	}
	if !compliant {
		return APIKey{}, ErrMfaRequired
	}
	if row.LastUsedAt == nil || !row.LastUsedAt.After(now.Add(-KeyTouchInterval)) {
		ip := in.Client.IP.Unmap().String()
		var ipp *string
		if in.Client.IP.IsValid() {
			ipp = &ip
		}
		cutoff := now.Add(-KeyTouchInterval)
		if err := store.New(s.pool).TouchApiKey(ctx, store.TouchApiKeyParams{Now: &now, Ip: ipp, ID: key.ID, Cutoff: &cutoff}); err != nil {
			return APIKey{}, fmt.Errorf("auth: api key last use: %w", err)
		}
	}
	return key, nil
}

// limitKey counts one request of key against its kind's per-minute limit
// (D19; the bucket names the key, never a global one, S-09).
func (s *Service) limitKey(ctx context.Context, key APIKey) error {
	rates, err := s.currentKeyRates(ctx)
	if err != nil {
		return err
	}
	class, limit := "auth.api_key.client", rates.Client
	if key.Kind == KeyApplication {
		class, limit = "auth.api_key.application", rates.Application
	}
	lim, err := ratelimit.New(s.pool, s.clock, class, limit, KeyRateWindow)
	if err != nil {
		return fmt.Errorf("auth: api key limit: %w", err)
	}
	ok, retry, err := lim.Allow(ctx, key.ID)
	if err != nil {
		return fmt.Errorf("auth: api key limit: %w", err)
	}
	if !ok {
		return problem.RateLimited(retry)
	}
	return nil
}

// recordIPDenied records auth:api-key.ip-denied for key (actor the key,
// subjects its user and the key, D18), at most KeyIPDeniedEvents per key
// and minute.
func (s *Service) recordIPDenied(ctx context.Context, key APIKey, c Client) error {
	ok, _, err := s.keyIPDenied.Allow(ctx, key.ID)
	if err != nil || !ok {
		return err
	}
	ev := activity.Event{
		Name:       activity.AuthApiKeyIpDenied,
		Actor:      activity.Actor{Kind: activity.APIKeyActor, ID: key.ID},
		Subjects:   []activity.Subject{{Type: "user", ID: key.User.ID}, {Type: "api_key", ID: key.ID}},
		Properties: noProps(),
		IP:         c.IP,
		UserAgent:  eventUserAgent(c.UserAgent),
	}
	if err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error { return s.record(ctx, tx, ev) }); err != nil {
		return fmt.Errorf("auth: api key ip denied: %w", err)
	}
	return nil
}

// LockForIssueKey is LockForIssue for a request authenticated by key
// (D41): in the caller's transaction it takes the user row FOR SHARE and
// then the key row FOR SHARE, re-checks that the key exists, is not
// expired and is still bound to the user's password, that the user's
// auth_version and root flag are still the ones the request was
// authenticated with (a demotion, role change, session or key revocation
// in between makes the request's authorization snapshot stale; the client
// retries with a fresh request) and that an application key's creator
// still holds admin.api_keys.manage (ErrKeyInvalid), and that the user
// complies (ErrMfaRequired); it returns the user's auth_version, the av of
// the credential to sign, which then equals the one the request was
// authorized under. Every change of the user's grants or root flag bumps
// auth_version under the user row FOR UPDATE (SPEC-0010 D6), and a key
// deletion takes that lock too, so either it waits for the issuing
// transaction (whose token then dies at the bump) or the issuance waits
// for it and is refused.
func (s *Service) LockForIssueKey(ctx context.Context, tx pgx.Tx, key APIKey) (int64, error) {
	if key.ID == "" || key.User.ID == "" || key.AuthVersion < 1 {
		return 0, ErrUnauthorized
	}
	q := store.New(tx)
	u, err := q.LockUserForShare(ctx, key.User.ID)
	if db.IsNoRows(err) {
		return 0, ErrKeyInvalid
	}
	if err != nil {
		return 0, fmt.Errorf("auth: lock user: %w", err)
	}
	if u.AuthVersion != key.AuthVersion || u.RootAdmin != key.User.RootAdmin {
		return 0, ErrKeyInvalid
	}
	if u.Suspended {
		return 0, ErrAccountSuspended
	}
	k, err := q.LockApiKeyForShare(ctx, store.LockApiKeyForShareParams{ID: key.ID, UserID: key.User.ID})
	if db.IsNoRows(err) {
		return 0, ErrKeyInvalid
	}
	if err != nil {
		return 0, fmt.Errorf("auth: lock api key: %w", err)
	}
	if KeyKind(k.Kind) != key.Kind || (k.ExpiresAt != nil && !s.clock.Now().Before(*k.ExpiresAt)) || !k.PasswordCurrent {
		return 0, ErrKeyInvalid
	}
	if key.Kind == KeyApplication && key.creatorAllowed != nil {
		// Under the user row lock no grant change of the creator can
		// commit, so this read agrees with the locked auth_version.
		ok, err := key.creatorAllowed(ctx, key.User)
		if err != nil {
			return 0, err
		}
		if !ok {
			return 0, ErrKeyInvalid
		}
	}
	ok, err := s.Compliant(ctx, tx, key.User)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, ErrMfaRequired
	}
	s.Hooks.Run(ctx, HookKeyIssueLocked)
	return u.AuthVersion, nil
}

// ListKeys returns one keyset page (IDs after after, at most limit) of
// sess's account keys (kind account) or of every creator's application
// keys (kind application; the caller checked admin.api_keys.read).
func (s *Service) ListKeys(ctx context.Context, sess Session, kind KeyKind, after string, limit int) ([]KeyInfo, error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return nil, ErrUnauthorized
	}
	return s.listKeys(ctx, sess.User.ID, kind, after, limit)
}

func (s *Service) listKeys(ctx context.Context, userID string, kind KeyKind, after string, limit int) ([]KeyInfo, error) {
	q := store.New(s.pool)
	n := int32(min(max(limit, 1), 100))
	var out []KeyInfo
	switch kind {
	case KeyAccount:
		rows, err := q.ListAccountApiKeys(ctx, store.ListAccountApiKeysParams{UserID: userID, After: after, N: n})
		if err != nil {
			return nil, fmt.Errorf("auth: list api keys: %w", err)
		}
		for _, r := range rows {
			format, identifier := keyIdentity(r.Kind, r.Format, r.Prefix, r.Identifier)
			out = append(out, KeyInfo{ID: r.ID, Kind: KeyKind(r.Kind), Format: format, UserID: r.UserID, Identifier: identifier, Prefix: r.Prefix, Description: r.Description,
				Scopes: r.Scopes, AllowedIPs: r.AllowedIps, ExpiresAt: r.ExpiresAt, LastUsedAt: r.LastUsedAt, LastUsedIP: r.LastUsedIp, CreatedAt: r.CreatedAt})
		}
	case KeyApplication:
		rows, err := q.ListApplicationApiKeys(ctx, store.ListApplicationApiKeysParams{After: after, N: n})
		if err != nil {
			return nil, fmt.Errorf("auth: list api keys: %w", err)
		}
		for _, r := range rows {
			format, identifier := keyIdentity(r.Kind, r.Format, r.Prefix, r.Identifier)
			out = append(out, KeyInfo{ID: r.ID, Kind: KeyKind(r.Kind), Format: format, UserID: r.UserID, Identifier: identifier, Prefix: r.Prefix, Description: r.Description,
				Scopes: r.Scopes, AllowedIPs: r.AllowedIps, ExpiresAt: r.ExpiresAt, LastUsedAt: r.LastUsedAt, LastUsedIP: r.LastUsedIp, CreatedAt: r.CreatedAt})
		}
	default:
		return nil, errors.New("auth: unknown key kind")
	}
	return out, nil
}

// DeleteKey deletes the key keyID of kind in sudo mode (D9, D41, D72): an
// account key only of sess's own user (another user's key is
// ErrKeyNotFound), an application key of any creator (the caller checked
// admin.api_keys.manage). One transaction locks the acting user's and the
// key user's rows FOR UPDATE in ascending ID order, re-checks the session
// and its sudo ticket, bumps the key user's auth_version, deletes the key
// user's other sessions and re-stamps the acting session on a rotated ID
// when it belongs to the key user (rotateSession, keepSudo), deletes the
// key, writes the RevokeUser entry
// (the revocation log head last) and records account:api-key.delete or
// admin:api-key.delete. Every data-path token the key (or any other
// credential of its user) issued dies at its next check. The result is
// the acting session's rotated cookie, or nil when the acting session was
// not affected.
func (s *Service) DeleteKey(ctx context.Context, sess Session, kind KeyKind, keyID string, c Client) (*LoginResult, error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return nil, ErrUnauthorized
	}
	if s.revoker == nil {
		return nil, errors.New("auth: no revoker wired; refusing a key deletion without revocation")
	}
	if !ids.Valid(ids.Key, keyID) || (kind != KeyAccount && kind != KeyApplication) {
		return nil, ErrKeyNotFound
	}
	var res *LoginResult
	var owner string
	var next int64
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		var err error
		owner, err = q.ApiKeyUser(ctx, store.ApiKeyUserParams{ID: keyID, Kind: string(kind)})
		if db.IsNoRows(err) || (err == nil && kind == KeyAccount && owner != sess.User.ID) {
			return ErrKeyNotFound
		}
		if err != nil {
			return err
		}
		users := []string{sess.User.ID}
		if owner != sess.User.ID {
			users = append(users, owner)
		}
		slices.Sort(users)
		locked, err := q.LockUsersForUpdate(ctx, users)
		if err != nil {
			return err
		}
		versions := map[string]int64{}
		for _, u := range locked {
			versions[u.ID] = u.AuthVersion
		}
		av, ok := versions[sess.User.ID]
		if !ok {
			return ErrUnauthorized
		}
		if _, ok := versions[owner]; !ok {
			return ErrKeyNotFound
		}
		if err := s.requireSudo(ctx, tx, sess, av, s.clock.Now()); err != nil {
			return err
		}
		if next, err = q.BumpAuthVersion(ctx, owner); err != nil {
			return err
		}
		// D72: every other session of the key user logs in again (their
		// rows carry the old auth_version; they are deleted like
		// revoke-others does), the acting one is re-stamped.
		if owner == sess.User.ID {
			if _, err := q.DeleteOtherUserSessions(ctx, store.DeleteOtherUserSessionsParams{UserID: owner, Keep: sess.ID}); err != nil {
				return err
			}
			if res, err = s.rotateSession(ctx, tx, sess.User.ID, sess.ID, next, true); err != nil {
				return err
			}
		} else if _, err := q.DeleteUserSessions(ctx, owner); err != nil {
			return err
		}
		n, err := q.DeleteApiKey(ctx, store.DeleteApiKeyParams{ID: keyID, Kind: string(kind), UserID: owner})
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrKeyNotFound
		}
		if err := s.revoker.RevokeUser(ctx, tx, owner, next); err != nil {
			return err
		}
		s.Hooks.Run(ctx, HookKeyDeleted)
		name := activity.AccountApiKeyDelete
		if kind == KeyApplication {
			name = activity.AdminApiKeyDelete
		}
		ev := userEvent(name, sess.User.ID, c, noProps())
		ev.Subjects = []activity.Subject{{Type: "user", ID: owner}, {Type: "api_key", ID: keyID}}
		ev.Actor.IsAdmin = kind == KeyApplication
		return s.record(ctx, tx, ev)
	})
	switch {
	case errors.Is(err, ErrUnauthorized), errors.Is(err, ErrSudoRequired), errors.Is(err, ErrKeyNotFound):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("auth: delete api key: %w", err)
	}
	s.logger.InfoContext(ctx, "API key deleted; every credential of its user was revoked",
		"user_id", owner, "key_id", keyID, "kind", string(kind), "auth_version", next)
	return res, nil
}
