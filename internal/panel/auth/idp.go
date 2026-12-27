package auth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Identity providers (SPEC-0009 D13, D14, D43, D49, D78, D89, D99, D104;
// TASK-0083, TASK-0547; T-A01, S-13).
//
// A provider is a row of auth.identity_providers: one generic OIDC kind
// (go-oidc) and six fixed adapters (Discord, GitHub, Steam, Facebook, X and
// Bitbucket Cloud). The client
// secret is envelope-encrypted with the master key and never leaves the
// service. Creating a provider and every trust-widening change need a
// human root admin's session in sudo mode (D43, D49, D89); a provider with
// linked identities keeps its issuer and discovery URL (D43).

// Provider kinds (IdentityProviderKind).
const (
	KindOIDC      = "oidc"
	KindDiscord   = "discord"
	KindGitHub    = "github"
	KindSteam     = "steam"
	KindFacebook  = "facebook"
	KindX         = "x"
	KindBitbucket = "bitbucket"
)

// Provider limits (SPEC-0009 § Limits, the contract).
const (
	// ProviderLimit bounds the providers of an instance.
	ProviderLimit = 64
	// IdentityLimit bounds the linked identities of a user.
	IdentityLimit = 64
	// CAPEMMax bounds ca_pem in bytes (D78).
	CAPEMMax        = 65536
	providerNameMax = 64
)

// Adapter domains: the issuer of a fixed adapter's identities (D43).
const (
	DomainDiscord   = "discord.com"
	DomainGitHub    = "github.com"
	DomainSteam     = "steamcommunity.com"
	DomainFacebook  = "facebook.com"
	DomainX         = "x.com"
	DomainBitbucket = "bitbucket.org"
)

// Allowed ID token algorithms (D44): never none or HMAC.
var (
	knownAlgs   = []string{"RS256", "ES256", "EdDSA", "PS256"}
	defaultAlgs = []string{"RS256", "ES256", "EdDSA"}
)

// Errors of the provider administration.
var (
	// ErrProviderNotFound: no provider has this ID.
	ErrProviderNotFound = problem.New(apierrors.NotFound, "This identity provider does not exist.")
	// ErrProviderInUse: the issuer or discovery URL of a provider with
	// linked identities (D43).
	ErrProviderInUse = problem.New(apierrors.IdentityProviderInUse,
		"Users are linked to this provider, so its issuer and discovery address cannot change. Create a new provider instead.")
	// ErrProviderAppInUse: the client ID of a Facebook provider with linked
	// identities. Facebook gives every app its own IDs of the same people, so
	// for another app the stored ones do not name the linked users.
	ErrProviderAppInUse = problem.New(apierrors.IdentityProviderInUse,
		"Users are linked to this provider, and Facebook gives every app its own user IDs, so the client ID cannot change. Create a new provider instead.")
	// ErrProviderLimit: the instance has ProviderLimit providers.
	ErrProviderLimit = problem.New(apierrors.Conflict, "This instance has reached the limit of 64 identity providers.")
	// ErrProviderLastRoot: disabling the provider would leave no root
	// admin who can log in (TASK-0083 review R1; updateIdentityProvider has
	// no last_root_admin code, so 409 conflict).
	ErrProviderLastRoot = problem.New(apierrors.Conflict,
		"Without this provider no root administrator could sign in. Give a root administrator another way to sign in first.")
	// ErrProviderLastLogin: deleting the provider would leave a user
	// without any login method, or the instance without a root admin who
	// can log in (D14, review R1).
	ErrProviderLastLogin = problem.New(apierrors.IdentityLastLoginMethod,
		"For some users this provider is the only way to sign in. They need another login method first.")
)

// IdentityProvider is a provider as the admin API shows it (never the
// client secret, S-13).
type IdentityProvider struct {
	ID                  string
	Kind                string
	Name                string
	ClientID            string
	HasClientSecret     bool
	Issuer              *string
	DiscoveryURL        *string
	Scopes              []string
	AllowedAlgs         []string
	AzpRequired         bool
	AllowPrivateNetwork bool
	CreateUsers         bool
	LinkByEmail         bool
	Enabled             bool
	CAPEM               *string
	RedirectURI         string
	IdentityCount       int
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// Opt is an optional member of a create or update: Set reports presence.
type Opt[T any] struct {
	Set bool
	V   T
}

// Some returns a present Opt.
func Some[T any](v T) Opt[T] { return Opt[T]{Set: true, V: v} }

// ProviderInput is the body of createIdentityProvider (Kind set) or
// updateIdentityProvider (Kind empty): absent members stay unchanged or
// take the defaults.
type ProviderInput struct {
	Kind                string
	Name                Opt[string]
	ClientID            Opt[string]
	ClientSecret        Opt[secret.Secret]
	Issuer              Opt[string]
	DiscoveryURL        Opt[string]
	Scopes              Opt[[]string]
	AllowedAlgs         Opt[[]string]
	AzpRequired         Opt[bool]
	AllowPrivateNetwork Opt[bool]
	CreateUsers         Opt[bool]
	LinkByEmail         Opt[bool]
	Enabled             Opt[bool]
	CAPEM               Opt[*string]
}

// providerRow is the stored configuration of a provider.
type providerRow struct {
	id, kind, name, clientID string
	secretEnvelope           []byte
	issuer, discoveryURL     *string
	scopes, algs             []string
	azpRequired, private     bool
	createUsers, linkByEmail bool
	enabled                  bool
	caPEM                    *string
	revision                 int64
	createdAt, updatedAt     time.Time
}

func rowOf(p store.AuthIdentityProvider) providerRow {
	return providerRow{
		id: p.ID, kind: p.Kind, name: p.Name, clientID: p.ClientID, secretEnvelope: p.ClientSecretEnvelope,
		issuer: p.Issuer, discoveryURL: p.DiscoveryUrl, scopes: p.Scopes, algs: p.AllowedAlgs, azpRequired: p.AzpRequired,
		private: p.AllowPrivateNetwork, createUsers: p.CreateUsers, linkByEmail: p.LinkByEmail, enabled: p.Enabled,
		caPEM: p.CaPem, revision: p.Revision, createdAt: p.CreatedAt, updatedAt: p.UpdatedAt,
	}
}

func (s *Service) providerOf(p providerRow, identities int64) IdentityProvider {
	return IdentityProvider{
		ID: p.id, Kind: p.kind, Name: p.name, ClientID: p.clientID, HasClientSecret: len(p.secretEnvelope) > 0,
		Issuer: p.issuer, DiscoveryURL: p.discoveryURL, Scopes: slices.Clone(p.scopes), AllowedAlgs: slices.Clone(p.algs),
		AzpRequired: p.azpRequired, AllowPrivateNetwork: p.private, CreateUsers: p.createUsers, LinkByEmail: p.linkByEmail,
		Enabled: p.enabled, CAPEM: p.caPEM, RedirectURI: s.RedirectURI(p.id), IdentityCount: int(identities),
		CreatedAt: p.createdAt, UpdatedAt: p.updatedAt,
	}
}

// RedirectURI is the fixed callback of a provider (D13):
// <public URL>/api/client/auth/oauth/{idp_id}/callback.
func (s *Service) RedirectURI(idpID string) string {
	return s.publicBase() + "/api/client/auth/oauth/" + idpID + "/callback"
}

// publicBase is the public URL without a trailing slash ("" before
// SetPublicURL).
func (s *Service) publicBase() string {
	u := s.currentPublicURL()
	if u == nil {
		return ""
	}
	return strings.TrimRight(u.String(), "/")
}

// defaultScopes are the scopes of a kind when the admin names none.
func defaultScopes(kind string) []string {
	switch kind {
	case KindOIDC:
		return []string{"openid", "email", "profile"}
	case KindDiscord:
		return []string{"identify", "email"}
	case KindGitHub:
		return []string{"read:user", "user:email"}
	case KindFacebook:
		return []string{"public_profile"}
	case KindX:
		return []string{"users.read", "tweet.read"}
	case KindBitbucket:
		return []string{"account", "email"}
	default:
		return []string{}
	}
}

func validKind(k string) bool {
	return k == KindOIDC || k == KindSteam || oauthKind(k)
}

// oauthKind reports whether k is an OAuth 2.0 adapter with fixed endpoints
// (oauthAdapter).
func oauthKind(k string) bool {
	switch k {
	case KindDiscord, KindGitHub, KindFacebook, KindX, KindBitbucket:
		return true
	}
	return false
}

// withoutEmail reports whether k never gives Halvo a verified email, so it can
// neither link by email nor create users (D14, D104).
func withoutEmail(k string) bool {
	return k == KindSteam || k == KindFacebook || k == KindX
}

// httpsURL checks an issuer or discovery URL: https, a host, no user info
// or fragment, at most 512 bytes; an issuer also has no query (D43).
func httpsURL(raw string, issuer bool) bool {
	if raw == "" || len(raw) > 512 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	return !issuer || (u.RawQuery == "" && !u.ForceQuery)
}

// apply merges in into p (a copy) and validates the result; field names
// of a failure are JSON pointers of the body.
func (in ProviderInput) apply(p providerRow, master secret.Secret, creating bool) (providerRow, []string, error) {
	var fields []problem.FieldError
	bad := func(name string) { fields = append(fields, problem.Field("/"+name, apierrors.ValidationFailed)) }
	var changed []string
	mark := func(name string, differs bool) {
		if differs {
			changed = append(changed, name)
		}
	}
	if in.Name.Set {
		n := in.Name.V
		if utf8.RuneCountInString(n) < 1 || utf8.RuneCountInString(n) > providerNameMax || !utf8.ValidString(n) || strings.ContainsRune(n, 0) {
			bad("name")
		}
		mark("name", n != p.name)
		p.name = n
	}
	fixed := p.kind != KindOIDC
	if in.ClientID.Set {
		if len(in.ClientID.V) > 256 || !printableASCII(in.ClientID.V, true) || p.kind == KindSteam {
			bad("client_id")
		}
		mark("client_id", in.ClientID.V != p.clientID)
		p.clientID = in.ClientID.V
	}
	if in.ClientSecret.Set {
		v := in.ClientSecret.V
		if v.Len() < 1 || v.Len() > 1024 || !printableASCII(v.Reveal(), true) || p.kind == KindSteam {
			bad("client_secret")
		} else {
			env, err := keys.Seal(master, providerSecretIdentity(p.id), v)
			if err != nil {
				return p, nil, fmt.Errorf("auth: seal client secret: %w", err)
			}
			p.secretEnvelope = env
		}
		mark("client_secret", true)
	}
	if in.Issuer.Set {
		if fixed || !httpsURL(in.Issuer.V, true) {
			bad("issuer")
		}
		mark("issuer", p.issuer == nil || *p.issuer != in.Issuer.V)
		v := in.Issuer.V
		p.issuer = &v
	}
	if in.DiscoveryURL.Set {
		if fixed || !httpsURL(in.DiscoveryURL.V, false) {
			bad("discovery_url")
		}
		mark("discovery_url", p.discoveryURL == nil || *p.discoveryURL != in.DiscoveryURL.V)
		v := in.DiscoveryURL.V
		p.discoveryURL = &v
	}
	if in.Scopes.Set {
		sc := in.Scopes.V
		if len(sc) > 16 || p.kind == KindSteam {
			bad("scopes")
		}
		for _, x := range sc {
			if x == "" || len(x) > 64 || strings.ContainsAny(x, " \"\\") || !printableASCII(x, false) {
				bad("scopes")
				break
			}
		}
		if p.kind == KindOIDC && !slices.Contains(sc, "openid") {
			bad("scopes")
		}
		mark("scopes", !slices.Equal(sc, p.scopes))
		p.scopes = slices.Clone(sc)
	}
	if in.AllowedAlgs.Set {
		a := in.AllowedAlgs.V
		if len(a) < 1 || len(a) > 4 {
			bad("allowed_algs")
		}
		seen := map[string]bool{}
		for _, x := range a {
			if !slices.Contains(knownAlgs, x) || seen[x] {
				bad("allowed_algs")
				break
			}
			seen[x] = true
		}
		mark("allowed_algs", !sameSet(a, p.algs))
		p.algs = slices.Clone(a)
	}
	setBool := func(o Opt[bool], name string, dst *bool) {
		if o.Set {
			mark(name, o.V != *dst)
			*dst = o.V
		}
	}
	setBool(in.AzpRequired, "azp_required", &p.azpRequired)
	setBool(in.AllowPrivateNetwork, "allow_private_network", &p.private)
	setBool(in.CreateUsers, "create_users", &p.createUsers)
	setBool(in.LinkByEmail, "link_by_email", &p.linkByEmail)
	setBool(in.Enabled, "enabled", &p.enabled)
	if withoutEmail(p.kind) {
		if in.CreateUsers.V {
			bad("create_users")
		}
		if in.LinkByEmail.V {
			bad("link_by_email")
		}
	}
	if oauthKind(p.kind) {
		// D99: public endpoints with the system's roots and no ID token.
		if in.AllowedAlgs.Set {
			bad("allowed_algs")
		}
		if in.AzpRequired.Set {
			bad("azp_required")
		}
		if in.AllowPrivateNetwork.V {
			bad("allow_private_network")
		}
		if in.CAPEM.V != nil {
			bad("ca_pem")
		}
	}
	if in.CAPEM.Set {
		v := in.CAPEM.V
		if v != nil {
			if _, err := ParseRootCAs(*v); err != nil {
				bad("ca_pem")
			}
		}
		mark("ca_pem", !equalOpt(v, p.caPEM))
		if v != nil {
			c := *v
			v = &c
		}
		p.caPEM = v
	}
	if fixed && (p.issuer != nil || p.discoveryURL != nil) {
		bad("issuer")
	}
	if p.enabled {
		// An enabled provider is complete (D13).
		switch {
		case p.kind == KindOIDC:
			if p.issuer == nil {
				bad("issuer")
			}
			if p.clientID == "" {
				bad("client_id")
			}
		case oauthKind(p.kind):
			if p.clientID == "" {
				bad("client_id")
			}
			if len(p.secretEnvelope) == 0 {
				bad("client_secret")
			}
		}
	}
	if len(fields) > 0 {
		return p, nil, problem.Validation(dedupeFields(fields)...)
	}
	if creating {
		changed = nil
	}
	sort.Strings(changed)
	return p, changed, nil
}

func dedupeFields(f []problem.FieldError) []problem.FieldError {
	out := f[:0]
	seen := map[problem.FieldError]bool{}
	for _, x := range f {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

func printableASCII(s string, allowSpace bool) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c > 0x7e || (!allowSpace && c == ' ') {
			return false
		}
	}
	return true
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

func equalOpt(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func providerSecretIdentity(idpID string) string { return "auth.idp/" + idpID + "/client_secret" }

// widens reports whether the change from old to p widens trust (D43, D89,
// the updateIdentityProvider contract): link_by_email or create_users to
// true, enabled to true while either is set, an added algorithm,
// azp_required to false, issuer, discovery URL or client changes,
// allow_private_network to true, and any ca_pem change.
func widens(old, p providerRow, changed []string) bool {
	switch {
	case p.linkByEmail && !old.linkByEmail, p.createUsers && !old.createUsers:
		return true
	case p.enabled && !old.enabled && (p.createUsers || p.linkByEmail):
		return true
	case old.azpRequired && !p.azpRequired, p.private && !old.private:
		return true
	}
	for _, a := range p.algs {
		if !slices.Contains(old.algs, a) {
			return true
		}
	}
	for _, f := range changed {
		switch f {
		case "issuer", "discovery_url", "client_id", "client_secret", "ca_pem":
			return true
		}
	}
	return false
}

// requireRootSudo re-validates, in tx, that sess is a human root admin's
// session in sudo mode (D49): the user row (FOR SHARE) is still root, the
// session still exists with the user's auth_version and its sudo ticket is
// valid. Without a session (an API key) it is ErrRootSessionRequired.
func (s *Service) requireRootSudo(ctx context.Context, tx pgx.Tx, sess Session, ok bool) error {
	if !ok || sess.ID == 0 {
		return ErrRootSessionRequired
	}
	locked, err := store.New(tx).LockUserForShare(ctx, sess.User.ID)
	if db.IsNoRows(err) {
		return ErrUnauthorized
	}
	if err != nil {
		return err
	}
	if !locked.RootAdmin {
		return ErrRootSessionRequired
	}
	return s.requireSudo(ctx, tx, sess, locked.AuthVersion, s.clock.Now())
}

// adminActor is the actor of an admin event of sess (a session) or of
// the system when no session acted.
func adminActor(sess Session, ok bool) activity.Actor {
	if !ok {
		return activity.Actor{Kind: activity.SystemActor}
	}
	return activity.Actor{Kind: activity.UserActor, ID: sess.User.ID, IsAdmin: true}
}

func (s *Service) recordProvider(ctx context.Context, tx pgx.Tx, name activity.Name, idpID string, actor activity.Actor, c Client, p interface {
	Build() (map[string]any, error)
},
) error {
	props := noProps()
	if p != nil {
		var err error
		if props, err = p.Build(); err != nil {
			return err
		}
	}
	ev := activity.Event{
		Name: name, Actor: actor, Subjects: []activity.Subject{{Type: "identity_provider", ID: idpID}},
		Properties: props,
	}
	if actor.Kind == activity.UserActor {
		ev.IP, ev.UserAgent = c.IP, eventUserAgent(c.UserAgent)
	}
	return s.record(ctx, tx, ev)
}

// ListIdentityProviders returns one keyset page of providers (admin
// API): after is the last ID of the previous page; next is the cursor of
// the following page ("" at the end).
func (s *Service) ListIdentityProviders(ctx context.Context, after string, limit int) ([]IdentityProvider, string, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	rows, err := store.New(s.pool).ListIdentityProviders(ctx, store.ListIdentityProvidersParams{After: after, RowLimit: int32(limit + 1)})
	if err != nil {
		return nil, "", fmt.Errorf("auth: list identity providers: %w", err)
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = rows[limit-1].ID
	}
	out := make([]IdentityProvider, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.providerOf(rowOf(store.AuthIdentityProvider{
			ID: r.ID, Kind: r.Kind, Name: r.Name, ClientID: r.ClientID, ClientSecretEnvelope: r.ClientSecretEnvelope,
			Issuer: r.Issuer, DiscoveryUrl: r.DiscoveryUrl, Scopes: r.Scopes, AllowedAlgs: r.AllowedAlgs,
			AzpRequired: r.AzpRequired, AllowPrivateNetwork: r.AllowPrivateNetwork, CreateUsers: r.CreateUsers,
			LinkByEmail: r.LinkByEmail, Enabled: r.Enabled, CaPem: r.CaPem, Revision: r.Revision,
			CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		}), r.IdentityCount))
	}
	return out, next, nil
}

// GetIdentityProvider returns one provider (admin API).
func (s *Service) GetIdentityProvider(ctx context.Context, idpID string) (IdentityProvider, error) {
	r, err := store.New(s.pool).GetIdentityProvider(ctx, idpID)
	if db.IsNoRows(err) {
		return IdentityProvider{}, ErrProviderNotFound
	}
	if err != nil {
		return IdentityProvider{}, fmt.Errorf("auth: identity provider: %w", err)
	}
	return s.providerOf(rowOf(store.AuthIdentityProvider{
		ID: r.ID, Kind: r.Kind, Name: r.Name, ClientID: r.ClientID, ClientSecretEnvelope: r.ClientSecretEnvelope,
		Issuer: r.Issuer, DiscoveryUrl: r.DiscoveryUrl, Scopes: r.Scopes, AllowedAlgs: r.AllowedAlgs,
		AzpRequired: r.AzpRequired, AllowPrivateNetwork: r.AllowPrivateNetwork, CreateUsers: r.CreateUsers,
		LinkByEmail: r.LinkByEmail, Enabled: r.Enabled, CaPem: r.CaPem, Revision: r.Revision,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}), r.IdentityCount), nil
}

// CreateIdentityProvider creates a provider (POST
// /api/application/identity-providers): every creation is auth trust
// (D89), so sess must be a human root admin's session in sudo mode (ok
// false: no session, ErrRootSessionRequired). At most ProviderLimit
// providers. Records admin:identity-provider.create.
func (s *Service) CreateIdentityProvider(ctx context.Context, sess Session, ok bool, in ProviderInput, c Client) (IdentityProvider, error) {
	if !validKind(in.Kind) {
		return IdentityProvider{}, problem.Validation(problem.Field("/kind", apierrors.ValidationFailed))
	}
	k, err := s.mfaKeys()
	if err != nil {
		return IdentityProvider{}, err
	}
	now := s.clock.Now()
	base := providerRow{
		id: ids.New(ids.IdentityProvider), kind: in.Kind, scopes: defaultScopes(in.Kind), algs: slices.Clone(defaultAlgs),
		createdAt: now, updatedAt: now, revision: 1,
	}
	if !in.Name.Set {
		return IdentityProvider{}, problem.Validation(problem.Field("/name", apierrors.ValidationFailed))
	}
	p, _, err := in.apply(base, k.master, true)
	if err != nil {
		return IdentityProvider{}, err
	}
	if p.kind == KindOIDC && p.issuer != nil && p.discoveryURL == nil {
		d := strings.TrimRight(*p.issuer, "/") + "/.well-known/openid-configuration"
		p.discoveryURL = &d
	}
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := s.requireRootSudo(ctx, tx, sess, ok); err != nil {
			return err
		}
		q := store.New(tx)
		// One instance-wide lock serializes creations, so the limit holds.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", providerLimitLock); err != nil {
			return err
		}
		n, err := q.CountIdentityProviders(ctx)
		if err != nil {
			return err
		}
		if n >= ProviderLimit {
			return ErrProviderLimit
		}
		if err := q.InsertIdentityProvider(ctx, store.InsertIdentityProviderParams{
			ID: p.id, Kind: p.kind, Name: p.name, ClientID: p.clientID, ClientSecretEnvelope: p.secretEnvelope,
			Issuer: p.issuer, DiscoveryUrl: p.discoveryURL, Scopes: p.scopes, AllowedAlgs: p.algs,
			AzpRequired: p.azpRequired, AllowPrivateNetwork: p.private, CreateUsers: p.createUsers,
			LinkByEmail: p.linkByEmail, Enabled: p.enabled, CaPem: p.caPEM, CreatedAt: now,
		}); err != nil {
			return err
		}
		return s.recordProvider(ctx, tx, activity.AdminIdentityProviderCreate, p.id, adminActor(sess, ok), c,
			activity.AdminIdentityProviderCreateProperties{Kind: p.kind})
	})
	if err != nil {
		return IdentityProvider{}, mfaErr(err)
	}
	return s.providerOf(p, 0), nil
}

