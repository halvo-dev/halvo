package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"slices"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Keys in the format of another panel (SPEC-0016 D5 to D7; TASK-0614;
// T-A06, S-01, S-13).
//
//	ptlc_<11><32>   Pterodactyl, account key
//	ptla_<11><32>   Pterodactyl, application key
//	pacc_<11><32>   Pelican, account key
//	papp_<11><32>   Pelican, application key
//
// The characters come from crypto/rand and [A-Za-z0-9]. The first 16
// characters are the identifier: public, unique, and what a request is
// looked up by. The other 32 (190 bits) are the secret. There is no
// checksum: clients of these panels expect the format as it is. Like every
// other key it is a row of auth.api_keys with only its SHA-256, and every
// rule of apikeys.go applies.
//
// The two worlds never meet: ParseKey knows no format but the native one,
// ParseCompatKey none but these, and each lookup reads only its own rows.

// KeyFormat is the format of an API key.
type KeyFormat string

// The key formats (ApiKey.format).
const (
	FormatHalvo       KeyFormat = "halvo"
	FormatPterodactyl KeyFormat = "pterodactyl"
	FormatPelican     KeyFormat = "pelican"
)

const (
	// KeyIdentifierChars is the length of the identifier of a key in every
	// format: its first characters.
	KeyIdentifierChars = 16
	compatPrefixChars  = 5
	compatSecretChars  = 32
	// CompatKeyLen is the length of every well-formed key of another panel.
	CompatKeyLen   = KeyIdentifierChars + compatSecretChars
	compatAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
)

// compatKeyPrefixes are the prefixes by format and kind.
var compatKeyPrefixes = []struct {
	prefix string
	format KeyFormat
	kind   KeyKind
}{
	{"ptlc_", FormatPterodactyl, KeyAccount},
	{"ptla_", FormatPterodactyl, KeyApplication},
	{"pacc_", FormatPelican, KeyAccount},
	{"papp_", FormatPelican, KeyApplication},
}

// newCompatKey draws a key of kind in the format of another panel: the key
// (shown once) and its parsed form.
func newCompatKey(kind KeyKind, format KeyFormat) (secret.Secret, ParsedKey) {
	for _, p := range compatKeyPrefixes {
		if p.format == format && p.kind == kind {
			key := secret.New(p.prefix + randomAlphanumeric(CompatKeyLen-compatPrefixChars))
			parsed, _ := ParseCompatKey(key)
			return key, parsed
		}
	}
	panic("auth: unknown key kind or format")
}

// randomAlphanumeric draws n characters of compatAlphabet, each equally
// likely: a byte beyond the largest multiple of 62 is drawn again.
func randomAlphanumeric(n int) string {
	const limit = 256 - 256%len(compatAlphabet)
	out := make([]byte, 0, n)
	var buf [64]byte
	for len(out) < n {
		_, _ = rand.Read(buf[:]) // crypto/rand.Read never returns an error
		for _, b := range buf {
			if int(b) < limit && len(out) < n {
				out = append(out, compatAlphabet[int(b)%len(compatAlphabet)])
			}
		}
	}
	return string(out)
}

// ParseCompatKey checks the format of a presented key of another panel
// (constant bounded work, like ParseKey) and returns its parsed form. Every
// refusal is the same false.
func ParseCompatKey(presented secret.Secret) (ParsedKey, bool) {
	if presented.Len() != CompatKeyLen {
		return ParsedKey{}, false
	}
	raw := presented.Reveal()
	for _, p := range compatKeyPrefixes {
		if !strings.HasPrefix(raw, p.prefix) {
			continue
		}
		random := raw[compatPrefixChars:]
		for i := range len(random) {
			if strings.IndexByte(compatAlphabet, random[i]) < 0 {
				return ParsedKey{}, false
			}
		}
		return ParsedKey{
			Kind: p.kind, Format: p.format, Identifier: raw[:KeyIdentifierChars],
			Prefix: random[:KeyPrefixChars], Hash: sha256.Sum256([]byte(raw)),
		}, true
	}
	return ParsedKey{}, false
}

// AuthenticateCompatKey is AuthenticateKey for a key of another panel: the
// lookup by the identifier and the constant-time comparison of the SHA-256,
// then the same checks in the same order. A native key is ErrKeyInvalid
// here. The compatibility API calls it (TASK-0527); no native route does.
//
// It leaves to the caller (SPEC-0016):
//   - to refuse every key while compat.enabled is false (D37);
//   - to limit the failed attempts of an address (D9, S-09);
//   - Class, the one of the route: it alone keeps account and application
//     keys apart (D6). An empty one is refused, but ClassPublic admits both
//     kinds, so no route of the compatibility API may have it;
//   - CreatorAllowed: with nil the application key of a creator who lost
//     admin.api_keys.manage is admitted. The grant model then gives it
//     nothing, but only for a subject of authz.NewKeySubject;
//   - to build the subject of the request with authz.NewKeySubject, never as
//     that of the user, whose grants the scopes of the key would not narrow;
//   - to answer ErrMfaRequired as D11 says.
//
// Every refused secret takes the same steps, one lookup and one comparison,
// also a malformed one: neither the format nor the existence of an
// identifier shows in the time of the answer.
func (s *Service) AuthenticateCompatKey(ctx context.Context, in KeyRequest) (APIKey, error) {
	parsed, wellFormed := ParseCompatKey(in.Presented)
	row, err := store.New(s.pool).CompatApiKeyByIdentifier(ctx, parsed.Identifier)
	found := err == nil
	if err != nil && !db.IsNoRows(err) {
		return APIKey{}, fmt.Errorf("auth: compat api key: %w", err)
	}
	stored := dummyKeyHash
	if found {
		stored = row.KeySha256
	}
	if subtle.ConstantTimeCompare(parsed.Hash[:], stored) != 1 || !found || !wellFormed ||
		KeyKind(row.Kind) != parsed.Kind || KeyFormat(row.Format) != parsed.Format {
		return APIKey{}, ErrKeyInvalid
	}
	return s.admitKey(ctx, store.ApiKeyByPrefixRow(row), in)
}

// AdmitCompatKey is AuthenticateCompatKey for a client that presents, instead
// of the key, a ticket that was issued to it (SPEC-0016 D29): the caller found
// the ticket, which names the key and its user, and used it up. The key goes
// through the same checks as with a request of its own, in the state of now:
// the allowed addresses with in.Client, the expiry, the password, the
// suspension, the limit of requests, the class and the second factor. A key
// that is deleted, that has another user or that is a native one is
// ErrKeyInvalid. in.Presented is not read.
func (s *Service) AdmitCompatKey(ctx context.Context, keyID, userID string, in KeyRequest) (APIKey, error) {
	row, err := store.New(s.pool).CompatApiKeyByID(ctx, store.CompatApiKeyByIDParams{ID: keyID, UserID: userID})
	if db.IsNoRows(err) {
		return APIKey{}, ErrKeyInvalid
	}
	if err != nil {
		return APIKey{}, fmt.Errorf("auth: compat api key: %w", err)
	}
	return s.admitKey(ctx, store.ApiKeyByPrefixRow(row), in)
}

// checkCompatScopes checks the scopes of an application key in the format of
// another panel against the resource matrix of that panel (D7,
// contracts/openapi/compat/permissions.yaml): every scope is one that a
// resource of the panel gives, and what a resource needs besides its own
// scopes is there.
func checkCompatScopes(format KeyFormat, scopes []string) []problem.FieldError {
	given := map[string][]permissions.Permission{}
	for _, r := range compat.Resources() {
		if (format == FormatPterodactyl && len(r.Pterodactyl) == 0) || (format == FormatPelican && r.Pelican == "") {
			continue
		}
		for _, p := range slices.Concat(r.Read, r.Write) {
			given[string(p)] = append(given[string(p)], r.Needs...)
		}
	}
	var fields []problem.FieldError
	for i, scope := range scopes {
		needs, ok := given[scope]
		for _, need := range needs {
			ok = ok && slices.Contains(scopes, string(need))
		}
		if !ok {
			fields = append(fields, problem.Field(fmt.Sprintf("/scopes/%d", i), apierrors.ValidationFailed))
		}
	}
	return fields
}
