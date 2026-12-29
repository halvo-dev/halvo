package tokens

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/secret"
)

func linkQuery(t testing.TB) (raw string, hash OpaqueHash) {
	t.Helper()
	token, hash, err := GenerateLink()
	if err != nil {
		t.Fatal(err)
	}
	return LinkQuery + "=" + token.Reveal(), hash
}

// Task: TASK-0615 AC-03 AC-05
func TestParseLinkQuery(t *testing.T) {
	raw, want := linkQuery(t)
	for name, query := range map[string]string{
		"alone":           raw,
		"with others":     "directory=%2Fworld&" + raw + "&other=1",
		"percent-encoded": strings.ReplaceAll(raw, "_", "%5F"),
	} {
		hash, rest, err := ParseLinkQuery(query)
		if err != nil || !hash.Equal(want) {
			t.Errorf("%s: %v", name, err)
		}
		if rest.Has(LinkQuery) {
			t.Errorf("%s: the token stays in the parameters", name)
		}
	}
	if _, rest, err := ParseLinkQuery("directory=%2Fworld&" + raw); err != nil || rest.Get("directory") != "/world" {
		t.Errorf("directory = %q, %v", rest.Get("directory"), err)
	}
}

// Task: TASK-0615 AC-03 (S-07)
func TestAttackLinkQueryRefused(t *testing.T) {
	raw, _ := linkQuery(t)
	other, _ := linkQuery(t)
	enroll, err := GenerateOpaque(KindEnroll)
	if err != nil {
		t.Fatal(err)
	}
	for name, query := range map[string]string{
		"empty":            "",
		"missing":          "directory=a",
		"no value":         "token",
		"empty value":      "token=",
		"repeated":         raw + "&" + other,
		"the same twice":   raw + "&" + raw,
		"another kind":     "token=" + enroll.Reveal(),
		"a data-path JWT":  "token=eyJhbGciOiJFZERTQSJ9.e30.c2ln",
		"upper case":       "token=" + strings.ToUpper(strings.TrimPrefix(raw, "token=")),
		"another checksum": raw[:len(raw)-1] + map[bool]string{true: "1", false: "0"}[strings.HasSuffix(raw, "0")],
		"a space after":    raw + "+",
		"a NUL after":      raw + "%00",
		"a bad escape":     raw + "&directory=%zz",
		"a semicolon":      raw + ";a=b",
		"too long":         raw + "&directory=" + strings.Repeat("a", MaxLinkQueryBytes),
	} {
		_, rest, err := ParseLinkQuery(query)
		if !errors.Is(err, ErrLinkQuery) || rest != nil {
			t.Errorf("%s: accepted (%v)", name, err)
		} else if strings.Contains(err.Error(), "halvo_link_") {
			t.Errorf("%s: the error quotes the token", name)
		}
	}
}

// FuzzParseLinkQuery: no input panics, and an accepted query holds exactly one
// token of the exact format, whose hash is returned.
//
// Task: TASK-0615 AC-03 (S-07)
func FuzzParseLinkQuery(f *testing.F) {
	raw, _ := linkQuery(f)
	f.Add(raw)
	f.Add(raw + "&" + raw)
	f.Add("directory=%2e%2e%2f&" + raw)
	f.Add("token=halvo_link__")
	f.Add("token=%00&token")
	f.Fuzz(func(t *testing.T, s string) {
		hash, rest, err := ParseLinkQuery(s)
		if err != nil {
			return
		}
		if len(s) > MaxLinkQueryBytes || rest.Has(LinkQuery) {
			t.Fatalf("accepted %q", s)
		}
		all, err := url.ParseQuery(s)
		if err != nil || len(all[LinkQuery]) != 1 {
			t.Fatalf("accepted %q", s)
		}
		token := all.Get(LinkQuery)
		if _, err = ParseOpaque(KindLink, token); err != nil || !HashOpaque(secret.New(token)).Equal(hash) {
			t.Fatalf("accepted %q", s)
		}
	})
}
