package i18n

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// offerOnly makes the other Locales languages without a translation, which a
// language is until its files are there, whatever this build ships.
func offerOnly(t *testing.T, locales ...string) {
	t.Helper()
	old := Supported
	t.Cleanup(func() { Supported = old })
	Supported = locales
}

func TestFromAcceptLanguage(t *testing.T) {
	offerOnly(t, "en", "de")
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
	offerOnly(t, "en", "de")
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
	offerOnly(t, "en", "de")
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

// Task: TASK-0602 AC-03
func TestLocalesMatchTheWebApp(t *testing.T) {
	const web = "../../../web/app/src/locales"
	data, err := os.ReadFile(web + "/locales.json")
	if err != nil {
		t.Fatal(err)
	}
	var names map[string]json.RawMessage
	if err := json.Unmarshal(data, &names); err != nil {
		t.Fatal(err)
	}
	if len(Locales) != 32 || len(names) != len(Locales) {
		t.Fatalf("%d locales here, %d in the web app, want 32", len(Locales), len(names))
	}
	for _, l := range Locales {
		if _, ok := names[l]; !ok {
			t.Errorf("%s is not in the web app's list", l)
		}
	}
}

// A page or a mail in a language needs both translations: the web app's
// catalog and the panel's templates arrive together.
//
// Task: TASK-0602 AC-03
func TestSupportedMatchesTheWebApp(t *testing.T) {
	var translated []string
	for _, l := range Locales {
		if _, err := os.Stat("../../../web/app/src/locales/" + Directory(l) + "/messages.po"); err == nil {
			translated = append(translated, l)
		}
	}
	if !slices.Equal(Supported, translated) {
		t.Errorf("mail templates for %v, web catalogs for %v", Supported, translated)
	}
}

// Task: TASK-0602 AC-03
func TestDirectory(t *testing.T) {
	regional := map[string]string{"pt-BR": "pt_BR", "zh-CN": "zh_CN", "zh-TW": "zh_TW"}
	for _, l := range Locales {
		want := l
		if d, ok := regional[l]; ok {
			want = d
		}
		if got := Directory(l); got != want {
			t.Errorf("Directory(%q) = %q, want %q", l, got, want)
		}
		if got, ok := Match(want); !ok || got != l {
			t.Errorf("Match(%q) = %q, want %q", want, got, l)
		}
	}
}

// Task: TASK-0602 AC-03
func TestMatch(t *testing.T) {
	for _, l := range Locales {
		if got, ok := Match(l); !ok || got != l {
			t.Errorf("Match(%q) = %q, %v", l, got, ok)
		}
		if !slices.Contains(Supported, l) {
			continue
		}
		if got := Resolve(l); got != l {
			t.Errorf("Resolve(%q) = %q", l, got)
		}
		if got := FromAcceptLanguage(l + ", en;q=0.9"); got != l {
			t.Errorf("FromAcceptLanguage(%q) = %q", l, got)
		}
	}
	for tag, want := range map[string]string{
		"fr-CA": "fr", "PT-br": "pt-BR", "pt-PT": "pt", "nb-NO": "no", "nn": "no",
		"zh": "zh-CN", "zh-Hans-HK": "zh-CN", "zh-SG": "zh-CN", "zh-HK": "zh-TW", "zh-Hant": "zh-TW",
		"xx": "", "": "", "-": "", "toolongprimary": "",
	} {
		if got, ok := Match(tag); got != want || ok != (want != "") {
			t.Errorf("Match(%q) = %q, %v, want %q", tag, got, ok, want)
		}
	}
}

// Files alone make a locale supported, so a translation needs no code change.
//
// Task: TASK-0602 AC-03
func TestSupportedFollowsTheFiles(t *testing.T) {
	fsys := fstest.MapFS{
		"en/mail.txt.tmpl": {}, "en/mail.html.tmpl": {},
		"pt_BR/mail.txt.tmpl": {}, "pt_BR/mail.html.tmpl": {},
		"fr/mail.txt.tmpl": {}, // half a translation
		"xx/mail.txt.tmpl": {}, "xx/mail.html.tmpl": {},
	}
	if got := supported(fsys); !slices.Equal(got, []string{"en", "pt-BR"}) {
		t.Errorf("supported: %v", got)
	}
	if !slices.Contains(Supported, Default) {
		t.Errorf("no English templates: %v", Supported)
	}
	defer func(old []string) { Supported = old }(Supported)
	Supported = []string{"en", "de", "pt"}
	if got := Resolve("pt-BR"); got != "pt" {
		t.Errorf("pt-BR without its own texts: %q", got)
	}
	Supported = append(Supported, "pt-BR")
	if got := FromAcceptLanguage("pt-BR,de;q=0.5"); got != "pt-BR" {
		t.Errorf("pt-BR: %q", got)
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
