// Package defaults holds the Halvo-native default eggs (SPEC-0004 D25):
// Paper, Velocity and Vanilla as halvo.egg/v1 definitions with runtime: jvm
// and the {{JVM_OPTS}} splice. Nothing seeds these three: admins import them,
// and the later egg index (P-EGG-06) serves them. The setup wizard ships copies
// in web/app/src/features/setup/bundled-eggs and imports them through the
// import preview (audit J-07); a web test keeps the copies equal to these.
//
// Upstream holds the eggs of other projects, which every install gets once
// (TASK-0573).
package defaults

import (
	"embed"
	"fmt"
	"io/fs"
	"slices"

	"github.com/halvo/halvo/internal/panel/eggs/format"
)

//go:embed *.json
var files embed.FS

// Names are the embedded files in a fixed order.
var Names = []string{"paper.json", "velocity.json", "vanilla.json"}

// Source returns the raw halvo.egg/v1 source of one default egg, as an
// admin would import it.
func Source(name string) ([]byte, error) {
	if !slices.Contains(Names, name) {
		return nil, fmt.Errorf("defaults: unknown egg %q", name)
	}
	return fs.ReadFile(files, name)
}

// Definition decodes and validates one default egg.
func Definition(name string) (format.Definition, error) {
	src, err := Source(name)
	if err != nil {
		return format.Definition{}, err
	}
	def, errs, err := format.DecodeJSON(src)
	if err != nil {
		return format.Definition{}, err
	}
	errs = append(errs, format.Validate(def)...)
	if len(errs) > 0 {
		return format.Definition{}, fmt.Errorf("defaults: %s is invalid at %s", name, errs[0].Pointer)
	}
	return def, nil
}
