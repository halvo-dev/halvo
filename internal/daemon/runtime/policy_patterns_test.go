package runtime

import (
	"strconv"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// The started detection and the conditions of a spec share one bound, and a
// pattern that stands there again counts once (S-07).
// Task: TASK-0566 AC-02
func TestPatternsOfASpecAreBoundedTogether(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	costly := func(i int) string { return "(?i)[" + strings.Repeat(`\pL`, 220) + strconv.Itoa(i) + "]" }
	for _, c := range []struct {
		name                string
		started, conditions int
		distinct, refused   bool
	}{
		{"one pattern in every place", 8, 100, false, false},
		{"four patterns", 1, 3, true, false},
		{"five patterns", 1, 4, true, true},
		{"only started patterns", 5, 1, true, true},
	} {
		s := validSpec()
		n := 0
		next := func() string {
			if c.distinct {
				n++
			}
			return costly(n)
		}
		for range c.started {
			s.Started.Regexes = append(s.Started.Regexes, next())
		}
		f := &daemonv1.ConfigFile{Path: "a.yml", Parser: daemonv1.ConfigParser_CONFIG_PARSER_YAML}
		for range c.conditions {
			f.Edits = append(f.Edits, &daemonv1.ConfigEdit{Key: "k", Value: "v", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_AUTO, WhenCurrentMatches: new(next())})
		}
		s.ConfigFiles = []*daemonv1.ConfigFile{f}
		if err := policy.Validate(s); (err != nil) != c.refused || err != nil && Code(err) != "validation_failed" {
			t.Errorf("%s: %v, want refused %v", c.name, err, c.refused)
		}
	}
}
