package webhooks_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/webhooks"
	"github.com/halvo/halvo/internal/shared/secret"
)

// AC-11, D22, T-B12: endpoint rules. http only with the private-network
// permission (global webhooks with the setting); literal private and
// loopback addresses only then; reserved literals, userinfo and fragments
// never. Reads mask path, query and userinfo (D42).
// AC: SPEC-0008 AC-11
func TestParseEndpoint(t *testing.T) {
	userinfo := strings.Join([]string{"user", "pw"}, ":")
	cases := []struct {
		raw             string
		allowHTTP, priv bool
		ok              bool
		origin, display string
	}{
		{raw: "https://hooks.example.com/a/b?token=s3cr3t", ok: true, origin: "https://hooks.example.com", display: "https://hooks.example.com/…"},
		{raw: "https://HOOKS.example.com:443/", ok: true, origin: "https://hooks.example.com", display: "https://hooks.example.com"},
		{raw: "https://hooks.example.com:8443", ok: true, origin: "https://hooks.example.com:8443", display: "https://hooks.example.com:8443"},
		{raw: "https://[2606:4700::1]:8443/x", ok: true, origin: "https://[2606:4700::1]:8443", display: "https://[2606:4700::1]:8443/…"},
		// F10: special-purpose literals safehttp never dials are refused at save.
		{raw: "https://[2001:db8::1]:8443/x", priv: true},
		{raw: "https://192.0.2.10/x", priv: true},
		{raw: "https://100.64.0.1/x", priv: true},
		{raw: "https://198.18.0.1/x", priv: true},
		{raw: "https://[64:ff9b::7f00:1]/x", priv: true},
		{raw: "https://100.100.100.200/x", priv: true},
		{raw: "http://hooks.example.com/x"},
		{raw: "http://127.0.0.1:9000/x", allowHTTP: true, priv: true, ok: true, origin: "http://127.0.0.1:9000", display: "http://127.0.0.1:9000/…"},
		{raw: "https://127.0.0.1/x"},
		{raw: "https://10.1.2.3/x"},
		{raw: "https://10.1.2.3/x", priv: true, ok: true, origin: "https://10.1.2.3", display: "https://10.1.2.3/…"},
		{raw: "https://169.254.169.254/latest", priv: true},
		{raw: "https://[fe80::1]/x", priv: true},
		{raw: "https://0.0.0.0/x", priv: true},
		{raw: "https://[::ffff:127.0.0.1]/x", priv: true},
		{raw: "https://" + userinfo + "@hooks.example.com/x"},
		{raw: "https://hooks.example.com/x#frag"},
		{raw: "ftp://hooks.example.com/x"},
		{raw: "hooks.example.com/x"},
		{raw: "https://hooks.exämple.com/x"},
		{raw: "https://hooks.example.com/" + strings.Repeat("a", 2048)},
		{raw: "https://hooks.example.com:0/x"},
		{raw: "https://hooks.example.com/a b"},
	}
	for _, c := range cases {
		ep, err := webhooks.ParseEndpoint(c.raw, c.allowHTTP, c.priv)
		if !c.ok {
			if problem.CodeOf(err) != apierrors.WebhookEndpointRefused {
				t.Errorf("%q: %v, want webhook_endpoint_refused", c.raw, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", c.raw, err)
			continue
		}
		if ep.Origin() != c.origin || ep.Display() != c.display {
			t.Errorf("%q: origin %q display %q", c.raw, ep.Origin(), ep.Display())
		}
		if strings.Contains(ep.Display(), "s3cr3t") || strings.Contains(ep.Origin(), "s3cr3t") {
			t.Errorf("%q: token in the read form", c.raw)
		}
	}
}

// AC-22, D46 (9): Discord endpoints preselect the discord type.
// AC: SPEC-0008 AC-22
func TestSuggestType(t *testing.T) {
	for raw, want := range map[string]string{
		"https://discord.com/api/webhooks/1/abc":         webhooks.TypeDiscord,
		"https://DISCORDAPP.com/api/webhooks/1/abc":      webhooks.TypeDiscord,
		"https://discord.com:443/api/webhooks/1/abc":     webhooks.TypeDiscord,
		"https://discord.com/channels/1":                 webhooks.TypeRegular,
		"http://discord.com/api/webhooks/1/abc":          webhooks.TypeRegular,
		"https://discord.com.evil.example/api/webhooks/": webhooks.TypeRegular,
		"https://example.com/api/webhooks/1":             webhooks.TypeRegular,
		"https://discord.com:8443/api/webhooks/1/abc":    webhooks.TypeRegular,
	} {
		if got := webhooks.SuggestType(raw); got != want {
			t.Errorf("%s: %s, want %s", raw, got, want)
		}
	}
}

// AC-11, AC-22, D25, D46 (8): the protected-header table is compared
// case-insensitively; Authorization only on global webhooks.
// AC: SPEC-0008 AC-11
// AC: SPEC-0008 AC-22
func TestProtectedHeaders(t *testing.T) {
	for _, name := range []string{"Host", "host", "CONTENT-LENGTH", "Content-Type", "transfer-Encoding", "Connection", "UPGRADE", "te", "Trailer",
		"Cookie", "Proxy-Authorization", "proxy-connection", "X-Halvo-Signature", "x-halvo-anything", "X-HALVO-EVENT"} {
		if !webhooks.ProtectedHeader(name, webhooks.ScopeGlobal) || !webhooks.ProtectedHeader(name, webhooks.ScopeServer) {
			t.Errorf("%s is not protected", name)
		}
	}
	for _, name := range []string{"Authorization", "authorization", "AUTHORIZATION"} {
		if webhooks.ProtectedHeader(name, webhooks.ScopeGlobal) || !webhooks.ProtectedHeader(name, webhooks.ScopeServer) {
			t.Errorf("%s: global allowed, server refused expected", name)
		}
	}
	for _, name := range []string{"X-Api-Key", "X-Custom-Token", "User-Agent", "X-Halvo"} {
		if webhooks.ProtectedHeader(name, webhooks.ScopeServer) {
			t.Errorf("%s is protected", name)
		}
	}
	for _, name := range []string{"", "X_Under", "X Space", "Ünicode", strings.Repeat("a", 65)} {
		if webhooks.ValidHeaderName(name) {
			t.Errorf("name %q accepted", name)
		}
	}
	if !webhooks.ValidHeaderName(strings.Repeat("a", 64)) {
		t.Error("64-byte name refused")
	}
	for _, v := range []string{"a\r\nInjected: 1", "a\nb", "a\x00", "a\x7f", strings.Repeat("a", 1025), "\xff"} {
		if webhooks.ValidHeaderValue(v) {
			t.Errorf("value %q accepted", v)
		}
	}
	if !webhooks.ValidHeaderValue("tab\tok " + strings.Repeat("a", 1000)) {
		t.Error("valid value refused")
	}
}

// AC-11, AC-22, D25, D59: v1=<hex HMAC-SHA256(raw secret, ts + "." + body)>; kid=<version>.
// AC: SPEC-0008 AC-11
// AC: SPEC-0008 AC-22
func TestSign(t *testing.T) {
	key := secret.FromBytes([]byte(strings.Repeat("k", 32)))
	body := []byte(`{"event":"server:backup.complete"}`)
	got := webhooks.Sign(key, 3, "1764000000", body)
	mac := hmac.New(sha256.New, key.RevealBytes())
	mac.Write([]byte("1764000000." + string(body)))
	if want := "v1=" + hex.EncodeToString(mac.Sum(nil)) + "; kid=3"; got != want {
		t.Fatalf("%s, want %s", got, want)
	}
	if !regexp.MustCompile(`^v1=[0-9a-f]{64}; kid=[1-9][0-9]{0,9}$`).MatchString(got) {
		t.Fatalf("%s does not match the contract pattern", got)
	}
	if webhooks.DisplaySecret(key) != "a2tra2tra2tra2tra2tra2tra2tra2tra2tra2tra2s" || len(webhooks.DisplaySecret(key)) != 43 {
		t.Fatalf("display %q", webhooks.DisplaySecret(key))
	}
}

// D23: Retry-After is honored up to one hour.
func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{
		"": time.Minute, "30": 30 * time.Second, "0": time.Second, "3600": time.Hour, "garbage": time.Minute,
		now.Add(10 * time.Minute).UTC().Format(http.TimeFormat): 10 * time.Minute,
	} {
		got, ok := webhooks.RetryAfter(v, now)
		if !ok || got != want {
			t.Errorf("%q: %s %v, want %s", v, got, ok, want)
		}
	}
	for _, v := range []string{"3601", "-1", now.Add(2 * time.Hour).UTC().Format(http.TimeFormat)} {
		if _, ok := webhooks.RetryAfter(v, now); ok {
			t.Errorf("%q honored", v)
		}
	}
}

func isTemplateErr(err error) bool { return errors.Is(err, webhooks.ErrTemplate) }
