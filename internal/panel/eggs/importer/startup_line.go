package importer

import "github.com/halvo/halvo/internal/panel/eggs/format"

// StartupLine turns a startup line in the notation of the other panels, which
// a client of the compatible API sends for a server with the egg d, into
// Halvo's (SPEC-0016 D32, TASK-0528). It knows the placeholders that an import
// knows. The others stay as they are, so the line still needs the check of a
// line that was entered in the panel.
func StartupLine(d format.Definition, line string) string {
	t := translator{rename: make(map[string]string, len(d.Variables))}
	for _, v := range d.Variables {
		t.rename[v.EnvName] = v.EnvName
	}
	return t.rewrite(line, "", "")
}