// providerLimitLock is the advisory lock of provider creation ("halvoidp").
const providerLimitLock int64 = 0x68616c766f696470

// UpdateIdentityProvider changes a provider (PATCH
// /api/application/identity-providers/{idp_id}; the caller checked
// admin.settings.manage): a trust-widening change (widens) needs a human
// root admin's session in sudo mode (ErrRootSessionRequired,
// ErrSudoRequired; ok false is an API key); the issuer and discovery URL
// of a provider with linked identities stay (ErrProviderInUse), as does the
// client ID of a Facebook one (ErrProviderAppInUse). Records
// admin:identity-provider.update with the changed members; a change that
// changes nothing records nothing.
func (s *Service) UpdateIdentityProvider(ctx context.Context, sess Session, ok bool, idpID string, in ProviderInput, c Client) (IdentityProvider, error) {
	k, err := s.mfaKeys()
	if err != nil {
		return IdentityProvider{}, err
	}
	in.Kind = ""
	disabling := in.Enabled.Set && !in.Enabled.V
	var out IdentityProvider
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		// Every user row this update may need is locked before the provider
		// row (the single lock order at keepUsableRoot; review R5): the
		// acting user, whose root flag a trust-widening change re-checks
		// (requireRootSudo), and for a disable the provider's users, as one
		// ascending set after the login-method lock (review R1, R2).
		// Whether the change widens trust is decided only under the
		// provider lock, on the row read there.
		actor := ""
		if ok {
			actor = sess.User.ID
		}
		switch {
		case disabling:
			if err := lockLoginMethods(ctx, tx); err != nil {
				return err
			}
			if _, err := q.LockProviderUsers(ctx, store.LockProviderUsersParams{IdpID: idpID, Actor: actor}); err != nil {
				return err
			}
		case actor != "":
			if _, err := q.LockUserForShare(ctx, actor); err != nil && !db.IsNoRows(err) {
				return err
			}
		}
		s.Hooks.Run(ctx, HookProviderUsersLocked)
		cur, err := q.LockIdentityProviderForUpdate(ctx, idpID)
		if db.IsNoRows(err) {
			return ErrProviderNotFound
		}
		if err != nil {
			return err
		}
		old := rowOf(cur)
		p, changed, err := in.apply(old, k.master, false)
		if err != nil {
			return err
		}
		n, err := q.CountProviderIdentities(ctx, idpID)
		if err != nil {
			return err
		}
		if n > 0 && (slices.Contains(changed, "issuer") || slices.Contains(changed, "discovery_url")) {
			return ErrProviderInUse
		}
		if n > 0 && p.kind == KindFacebook && slices.Contains(changed, "client_id") {
			return ErrProviderAppInUse
		}
		if widens(old, p, changed) {
			if err := s.requireRootSudo(ctx, tx, sess, ok); err != nil {
				return err
			}
		}
		if p.kind == KindOIDC && p.issuer != nil && p.discoveryURL == nil {
			d := strings.TrimRight(*p.issuer, "/") + "/.well-known/openid-configuration"
			p.discoveryURL = &d
		}
		if len(changed) == 0 {
			out = s.providerOf(old, n)
			return nil
		}
		now := s.clock.Now()
		write := func() error {
			return q.UpdateIdentityProvider(ctx, store.UpdateIdentityProviderParams{
				ID: idpID, Name: p.name, ClientID: p.clientID, ClientSecretEnvelope: p.secretEnvelope, Issuer: p.issuer,
				DiscoveryUrl: p.discoveryURL, Scopes: p.scopes, AllowedAlgs: p.algs, AzpRequired: p.azpRequired,
				AllowPrivateNetwork: p.private, CreateUsers: p.createUsers, LinkByEmail: p.linkByEmail, Enabled: p.enabled,
				CaPem: p.caPEM, UpdatedAt: now,
			})
		}
		if disabling && old.enabled {
			s.Hooks.Run(ctx, HookLoginMethodsChecked)
			err = s.RootGuard().keepUsableRoot(ctx, tx, ErrProviderLastRoot, write)
		} else {
			err = write()
		}
		if err != nil {
			return err
		}
		p.revision++
		p.updatedAt = now
		out = s.providerOf(p, n)
		return s.recordProvider(ctx, tx, activity.AdminIdentityProviderUpdate, idpID, adminActor(sess, ok), c,
			activity.AdminIdentityProviderUpdateProperties{Changed: changed})
	})
	if err != nil {
		return IdentityProvider{}, mfaErr(err)
	}
	return out, nil
}

