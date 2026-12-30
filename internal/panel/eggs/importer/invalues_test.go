package importer_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"

	"go.yaml.in/yaml/v4"
)

// The values of a list rule have one bound: in the contract, in the check of a
// definition, in the importer and in the editor of the web app.
//
// Task: TASK-0703 AC-01
func TestTASK0703OneBoundForTheValuesOfAListRule(t *testing.T) {
	const want = 256
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path) //nolint:gosec // fixed paths of this repository
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var contract struct {
		Components struct {
			Schemas struct {
				Rules struct {
					Properties struct {
						Values struct {
							MaxItems int `yaml:"maxItems"`
						} `yaml:"values"`
					} `yaml:"properties"`
				} `yaml:"EggVariableRules"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(read("../../../../contracts/openapi/panel.yaml"), &contract); err != nil {
		t.Fatal(err)
	}
	model := regexp.MustCompile(`(?m)^export const MAX_ENUM_VALUES = (\d+);$`).
		FindSubmatch(read("../../../../web/app/src/features/eggs/egg-model.ts"))
	if model == nil {
		t.Fatal("egg-model.ts has no MAX_ENUM_VALUES")
	}
	editor, err := strconv.Atoi(string(model[1]))
	if err != nil {
		t.Fatal(err)
	}
	for place, got := range map[string]int{
		"EggVariableRules.values in panel.yaml": contract.Components.Schemas.Rules.Properties.Values.MaxItems,
		"format.MaxEnumValues":                  format.MaxEnumValues,
		"importer.MaxInValues":                  importer.MaxInValues,
		"MAX_ENUM_VALUES in egg-model.ts":       editor,
	} {
		if got != want {
			t.Errorf("%s is %d, want %d", place, got, want)
		}
	}
}

// Both files of the game with a rule of 85 maps come in without an error, with
// every map once: the rule names three of them twice.
//
// Task: TASK-0703 AC-02
func TestTASK0703SourceCoopEggsImport(t *testing.T) {
	longRule := regexp.MustCompile(`in:(bm_[^"|]+)`)
	for _, name := range []string{"sourcecoop--egg-source-coop.json", "sourcecoop--egg-pterodactyl-source-coop.json"} {
		source, err := os.ReadFile(filepath.Join(corpusDir, steamCMD, name)) //nolint:gosec // fixed corpus names
		if err != nil {
			t.Fatal(err)
		}
		rule := longRule.FindSubmatch(source)
		if rule == nil || strings.Count(string(rule[1]), ",")+1 != 85 {
			t.Fatalf("%s: no rule with 85 maps", name)
		}
		var want []string
		for _, v := range strings.Split(string(rule[1]), ",") {
			if !slices.Contains(want, v) {
				want = append(want, v)
			}
		}
		res := importFile(t, steamCMD+"/"+name)
		if errs := format.Validate(*res.Definition); res.ErrorCount != 0 || len(errs) != 0 {
			t.Errorf("%s: %d errors, validation %v", name, res.ErrorCount, errs)
		}
		if !slices.ContainsFunc(res.Definition.Variables, func(v format.Variable) bool { return slices.Equal(v.Rules.Values, want) }) {
			t.Errorf("%s: no variable has the %d maps of the rule", name, len(want))
		}
	}
}

// A rule may be longer than a pattern: the pattern of a regex rule keeps its
// own bound, and one beyond it is dropped with a warning, not cut.
//
// Task: TASK-0703
func TestTASK0703PatternKeepsItsOwnBound(t *testing.T) {
	if importer.MaxPatternBytes != format.MaxPatternBytes || importer.MaxRuleBytes <= importer.MaxPatternBytes {
		t.Fatalf("patterns %d and %d bytes, rules %d", importer.MaxPatternBytes, format.MaxPatternBytes, importer.MaxRuleBytes)
	}
	for size, kept := range map[int]bool{1024: true, 1025: false, importer.MaxRuleBytes - len("regex://"): false} {
		pattern := strings.Repeat("a", size)
		res, err := importer.Import(source(t, func(m map[string]any) {
			variable(m, 0)["rules"] = []any{"required", "regex:/" + pattern + "/"}
		}), importer.Options{})
		if err != nil {
			t.Fatalf("%d bytes: %v", size, err)
		}
		if got := slices.Equal(res.Definition.Variables[0].Rules.Patterns, []string{pattern}); got != kept {
			t.Errorf("%d bytes: kept %v, want %v", size, got, kept)
		}
		dropped := slices.ContainsFunc(res.Issues, func(i importer.Issue) bool {
			return i.Code == importer.CodeRuleUntranslatable && i.Severity == importer.SeverityWarning
		})
		if dropped == kept {
			t.Errorf("%d bytes: warning %v, want %v", size, dropped, !kept)
		}
	}
}
