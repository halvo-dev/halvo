package main

import (
	"fmt"
	"go/format"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

// SPEC-0013 D10, D11, D25(17) (TASK-0120): the fixed console patterns of the
// egg feature ids and their vectors.
const eggFeaturesSource = "contracts/egg/features.yaml"

const (
	featureMaxLineBytes   = 4096 // D11
	featureMaxPatterns    = 8
	featureMaxPatternLen  = 256
	featureMaxPrefixLen   = 64
	featureMaxVectors     = 256
	featureMaxPadBytes    = 1 << 17
	featureMaxVectorBytes = 2 * featureMaxLineBytes
)

type featurePattern struct {
	Prefix   string `yaml:"prefix,omitempty" json:"prefix,omitempty"`
	Contains string `yaml:"contains" json:"contains"`
}

type featureEntry struct {
	ID       string           `yaml:"id" json:"id"`
	Patterns []featurePattern `yaml:"patterns" json:"patterns"`
}

type featureVector struct {
	Line     string   `yaml:"line"`
	PadBytes int      `yaml:"pad_bytes,omitempty"`
	Progress string   `yaml:"progress,omitempty"`
	Wrap     string   `yaml:"wrap,omitempty"`
	Matches  []string `yaml:"matches"`
}

type featureContract struct {
	Version      int             `yaml:"version"`
	MaxLineBytes int             `yaml:"max_line_bytes"`
	Features     []featureEntry  `yaml:"features"`
	Vectors      []featureVector `yaml:"vectors"`
}

// featureText is a fixed pattern part: valid UTF-8 without control
// characters, so it is a plain substring and never a regex (S-12).
func featureText(s string, limit int) bool {
	if !utf8.ValidString(s) || len(s) > limit {
		return false
	}
	for _, r := range s {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return false
		}
	}
	return true
}

// featureLine is the normalization of contracts/egg/features.yaml: truncate
// to maxLine bytes, keep the text after the last carriage return (a progress
// line overwritten in place), and drop ANSI CSI sequences (ESC [, parameter
// bytes 0x30–0x3F, intermediate bytes 0x20–0x2F, one final byte 0x40–0x7E;
// a cut sequence is dropped to the end). The generated gen/egg FeatureLine
// repeats it.
func featureLine(line string, maxLine int) string {
	if len(line) > maxLine {
		line = line[:maxLine]
	}
	if i := strings.LastIndexByte(line, '\r'); i >= 0 {
		line = line[i+1:]
	}
	if !strings.Contains(line, "\x1b[") {
		return line
	}
	var b strings.Builder
	for i := 0; i < len(line); i++ {
		if line[i] != 0x1b || i+1 >= len(line) || line[i+1] != '[' {
			b.WriteByte(line[i])
			continue
		}
		j := i + 2
		for j < len(line) && line[j] >= 0x30 && line[j] <= 0x3f {
			j++
		}
		for j < len(line) && line[j] >= 0x20 && line[j] <= 0x2f {
			j++
		}
		i = j // the final byte (or the end of a cut sequence)
	}
	return b.String()
}

// featureMatches is the matching rule of contracts/egg/features.yaml on a
// normalized line; the generated gen/egg MatchFeature repeats it and tools/gen
// tests both against every vector.
func featureMatches(p featurePattern, line string, maxLine int) bool {
	line = featureLine(line, maxLine)
	return strings.HasPrefix(line, p.Prefix) && strings.Contains(line, p.Contains)
}

func (v featureVector) text() string {
	line := v.Line
	if v.Wrap == "sgr" {
		line = "\x1b[33;1m" + line + "\x1b[0m"
	}
	if v.Progress != "" {
		line = v.Progress + "\r" + line
	}
	return strings.Repeat("x", v.PadBytes) + line
}

