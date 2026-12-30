package importer_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// A server of any egg of the corpus takes values of the full length for all
// its variables in one request. The check counts before it searches, so the
// values do not have to match.
//
// Task: TASK-0702 AC-01
func TestCorpusValuesFitTheBound(t *testing.T) {
	t.Parallel()
	patterns := 0
	for _, f := range corpusFiles(t) {
		data, err := os.ReadFile(filepath.Join(corpusDir, f)) //nolint:gosec // names from the corpus directory listing
		if err != nil {
			t.Fatal(err)
		}
		res, err := importer.Import(data, importer.Options{})
		if err != nil || res.Definition == nil {
			continue
		}
		values := format.NewValues()
		for _, v := range res.Definition.Variables {
			if v.Rules.Type != "string" {
				continue
			}
			const char = "\U0001F600" // the most bytes for a max_length
			n := format.MaxValueBytes / len(char)
			if v.Rules.MaxLength != nil {
				n = min(n, int(*v.Rules.MaxLength))
			}
			if err := values.Check(v.Rules, strings.Repeat(char, n)); errors.Is(err, format.ErrValueCost) {
				t.Errorf("%s: %s with %d characters: %v", f, v.EnvName, n, err)
			}
			patterns += len(v.Rules.Patterns)
		}
	}
	if patterns < 50 {
		t.Errorf("only %d patterns in the corpus", patterns)
	}
}
