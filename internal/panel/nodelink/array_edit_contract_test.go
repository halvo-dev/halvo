package nodelink

import (
	"testing"

	"google.golang.org/protobuf/proto"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
)

// A node before v1.13 reads `list[0]` as the name of a property, so it never
// gets such an edit. The parsers without arrays use brackets as plain text.
//
// Task: TASK-0566 AC-02
func TestArrayEditsReachOnlyV113(t *testing.T) {
	negotiateV113(t)
	for _, c := range []struct {
		parser daemonv1.ConfigParser
		key    string
		array  bool
	}{
		{daemonv1.ConfigParser_CONFIG_PARSER_JSON, "servers[0].host", true},
		{daemonv1.ConfigParser_CONFIG_PARSER_YAML, "servers[]", true},
		{daemonv1.ConfigParser_CONFIG_PARSER_TOML, "servers[1]", true},
		{daemonv1.ConfigParser_CONFIG_PARSER_YAML, `servers\[0\]`, true},
		{daemonv1.ConfigParser_CONFIG_PARSER_YAML, "servers.host", false},
		{daemonv1.ConfigParser_CONFIG_PARSER_FILE, "servers[0]", false},
		{daemonv1.ConfigParser_CONFIG_PARSER_PROPERTIES, "servers[0]", false},
		{daemonv1.ConfigParser_CONFIG_PARSER_INI, "servers[0]", false},
	} {
		msg := &daemonv1.GetServerResponse{Server: &daemonv1.ServerSpec{ServerId: "srv_x", ConfigFiles: []*daemonv1.ConfigFile{
			{Path: "config", Parser: c.parser, Edits: []*daemonv1.ConfigEdit{{Key: "name", Value: "a"}, {Key: c.key, Value: "b"}}}}}}
		for _, version := range SupportedContractVersions {
			got, ok := ForContract(msg, version)
			want := !c.array || version == infra.DeleteFilesContractVersion
			if ok != want || ok && !proto.Equal(got, msg) {
				t.Errorf("%s %q on %s = %v, %v; want %v", c.parser, c.key, version, got, ok, want)
			}
			if want {
				continue
			}
			if err := settingsUnavailable(msg, version); linkCode(t, err) != string(apierrors.FeatureUnavailable) {
				t.Errorf("%s %q on %s: %v, want feature_unavailable", c.parser, c.key, version, err)
			}
		}
	}
}
