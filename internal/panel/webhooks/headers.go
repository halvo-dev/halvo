package webhooks

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Header bounds (D25).
const (
	MaxHeaders          = 16
	MaxHeaderNameBytes  = 64
	MaxHeaderValueBytes = 1024
	// MaxHeaderActions bounds the keep/replace/delete actions of one PATCH
	// (WebhookUpdate.headers maxProperties).
	MaxHeaderActions = 32
)

// protectedHeaders are refused case-insensitively (D25, D46 (8)); the
// prefixes Proxy- and X-Halvo- likewise. Authorization is refused on server
// webhooks only.
var protectedHeaders = map[string]bool{
	"host": true, "content-length": true, "content-type": true, "transfer-encoding": true,
	"connection": true, "upgrade": true, "te": true, "trailer": true, "cookie": true,
}

// ValidHeaderName reports the D25 name grammar: [A-Za-z0-9-]{1,64}.
func ValidHeaderName(name string) bool {
	if name == "" || len(name) > MaxHeaderNameBytes {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !nameChar(c) {
			return false
		}
	}
	return true
}

func nameChar(c byte) bool {
	return c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// ProtectedHeader reports whether name may not be set on a webhook of scope
// (D25, D46 (8)): the table is compared case-insensitively, Authorization
// only on global (admin) webhooks.
func ProtectedHeader(name, scope string) bool {
	n := strings.ToLower(name)
	if protectedHeaders[n] || strings.HasPrefix(n, "proxy-") || strings.HasPrefix(n, "x-halvo-") {
		return true
	}
	return n == "authorization" && scope != ScopeGlobal
}

// ValidHeaderValue reports the D25 value rule: at most 1 024 bytes of valid
// UTF-8 without CR, LF, NUL or other control characters except HTAB.
func ValidHeaderValue(v string) bool {
	if len(v) > MaxHeaderValueBytes || !utfValid(v) {
		return false
	}
	return !strings.ContainsFunc(v, func(r rune) bool { return (r < 0x20 && r != '\t') || r == 0x7f })
}

// Header is one custom header with its plaintext value (only in memory).
type Header struct {
	Name  string
	Value secret.Secret
}

// storedHeader is the jsonb form: the name and the envelope of the value
// (D42: every value is encrypted, the name is not).
type storedHeader struct {
	Name     string `json:"name"`
	HasValue bool   `json:"has_value"`
	Sealed   string `json:"sealed"`
}

func headerIdentity(webhookID, name string) string {
	return "webhooks/header/" + webhookID + "/" + strings.ToLower(name)
}

// checkHeaders validates the merged set: at most 16, valid names and
// values, no duplicate (case-insensitive) and no protected name for scope.
// A protected name is webhook_header_protected; everything else is a
// field error at pointer.
func checkHeaders(list []Header, scope, pointer string) error {
	if len(list) > MaxHeaders {
		return problem.Validation(problem.Field(pointer, apierrors.ValidationFailed))
	}
	seen := map[string]bool{}
	for _, h := range list {
		if !ValidHeaderName(h.Name) || !ValidHeaderValue(h.Value.Reveal()) {
			return problem.Validation(problem.Field(pointer, apierrors.ValidationFailed))
		}
		if ProtectedHeader(h.Name, scope) {
			return problem.New(apierrors.WebhookHeaderProtected, "The header "+h.Name+" cannot be set on this webhook.")
		}
		n := strings.ToLower(h.Name)
		if seen[n] {
			return problem.Validation(problem.Field(pointer, apierrors.ValidationFailed))
		}
		seen[n] = true
	}
	return nil
}

func sealHeaders(master secret.Secret, webhookID string, list []Header) ([]byte, error) {
	out := make([]storedHeader, 0, len(list))
	for _, h := range list {
		sealed, err := keys.Seal(master, headerIdentity(webhookID, h.Name), h.Value)
		if err != nil {
			return nil, fmt.Errorf("webhooks: seal header: %w", err)
		}
		out = append(out, storedHeader{Name: h.Name, HasValue: h.Value.Len() > 0, Sealed: base64.StdEncoding.EncodeToString(sealed)})
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return json.Marshal(out)
}

func parseStoredHeaders(raw []byte) ([]storedHeader, error) {
	var list []storedHeader
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("webhooks: stored headers: %w", err)
	}
	return list, nil
}

func openHeaders(master secret.Secret, webhookID string, raw []byte) ([]Header, error) {
	stored, err := parseStoredHeaders(raw)
	if err != nil {
		return nil, err
	}
	out := make([]Header, 0, len(stored))
	for _, h := range stored {
		sealed, err := base64.StdEncoding.DecodeString(h.Sealed)
		if err != nil {
			return nil, fmt.Errorf("webhooks: stored header envelope")
		}
		v, err := keys.Open(master, headerIdentity(webhookID, h.Name), sealed)
		if err != nil {
			return nil, fmt.Errorf("webhooks: open header: %w", err)
		}
		out = append(out, Header{Name: h.Name, Value: v})
	}
	return out, nil
}