// DeleteIdentityProvider deletes a provider and its identities (DELETE
// /api/application/identity-providers/{idp_id}; the caller checked
// admin.settings.manage): refused while it is some user's last login
// method (ErrProviderLastLogin, D14). Records
// admin:identity-provider.delete.
func (s *Service) DeleteIdentityProvider(ctx context.Context, sess Session, ok bool, idpID string, c Client) error {
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		// Review R1, R2 (D70): the shared login-method lock, then the
		// provider's users in ascending ID, then the provider row; the
		// remaining methods are read only under these locks.
		if err := lockLoginMethods(ctx, tx); err != nil {
			return err
		}
		if _, err := q.LockProviderUsers(ctx, store.LockProviderUsersParams{IdpID: idpID}); err != nil {
			return err
		}
		if _, err := q.LockIdentityProviderForUpdate(ctx, idpID); db.IsNoRows(err) {
			return ErrProviderNotFound
		} else if err != nil {
			return err
		}
		n, err := q.ProviderLastLoginUsers(ctx, idpID)
		if err != nil {
			return err
		}
		if n > 0 {
			return ErrProviderLastLogin
		}
		s.Hooks.Run(ctx, HookLoginMethodsChecked)
		if err := s.RootGuard().keepUsableRoot(ctx, tx, ErrProviderLastLogin, func() error {
			_, err := q.DeleteIdentityProvider(ctx, idpID)
			return err
		}); err != nil {
			return err
		}
		return s.recordProvider(ctx, tx, activity.AdminIdentityProviderDelete, idpID, adminActor(sess, ok), c, nil)
	})
	return mfaErr(err)
}

