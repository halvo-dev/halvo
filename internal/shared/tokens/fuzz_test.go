package tokens

import (
	"context"
	"strings"
	"testing"
	"time"
)

// FuzzVerifyDataPath: no input panics, and the only accepted input is the
// one validly signed seed (Ed25519 and strict base64url leave no malleable
// encoding).
func FuzzVerifyDataPath(f *testing.F) {
	fx, err := NegativeCases(ScopeConsole)
	if err != nil {
		f.Fatal(err)
	}
	valid := fx.Valid.Reveal()
	f.Add(valid)
	for _, c := range fx.Cases {
		f.Add(c.Token.Reveal())
	}
	v, err := NewDataPathVerifier(fx.NodeID, fx.Keys, func() time.Time { return fx.Now })
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, token string) {
		c, err := v.Verify(token, ScopeConsole, fx.ServerID)
		if err != nil {
			return
		}
		if token != valid {
			t.Fatalf("accepted a token that is not the signed seed: %q", token)
		}
		if c.Scope != ScopeConsole || c.ServerID != fx.ServerID || c.NodeID != fx.NodeID || !c.NotBefore.Equal(c.IssuedAt) || c.DenylistBypass {
			t.Fatalf("accepted claims violate the profile: %+v", c)
		}
	})
}

// FuzzVerifyNodeAssertion: same property for node assertions.
func FuzzVerifyNodeAssertion(f *testing.F) {
	fixture := newFixture(f)
	valid := fixture.signNode(f, t0)
	f.Add(valid)
	f.Add(fixture.signData(f, t0))
	parts := strings.Split(valid, ".")
	f.Add(parts[0] + "." + parts[1] + "." + flip(parts[2]))
	f.Add(valid + ".")
	f.Fuzz(func(t *testing.T, token string) {
		v := fixture.nodeVerifier(t, at(t0), newMemReplay())
		c, err := v.Verify(context.Background(), token)
		if err != nil {
			return
		}
		if token != valid {
			t.Fatalf("accepted an assertion that is not the signed seed: %q", token)
		}
		if c.NodeID != fixture.nodeID || c.Audience != PanelIssuer {
			t.Fatalf("accepted claims violate the profile: %+v", c)
		}
	})
}

// FuzzParseOpaque: no input panics, and every accepted token has the exact
// canonical layout with a valid checksum.
func FuzzParseOpaque(f *testing.F) {
	tok, err := GenerateOpaque(KindEnroll)
	if err != nil {
		f.Fatal(err)
	}
	raw := tok.Reveal()
	f.Add(raw)
	f.Add(raw[:len(raw)-1] + "0")
	f.Add("halvo_enroll__")
	f.Add(strings.ToUpper(raw))
	f.Fuzz(func(t *testing.T, s string) {
		parsed, err := ParseOpaque(KindEnroll, s)
		if err != nil {
			return
		}
		got := parsed.Reveal()
		if got != s || !opaquePattern.MatchString(got) {
			t.Fatalf("accepted %q", s)
		}
		body := got[:len(got)-8]
		if opaqueChecksum(body) != got[len(got)-7:] {
			t.Fatalf("accepted a bad checksum: %q", s)
		}
	})
}
