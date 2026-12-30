package export

import (
	"strings"

	"github.com/halvo/halvo/internal/panel/eggs/format"
)

// StartupLine is the startup command argv of a server with the egg d in the
// notation of the exported files, as the compatible API shows it (SPEC-0016
// D32, TASK-0528). A part without a counterpart there is left out, as in the
// export. importer.StartupLine is the way back.
func StartupLine(d format.Definition, argv []string) string {
	words := make([]string, 0, len(argv))
	for _, el := range argv {
		if d.Shell() {
			line, _ := shellLine(el)
			words = append(words, line)
		} else if word, ok := argument(el); ok {
			words = append(words, word)
		}
	}
	return strings.Join(words, " ")
}

// RuleList returns the rules of a variable in the notation of an exported file
// of the format formatName. A rule without a counterpart there is left out, as
// in the export.
func RuleList(r format.Rules, formatName string) []string {
	return (&exporter{opt: Options{Format: formatName}}).rules(r, "")
}
