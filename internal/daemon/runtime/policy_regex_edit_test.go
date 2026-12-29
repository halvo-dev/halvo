package runtime

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/egg/configfile"
)

// A spec with a condition that the daemon cannot evaluate is refused, never
// run without the condition.
// Task: TASK-0566 AC-02
func TestConfigEditConditionPolicy(t *testing.T) {
	for name, c := range map[string]struct {
		equals, matches *string
		refused         bool
	}{
		"none":            {nil, nil, false},
		"literal":         {proto.String("regex:("), nil, false},
		"pattern":         {nil, proto.String(`^127\.`), false},
		"empty pattern":   {nil, proto.String(""), true},
		"invalid pattern": {nil, proto.String("("), true},
		"backreference":   {nil, proto.String(`(a)\1`), true},
		"longest pattern": {nil, proto.String(strings.Repeat("a", 1024)), false},
		"too long":        {nil, proto.String(strings.Repeat("a", 1025)), true},
		"too complex":     {nil, proto.String(`(x{100}){100}`), true},
		"not utf-8":       {nil, proto.String("\xff"), true},
		"both conditions": {proto.String("a"), proto.String("a"), true},
		"both, one empty": {proto.String(""), proto.String("a"), true},
	} {
		for _, parser := range []daemonv1.ConfigParser{daemonv1.ConfigParser_CONFIG_PARSER_JSON, daemonv1.ConfigParser_CONFIG_PARSER_PROPERTIES} {
			err := validateConfigFiles(&daemonv1.ServerSpec{ConfigFiles: []*daemonv1.ConfigFile{{Path: "config", Parser: parser,
				Edits: []*daemonv1.ConfigEdit{{Key: "a", Value: "1", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_AUTO,
					WhenCurrentEquals: c.equals, WhenCurrentMatches: c.matches}}}}}, &configfile.Patterns{})
			if (err != nil) != c.refused || err != nil && Code(err) != "validation_failed" {
				t.Errorf("%s with %s: %v, want refused %v", name, parser, err, c.refused)
			}
		}
	}
}
