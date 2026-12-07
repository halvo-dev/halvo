package runtime

import (
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/egg/configfile"
)

// SPEC-0014 D58: ConfigParser INI/XML/TOML map to TASK-0134's editors and
// are no longer unknown; their keys are checked by the editors' rules.
func TestConfigParserINIXMLTOMLMapped(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	for parser, want := range map[daemonv1.ConfigParser]configfile.Parser{
		daemonv1.ConfigParser_CONFIG_PARSER_INI:  configfile.INI,
		daemonv1.ConfigParser_CONFIG_PARSER_XML:  configfile.XML,
		daemonv1.ConfigParser_CONFIG_PARSER_TOML: configfile.TOML,
	} {
		got, ok := ConfigParser(parser)
		if !ok || got != want || UnknownConfigParser(parser) {
			t.Fatalf("%v: %v %v", parser, got, ok)
		}
		s := validSpec()
		s.ConfigFiles = []*daemonv1.ConfigFile{{Path: "config/x", Parser: parser, Edits: []*daemonv1.ConfigEdit{{Key: "section.key", Value: "v", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_STRING}}}}
		if err := policy.Validate(s); err != nil {
			t.Fatalf("%v refused: %v", parser, err)
		}
	}
	if !UnknownConfigParser(99) {
		t.Fatal("a newer value is still unknown")
	}
}

// SPEC-0014 D15, D36: the file denylist is bounded (≤ 256 patterns of
// 1–512 bytes without NUL or line breaks) or the spec is refused.
func TestPolicyFileDenylistBounds(t *testing.T) {
	policy := testPolicy("halvo/test-server:m1")
	ok := validSpec()
	ok.FileDenylist = []string{"secret.yml", "!keep.yml", "**/*.key", "private/"}
	if err := policy.Validate(ok); err != nil {
		t.Fatal(err)
	}
	many := make([]string, 257)
	for i := range many {
		many[i] = "p"
	}
	for name, list := range map[string][]string{
		"too many": many, "too long": {strings.Repeat("a", 513)}, "nul": {"a\x00b"}, "newline": {"a\nb"},
	} {
		s := validSpec()
		s.FileDenylist = list
		if Code(policy.Validate(s)) != "validation_failed" {
			t.Errorf("%s accepted", name)
		}
	}
}
