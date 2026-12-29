package eggs

import (
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// needsParent reports a source that takes parts from another egg which e has
// and an update without that egg would not have. The panel does not store
// which egg was the parent, so only an import with ImportInput.ParentEggID,
// which an admin reviews, can update e (SPEC-0002 D48).
//
// The importer reports missing parts as errors, except for the config files and
// the denied files: an egg can do without them, so they are only a warning. An
// egg that was imported without its parent has none either and loses nothing.
func (u upstream) needsParent(e Egg) bool {
	loses := u.Definition != nil && (len(u.Definition.ConfigFiles) == 0 && len(e.Definition.ConfigFiles) > 0 ||
		allowsMore(u.Definition.FileDenylist, e.Definition.FileDenylist))
	return loses && u.Truncated || slices.ContainsFunc(u.Issues, func(i importer.Issue) bool {
		switch i.Code {
		case importer.CodeInheritanceUnresolved:
			return true
		case importer.CodeInheritanceDropped:
			return loses && i.SourcePointer != nil && *i.SourcePointer != "/copy_script_from"
		}
		return false
	})
}

// allowsMore reports whether the denylist next could allow a file that stored
// denies: an entry is gone, or there is a new exception (`!name`).
func allowsMore(next, stored []string) bool {
	return slices.ContainsFunc(stored, func(e string) bool { return !strings.HasPrefix(e, "!") && !slices.Contains(next, e) }) ||
		slices.ContainsFunc(next, func(e string) bool { return strings.HasPrefix(e, "!") && !slices.Contains(stored, e) })
}