// LoginProvider is an enabled provider of the login page.
type LoginProvider struct {
	ID, Kind, Name string
}

// LoginProviders lists the enabled providers (GET
// /api/client/auth/oauth/providers): ID, kind and name only.
func (s *Service) LoginProviders(ctx context.Context) ([]LoginProvider, error) {
	rows, err := store.New(s.pool).ListEnabledIdentityProviders(ctx)
	if err != nil {
		return nil, fmt.Errorf("auth: login providers: %w", err)
	}
	out := make([]LoginProvider, 0, len(rows))
	for _, r := range rows {
		out = append(out, LoginProvider{ID: r.ID, Kind: r.Kind, Name: r.Name})
	}
	return out, nil
}

// loadProvider reads the stored configuration of an enabled provider; a
// missing or disabled one is ErrProviderNotFound.
func (s *Service) loadProvider(ctx context.Context, dbtx db.DBTX, idpID string) (providerRow, error) {
	r, err := store.New(dbtx).GetIdentityProvider(ctx, idpID)
	if db.IsNoRows(err) {
		return providerRow{}, ErrProviderNotFound
	}
	if err != nil {
		return providerRow{}, fmt.Errorf("auth: identity provider: %w", err)
	}
	p := rowOf(store.AuthIdentityProvider{
		ID: r.ID, Kind: r.Kind, Name: r.Name, ClientID: r.ClientID, ClientSecretEnvelope: r.ClientSecretEnvelope,
		Issuer: r.Issuer, DiscoveryUrl: r.DiscoveryUrl, Scopes: r.Scopes, AllowedAlgs: r.AllowedAlgs,
		AzpRequired: r.AzpRequired, AllowPrivateNetwork: r.AllowPrivateNetwork, CreateUsers: r.CreateUsers,
		LinkByEmail: r.LinkByEmail, Enabled: r.Enabled, CaPem: r.CaPem, Revision: r.Revision,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	})
	if !p.enabled {
		return providerRow{}, ErrProviderNotFound
	}
	return p, nil
}

// clientSecret opens the provider's client secret (zero without one).
func (s *Service) clientSecret(p providerRow) (secret.Secret, error) {
	if len(p.secretEnvelope) == 0 {
		return secret.Secret{}, nil
	}
	k, err := s.mfaKeys()
	if err != nil {
		return secret.Secret{}, err
	}
	v, err := keys.Open(k.master, providerSecretIdentity(p.id), p.secretEnvelope)
	if err != nil {
		return secret.Secret{}, errors.New("auth: client secret unreadable")
	}
	return v, nil
}
