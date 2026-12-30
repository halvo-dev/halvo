package configfile

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/egg"
	"github.com/halvo/halvo/internal/daemon/fs"
)

// File names with placeholders (path_template, location config_path of
// contracts/egg/template.yaml). The text of the egg is split before anything
// is substituted, every value must be one path segment, and no value is
// scanned again (S-05, S-12). The result is opened only through
// internal/daemon/fs, like a literal name.
//
// A refused value leaves the file alone with the warning config_patch_failed,
// for every parser: there is no file the edits were meant for. The same holds
// for a name at which the server has a directory or a link instead of a file,
// for a name that the file denylist covers (RefuseDenied),
// and for a name that another config file of the egg already has, or that would
// be a directory of one: both would be patched from the same snapshot, and
// the later one would undo the first. A name the egg spells out always wins,
// so that the value of a variable cannot take its file; between two
// interpolated names the first one of the egg wins.

const maxPathComponents = 16

var errDenied = fail("file name is on the file denylist")

var (
	placeholder = regexp.MustCompile(`(?s)` + regexp.QuoteMeta(egg.PlaceholderOpen) + `.*?` + regexp.QuoteMeta(egg.PlaceholderClose))
	pathValue   = func() *regexp.Regexp {
		for _, l := range egg.Locations() {
			if l.Name == "config_path" {
				return regexp.MustCompile(l.ValuePattern)
			}
		}
		panic("egg contract without the location config_path")
	}()
)

// ValidPath is egg validation rule 4 for config file paths: relative, UTF-8,
// at most 255 bytes and 16 components, no empty, "." or ".." component, no
// backslash, NUL or control character, no placeholder (SPEC-0002 D3, S-12).
func ValidPath(p string) bool {
	if len(p) > 255 || !utf8.ValidString(p) || strings.Contains(p, "{{") || strings.Contains(p, "${") {
		return false
	}
	if strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
		return false
	}
	parts := strings.Split(p, "/")
	return len(parts) <= maxPathComponents && !slices.ContainsFunc(parts, func(part string) bool {
		return part == "" || part == "." || part == ".."
	})
}

// ValidPathTemplate reports whether the text of the egg around the
// placeholders of a file name is a valid path. The placeholders themselves
// are checked like those of every other template.
func ValidPathTemplate(text string) bool {
	return ValidPath(placeholder.ReplaceAllLiteralString(text, "x"))
}

// RenderPath replaces the placeholders of Path. render renders a template of
// the egg; its errors are returned. A refused name is not an error here:
// PlanWarn skips the file and names it by the text of the egg.
func (t *Target) RenderPath(render func(string) (string, error)) error {
	if _, err := render(t.Path); err != nil {
		return err // syntax, keys and limits of the whole template
	}
	t.template = t.Path
	var out strings.Builder
	at := 0
	for _, m := range placeholder.FindAllStringIndex(t.template, -1) {
		value, err := render(t.template[m[0]:m[1]])
		if err != nil {
			return err
		}
		if !pathValue.MatchString(value) {
			t.refused = fail("the value of " + t.template[m[0]:m[1]] + " is not one path segment")
			return nil
		}
		out.WriteString(t.template[at:m[0]] + value)
		at = m[1]
	}
	out.WriteString(t.template[at:])
	if !ValidPath(out.String()) {
		t.refused = fail("file name is not a relative path")
		return nil
	}
	t.Path = out.String()
	return nil
}

// RefuseDenied refuses the name if it has placeholders and the server's file
// denylist covers it: the value of a variable is the tenant's and must not
// reach a file that the tenant cannot change by hand. A name that the egg
// spells out stays allowed. Call it after RenderPath.
func (t *Target) RefuseDenied(denied *fs.Denylist) {
	if t.template != "" && t.refused == nil && denied.Match(t.Path, false) {
		t.refused = errDenied
	}
}

// refusedNames returns the refusal of each file whose name cannot be used.
func refusedNames(files []Target) []error {
	refused := make([]error, len(files))
	var names []string
	for _, interpolated := range []bool{false, true} {
		for i, f := range files {
			if interpolated != (f.template != "") {
				continue
			}
			taken := func(name string) bool {
				return name == f.Path || strings.HasPrefix(name, f.Path+"/") || strings.HasPrefix(f.Path, name+"/")
			}
			switch {
			case f.refused != nil:
				refused[i] = f.refused
			case interpolated && slices.ContainsFunc(names, taken):
				refused[i] = fail("file name belongs to another config file")
			default:
				names = append(names, f.Path)
			}
		}
	}
	return refused
}
