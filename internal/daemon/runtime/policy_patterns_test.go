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

// The panel's limit of one pattern holds for a spec that is new on this node. A
// pattern that the held spec has already stays valid, so that a server of an
// egg from before the limit goes on (S-07).
// Task: TASK-0662 AC-02
func TestValidateNewKeepsHeldPatterns(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	spec := func(pattern string) *daemonv1.ServerSpec {
		s := validSpec()
		s.Started.Regexes = []string{pattern}
		return s
	}
	large, other, small := strings.Repeat("x{0,1000}", 7), strings.Repeat("y{0,1000}", 7), strings.Repeat("x{0,1000}", 6)
	for _, c := range []struct {
		name       string
		next, held *daemonv1.ServerSpec
		refused    bool
	}{
		{"within the limit", spec(small), nil, false},
		{"no held spec", spec(large), nil, true},
		{"another held pattern", spec(large), spec(other), true},
		{"the held pattern", spec(large), spec(large), false},
		{"not valid in itself", spec("("), spec("("), true},
	} {
		if err := policy.ValidateNew(c.next, c.held); (err != nil) != c.refused || err != nil && Code(err) != "validation_failed" {
			t.Errorf("%s: %v, want refused %v", c.name, err, c.refused)
		}
	}
	if err := policy.Validate(spec(large)); err != nil {
		t.Errorf("a held spec: %v", err)
	}
}
