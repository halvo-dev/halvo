package i18n

import (
	"strings"
	"testing"
)

func TestFromAcceptLanguage(t *testing.T) {
	cases := map[string]string{
		"":                               "",
		"de":                             "de",
		"de-DE,de;q=0.9,en;q=0.8":        "de",
		"en-US,en;q=0.9,de;q=0.8":        "en",
		"fr-FR, fr;q=0.9, de;q=0.5":      "de",
		"fr, *;q=0.5":                    "",
		"de;q=0, en;q=0.1":               "en",
		"de;q=0.000":                     "",
		"en;q=0.5, de;q=0.8":             "de",
		"en;q=0.8, de;q=0.8":             "en", // tie: the earlier range
		"DE-at":                          "de",
		"de;q=2, en":                     "en", // malformed weight skipped
		"de;q=0.1234, en;q=0.2":          "en",
		"de;q=, en;q=0.2":                "en",
		"de;q=1.000":                     "de",
		"de;q=1.5, en;q=0.1":             "en",
		"d3, en;q=0.1":                   "en", // digits only in subtags
		"de-1996":                        "de",
		"toolongprimary-x, de;q=0.3":     "de",
		"de ; q = 0.4 , en ; q = 0.3":    "de",
		"de;level=1":                     "de",
		"de;q=0.5;q=1, en;q=0.1":         "en", // a repeated weight is malformed
		"en-gb-oxendict;q=0.9, de;q=0.9": "en",
	}
	for header, want := range cases {
		if got := FromAcceptLanguage(header); got != want {
			t.Errorf("FromAcceptLanguage(%q) = %q, want %q", header, got, want)
		}
	}
}

func TestFromAcceptLanguageBounds(t *testing.T) {
	// Only the first MaxRanges ranges count.
	ranges := make([]string, 0, MaxRanges+1)
	for range MaxRanges {
		ranges = append(ranges, "fr")
	}
	ranges = append(ranges, "de")
	if got := FromAcceptLanguage(strings.Join(ranges, ",")); got != "" {
		t.Fatalf("range %d was read: %q", MaxRanges+1, got)
	}
	// Bytes beyond MaxHeaderBytes are never read; a cut range is dropped.
	long := "de;q=0.1," + strings.Repeat(" ", MaxHeaderBytes) + "en"
	if got := FromAcceptLanguage(long); got != "de" {
		t.Fatalf("long header: %q", got)
	}
	if got := FromAcceptLanguage(strings.Repeat("x", 2*MaxHeaderBytes)); got != "" {
		t.Fatalf("one oversized range: %q", got)
	}
	// A range that ends exactly at the bound is complete (review N1).
	exact := strings.Repeat(" ", MaxHeaderBytes-2) + "de" + ",en"
	if got := FromAcceptLanguage(exact); got != "de" {
		t.Fatalf("a range ending at the bound was dropped: %q", got)
	}
	cut := strings.Repeat(" ", MaxHeaderBytes-3) + ",fr,de"
	if got := FromAcceptLanguage(cut); got != "" {
		t.Fatalf("a range cut at the bound was read: %q", got)
	}
}

func TestResolve(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{nil, "en"},
		{[]string{"", "", "", "de"}, "de"},
		{[]string{"en", "de"}, "en"},
		{[]string{"", "fr", "de-AT", "en"}, "de"},
		{[]string{"x"}, "en"},
	}
	for _, c := range cases {
		if got := Resolve(c.in...); got != c.want {
			t.Errorf("Resolve(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func FuzzFromAcceptLanguage(f *testing.F) {
	for _, s := range []string{"de-DE,de;q=0.9", "*;q=0.1", "en;q=1.0", ";;;,,,", "de;q=0.5;q=1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, header string) {
		got := FromAcceptLanguage(header)
		if got != "" {
			if _, ok := Normalize(got); !ok {
				t.Fatalf("unsupported result %q", got)
			}
		}
	})
}
