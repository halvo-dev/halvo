package auth_test

import (
	"crypto/sha256"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/shared/secret"
)

// FuzzApiKeyParse is SPEC-0009 AC-12 (API key, TASK-0084): ParseKey never
// panics, accepts exactly the D56 format with a matching checksum and
// returns the kind, prefix and SHA-256 of the input; any accepted input
// re-derives to itself.
// AC: SPEC-0009 AC-12
func FuzzApiKeyParse(f *testing.F) {
	for _, kind := range []auth.KeyKind{auth.KeyAccount, auth.KeyApplication} {
		k, _ := auth.NewKey(kind)
		raw := k.Reveal()
		f.Add(raw)
		f.Add(raw[:47])
		f.Add(raw + "a")
		f.Add(strings.ToUpper(raw))
		f.Add(raw[:40] + "_" + strings.Repeat("a", 7))
	}
	f.Add("")
	f.Add("halvo_k_")
	f.Add(strings.Repeat("\xff", 48))
	for _, c := range compatCases {
		k, _ := auth.NewCompatKey(c.kind, c.format)
		f.Add(k.Reveal())
		f.Add(k.Reveal()[:47] + "_")
	}
	f.Fuzz(func(t *testing.T, in string) {
		fuzzCompatKey(t, in)
		p, ok := auth.ParseKey(secret.New(in))
		if !ok {
			if p != (auth.ParsedKey{}) {
				t.Fatal("a refusal carries a parsed key")
			}
			return
		}
		// The oracle is independent of the parser: the contract pattern and
		// the independently computed checksum (rv0084 review note).
		if !keyPattern.MatchString(in) || len(in) != auth.KeyLen || p.Prefix != in[8:16] || p.Hash != sha256.Sum256([]byte(in)) {
			t.Fatalf("accepted %q as %+v", in, p)
		}
		tag := map[auth.KeyKind]string{auth.KeyAccount: "halvo_k_", auth.KeyApplication: "halvo_a_"}[p.Kind]
		body := tag + in[8:40]
		if independentChecksum(body) != in[41:] || in != body+"_"+independentChecksum(body) {
			t.Fatalf("accepted %q without its checksum", in)
		}
	})
}

// fuzzCompatKey holds ParseCompatKey (SPEC-0016 D5, TASK-0614) against the
// pattern of the contract: it accepts exactly the 48 characters of the other
// panels' formats, and nothing that ParseKey accepts.
func fuzzCompatKey(t *testing.T, in string) {
	t.Helper()
	p, ok := auth.ParseCompatKey(secret.New(in))
	if ok != compatPattern.MatchString(in) {
		t.Fatalf("%q: accepted %v", in, ok)
	}
	if !ok {
		if p != (auth.ParsedKey{}) {
			t.Fatal("a refusal carries a parsed key")
		}
		return
	}
	i := slices.IndexFunc(compatCases, func(c compatCase) bool { return c.prefix == in[:5] })
	want := auth.ParsedKey{Kind: compatCases[i].kind, Format: compatCases[i].format, Identifier: in[:16], Prefix: in[5:13], Hash: sha256.Sum256([]byte(in))}
	if _, native := auth.ParseKey(secret.New(in)); native || p != want {
		t.Fatalf("accepted %q as %+v (native %v)", in, p, native)
	}
}
