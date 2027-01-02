package mail

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/halvo/halvo/internal/panel/i18n"
)

// templatesWithout copies the shipped templates, less the defines of one
// template in one locale.
func templatesWithout(t *testing.T, locale, name string) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	for _, l := range i18n.Supported {
		for _, kind := range []string{"txt", "html"} {
			path := i18n.Directory(l) + "/mail." + kind + ".tmpl"
			data, err := fs.ReadFile(i18n.Files(), path)
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			if l == locale {
				text = strings.ReplaceAll(text, `{{define "`+name+`.`, `{{define "gone.`)
			}
			out[path] = &fstest.MapFile{Data: []byte(text)}
		}
	}
	return out
}

// The panel does not start without a complete English set; a gap in another
// locale is filled with English.
//
// Task: TASK-0602 AC-03
func TestMustParseNeedsEnglish(t *testing.T) {
	panics := func(files fs.FS) (reason any) {
		defer func() { reason = recover() }()
		mustParse(files, Locales)
		return nil
	}
	if got := panics(templatesWithout(t, "en", "test")); got != "mail: missing template en/test" {
		t.Errorf("without an English template: %v", got)
	}
	noFile := templatesWithout(t, "", "")
	delete(noFile, "en/mail.html.tmpl")
	if panics(noFile) == nil {
		t.Error("without the English HTML file: no panic")
	}
	files := templatesWithout(t, "de", "test")
	if got := panics(files); got != nil {
		t.Fatalf("a gap in German: %v", got)
	}

	defer func(old map[string]localeTemplates) { builtin = old }(builtin)
	builtin = mustParse(files, Locales)
	render := func(name, locale string) Rendered {
		t.Helper()
		out, err := Renderer{}.Render(name, locale, TemplateData{Lang: locale, PanelHost: "panel.example.test", Succeeded: true})
		if err != nil {
			t.Fatal(name, locale, err)
		}
		return out
	}
	if got := render("test", "de"); got != render("test", "en") {
		t.Errorf("the gap in German: %+v", got)
	}
	if got := render("password_changed", "de"); got == render("password_changed", "en") {
		t.Error("a German mail without a gap is English")
	}

	// A language without any file.
	builtin = mustParse(files, []string{"en", "de"})
	if got := render("password_changed", "fr"); got != render("password_changed", "en") {
		t.Errorf("without French files: %+v", got)
	}

	// One missing part is enough for an English mail, never half of each.
	for _, gap := range []struct{ kind, part string }{{"txt", "subject"}, {"txt", "text"}, {"html", "html"}} {
		files := templatesWithout(t, "", "")
		file := files["de/mail."+gap.kind+".tmpl"]
		cut := strings.Replace(string(file.Data), `{{define "test.`+gap.part+`"`, `{{define "gone"`, 1)
		if cut == string(file.Data) {
			t.Fatalf("no define test.%s", gap.part)
		}
		file.Data = []byte(cut)
		builtin = mustParse(files, Locales)
		if got := render("test", "de"); got != render("test", "en") {
			t.Errorf("without test.%s: %+v", gap.part, got)
		}
	}
}