// parseFeatureContract decodes features.yaml with the egg contract limits
// (size, depth, no anchors or tags) and strict fields, then checks every
// pattern and runs every vector. ids are the EggFeature enum of panel.yaml.
func parseFeatureContract(r io.Reader, ids []string) (*featureContract, error) {
	data, err := readBounded(r)
	if err != nil {
		return nil, err
	}
	if _, err := loadEggYAML(data); err != nil {
		return nil, err
	}
	var c featureContract
	if err := yaml.Load(data, &c, yaml.WithKnownFields(), yaml.WithUniqueKeys()); err != nil {
		return nil, err
	}
	if c.Version != 1 || c.MaxLineBytes != featureMaxLineBytes {
		return nil, fmt.Errorf("feature patterns need version 1 and max_line_bytes %d (D11)", featureMaxLineBytes)
	}
	seen := map[string]bool{}
	for _, f := range c.Features {
		if !slices.Contains(ids, f.ID) || seen[f.ID] {
			return nil, fmt.Errorf("unknown or duplicate feature id %q", f.ID)
		}
		seen[f.ID] = true
		if len(f.Patterns) == 0 || len(f.Patterns) > featureMaxPatterns {
			return nil, fmt.Errorf("feature %s needs 1–%d patterns", f.ID, featureMaxPatterns)
		}
		for i, p := range f.Patterns {
			if p.Contains == "" || !featureText(p.Contains, featureMaxPatternLen) || !featureText(p.Prefix, featureMaxPrefixLen) ||
				len(p.Prefix)+len(p.Contains) > featureMaxLineBytes {
				return nil, fmt.Errorf("feature %s pattern %d must be fixed text without control characters", f.ID, i)
			}
			if slices.Contains(f.Patterns[:i], p) {
				return nil, fmt.Errorf("feature %s repeats a pattern", f.ID)
			}
		}
	}
	if len(seen) != len(ids) {
		return nil, fmt.Errorf("features.yaml must cover every EggFeature id")
	}
	if len(c.Vectors) == 0 || len(c.Vectors) > featureMaxVectors {
		return nil, fmt.Errorf("feature vectors: 1–%d required", featureMaxVectors)
	}
	hit := map[string]bool{}
	for i, v := range c.Vectors {
		if v.PadBytes < 0 || v.PadBytes > featureMaxPadBytes || !utf8.ValidString(v.Line) || len(v.Line) > featureMaxVectorBytes || v.Matches == nil ||
			!featureText(v.Progress, featureMaxPatternLen) || (v.Wrap != "" && v.Wrap != "sgr") {
			return nil, fmt.Errorf("feature vector %d is out of bounds or lacks matches", i)
		}
		for _, id := range v.Matches {
			if !seen[id] {
				return nil, fmt.Errorf("feature vector %d names unknown id %q", i, id)
			}
		}
		if !slices.IsSorted(v.Matches) || len(slices.Compact(slices.Clone(v.Matches))) != len(v.Matches) {
			return nil, fmt.Errorf("feature vector %d matches must be sorted and unique", i)
		}
		var got []string
		for _, f := range c.Features {
			matched := false
			for j, p := range f.Patterns {
				if featureMatches(p, v.text(), c.MaxLineBytes) {
					matched = true
					hit[fmt.Sprintf("%s/%d", f.ID, j)] = true
				}
			}
			if matched {
				got = append(got, f.ID)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, v.Matches) {
			return nil, fmt.Errorf("feature vector %d matches %v, want %v", i, got, v.Matches)
		}
	}
	for _, f := range c.Features {
		for j := range f.Patterns {
			if !hit[fmt.Sprintf("%s/%d", f.ID, j)] {
				return nil, fmt.Errorf("feature %s pattern %d has no positive vector", f.ID, j)
			}
		}
	}
	return &c, nil
}

// eggFeatureIDs reads the EggFeature enum of panel.yaml.
func eggFeatureIDs(document *yaml.Node) ([]string, error) {
	schema := lookup(lookup(lookup(document, "components"), "schemas"), "EggFeature")
	return yamlStrings(lookup(schema, "enum"), "EggFeature.enum")
}

// renderFeaturesGo emits the patterns as an unexported literal table (the
// console pipeline matches every line, so nothing is decoded per call), a
// copying accessor and the one matching rule (no regex, S-12).
func renderFeaturesGo(c *featureContract) ([]byte, error) {
	var w sourceWriter
	w.line("// Code generated by go run ./tools/gen from %s; DO NOT EDIT.\npackage egg\n\nimport \"strings\"\n", eggFeaturesSource)
	w.line("// FeaturePatternsVersion versions the console feature patterns (SPEC-0013 D10).\nconst FeaturePatternsVersion = %d\n", c.Version)
	w.line("// FeatureMaxLineBytes bounds a console line before matching; longer lines\n// are truncated (SPEC-0013 D11).\nconst FeatureMaxLineBytes = %d\n", c.MaxLineBytes)
	w.line(`// FeaturePattern is one fixed, case-sensitive pattern: the line starts with
// Prefix (empty: no anchor) and contains Contains. It is never a regex (S-12).
type FeaturePattern struct {
 Prefix   string
 Contains string
}

// FeaturePatternSet is the pattern list of one EggFeature id.
type FeaturePatternSet struct {
 ID       string
 Patterns []FeaturePattern
}
`)
	w.line("var featurePatterns = [...]FeaturePatternSet{")
	for _, f := range c.Features {
		w.line("\t{ID: %q, Patterns: []FeaturePattern{", f.ID)
		for _, p := range f.Patterns {
			w.line("\t\t{Prefix: %q, Contains: %q},", p.Prefix, p.Contains)
		}
		w.line("\t}},")
	}
	w.line("}\n")
	w.line(`// FeaturePatterns returns a fresh copy of every feature's patterns, in
// contract order.
func FeaturePatterns() []FeaturePatternSet {
 sets := make([]FeaturePatternSet, len(featurePatterns))
 for i, set := range featurePatterns {
  sets[i] = FeaturePatternSet{ID: set.ID, Patterns: append([]FeaturePattern(nil), set.Patterns...)}
 }
 return sets
}

// FeatureLine normalizes a console line (without its line terminator) for
// matching: it truncates to FeatureMaxLineBytes, keeps the text after the
// last carriage return and drops ANSI CSI sequences (ESC [ parameters,
// intermediates, final byte; a cut sequence to the end).
func FeatureLine(line string) string {
 if len(line) > FeatureMaxLineBytes {
  line = line[:FeatureMaxLineBytes]
 }
 if i := strings.LastIndexByte(line, '\r'); i >= 0 {
  line = line[i+1:]
 }
 if !strings.Contains(line, "\x1b[") {
  return line
 }
 var b strings.Builder
 for i := 0; i < len(line); i++ {
  if line[i] != 0x1b || i+1 >= len(line) || line[i+1] != '[' {
   b.WriteByte(line[i])
   continue
  }
  j := i + 2
  for j < len(line) && line[j] >= 0x30 && line[j] <= 0x3f {
   j++
  }
  for j < len(line) && line[j] >= 0x20 && line[j] <= 0x2f {
   j++
  }
  i = j
 }
 return b.String()
}

// MatchFeature reports whether line (without its line terminator) matches
// a pattern of the feature id after FeatureLine; an unknown id never matches.
func MatchFeature(id, line string) bool {
 line = FeatureLine(line)
 for _, set := range featurePatterns {
  if set.ID != id {
   continue
  }
  for _, p := range set.Patterns {
   if strings.HasPrefix(line, p.Prefix) && strings.Contains(line, p.Contains) {
    return true
   }
  }
 }
 return false
}`)
	return format.Source(w.Bytes())
}
