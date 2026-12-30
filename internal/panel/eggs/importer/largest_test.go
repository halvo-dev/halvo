package importer_test

import (
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/format/formattest"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// The export of the largest egg with the largest icon (EggExportIconDataURI)
// imports back within the deadline of an import (ADR-0048 §1.5, S-07). The
// race detector gets more time.
//
// Task: TASK-0703 AC-01
func TestLargestExportImportsWithinTheDeadline(t *testing.T) {
	def := formattest.Largest()
	if errs := format.Validate(def); len(errs) > 0 {
		t.Fatalf("not valid: %v", errs)
	}
	icon := "data:image/png;base64," + strings.Repeat("A", 1398126-22)
	start := time.Now()
	clock := func() time.Time { return start.Add(time.Since(start) / raceFactor) }
	for _, encoding := range []string{export.EncodingJSON, export.EncodingYAML} {
		data, err := export.File(export.Input{Definition: def, Icon: &icon, ExportedAt: start},
			export.Options{Format: export.FormatHalvo, IncludeHiddenDefaults: true}, encoding)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := importer.Import(data, importer.Options{Now: clock}); err != nil || res.ErrorCount > 0 {
			t.Errorf("%s: %v, %d errors", encoding, err, res.ErrorCount)
		}
	}
}
