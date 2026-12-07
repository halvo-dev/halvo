package tokens

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/secret"
)

var sprintf = fmt.Sprintf

var opaquePattern = regexp.MustCompile(`^halvo_enroll_[0-9a-hjkmnp-tv-z]{52}_[0-9a-hjkmnp-tv-z]{7}$`)

func TestOpaqueRoundTrip(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		tok, err := GenerateOpaque(KindEnroll)
		if err != nil {
			t.Fatal(err)
		}
		if tok.String() != secret.Redacted {
			t.Fatal("GenerateOpaque does not return a secret.Secret")
		}
		raw := tok.Reveal()
		if !opaquePattern.MatchString(raw) {
			t.Fatalf("token %q does not match the format", raw)
		}
		if seen[raw] {
			t.Fatal("duplicate token")
		}
		seen[raw] = true
		parsed, err := ParseOpaque(KindEnroll, raw)
		if err != nil {
			t.Fatalf("ParseOpaque(%q): %v", raw, err)
		}
		if !HashOpaque(parsed).Equal(HashOpaque(tok)) {
			t.Fatal("hash differs after parse")
		}
	}
}

func TestAttackOpaqueRejects(t *testing.T) {
	tok, err := GenerateOpaque(KindEnroll)
	if err != nil {
		t.Fatal(err)
	}
	raw := tok.Reveal()
	random := raw[len("halvo_enroll_") : len(raw)-8]
	sum := raw[len(raw)-7:]
	swapLast := func(s string) string {
		c := byte('0')
		if s[len(s)-1] == '0' {
			c = '1'
		}
		return s[:len(s)-1] + string(c)
	}
	cases := map[string]string{
		"empty":               "",
		"other kind":          strings.Replace(raw, "_enroll_", "_apikey_", 1),
		"uppercase":           strings.ToUpper(raw),
		"bad checksum":        raw[:len(raw)-7] + swapLast(sum),
		"typo in random":      "halvo_enroll_" + swapLast(random[:26]) + random[26:] + "_" + sum,
		"short random":        "halvo_enroll_" + random[1:] + "_" + sum,
		"long random":         "halvo_enroll_" + random + "0_" + sum,
		"short checksum":      raw[:len(raw)-1],
		"long checksum":       raw + "0",
		"missing checksum":    raw[:len(raw)-8],
		"extra segment":       raw + "_0000000",
		"wrong prefix":        "keel" + raw[5:],
		"no prefix":           raw[len("halvo_"):],
		"excluded letter":     "halvo_enroll_" + random[:51] + "u_" + sum,
		"non-canonical bits":  "halvo_enroll_" + random[:51] + "z_" + sum,
		"newline inside":      "halvo_enroll_" + random[:20] + "\n" + random[21:] + "_" + sum,
		"trailing newline":    raw + "\n",
		"leading space":       " " + raw,
		"too long":            raw + strings.Repeat("0", MaxOpaqueBytes),
		"data-path jwt shape": "eyJhbGciOiJFZERTQSJ9.e30.AAAA",
	}
	for name, s := range cases {
		if _, err := ParseOpaque(KindEnroll, s); err == nil {
			t.Errorf("%s: ParseOpaque(%q) accepted", name, s)
		}
	}
	for _, k := range []OpaqueKind{"", "x", "Enroll", "en_roll", "toolongkindnameabc"} {
		if _, err := GenerateOpaque(k); err == nil {
			t.Errorf("GenerateOpaque(%q) accepted", k)
		}
		if _, err := ParseOpaque(k, raw); err == nil {
			t.Errorf("ParseOpaque(%q) accepted", k)
		}
	}
}

func TestOpaqueHash(t *testing.T) {
	a, _ := GenerateOpaque(KindEnroll)
	b, _ := GenerateOpaque(KindEnroll)
	ha, hb := HashOpaque(a), HashOpaque(b)
	if ha.Equal(hb) || !ha.Equal(HashOpaque(secret.New(a.Reveal()))) {
		t.Fatal("hash comparison is wrong")
	}
	if len(ha) != 32 {
		t.Fatal("not SHA-256")
	}
}
