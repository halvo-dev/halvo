package nodelink

import (
	"errors"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"google.golang.org/protobuf/proto"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
)

// linkCode is the code of contracts/errors.yaml in a NodeLink error.
func linkCode(t *testing.T, err error) string {
	t.Helper()
	var link *connect.Error
	if !errors.As(err, &link) || len(link.Details()) != 1 {
		t.Fatalf("no NodeLink error: %v", err)
	}
	detail, err := connectproto.UnmarshalErrorDetail(link.Details()[0])
	if err != nil {
		t.Fatal(err)
	}
	return detail.(*daemonv1.ErrorDetail).GetCode()
}

// A pattern condition and a file name with placeholders reach a v1.13 node
// unchanged. An older node never gets the server without them: it would write
// another value or another file.
//
// Task: TASK-0566 AC-02
func TestConfigEditsOfV113ReachOnlyV113(t *testing.T) {
	negotiateV113(t)
	for name, file := range map[string]*daemonv1.ConfigFile{
		"when_current_matches": {Path: "config.yml", Parser: daemonv1.ConfigParser_CONFIG_PARSER_YAML,
			Edits: []*daemonv1.ConfigEdit{{Key: "address", Value: "0.0.0.0", WhenCurrentMatches: proto.String("^127\\.")}}},
		"path_template": {Path: "{{var.WORLD}}.yml", PathTemplate: true, Parser: daemonv1.ConfigParser_CONFIG_PARSER_YAML,
			Edits: []*daemonv1.ConfigEdit{{Key: "address", Value: "0.0.0.0"}}},
	} {
		msg := &daemonv1.GetServerResponse{Server: &daemonv1.ServerSpec{ServerId: "srv_x", ConfigFiles: []*daemonv1.ConfigFile{file}}}
		original := proto.CloneOf(msg)
		for _, version := range SupportedContractVersions {
			got, ok := ForContract(msg, version)
			if version == infra.DeleteFilesContractVersion {
				if !ok || !proto.Equal(got, original) {
					t.Errorf("%s: a %s node got %v, %v; want the server unchanged", name, version, got, ok)
				}
				continue
			}
			if ok || got != nil {
				t.Errorf("%s: a %s node got %v", name, version, got)
			}
			if err := settingsUnavailable(msg, version); linkCode(t, err) != string(apierrors.FeatureUnavailable) {
				t.Errorf("%s: a %s node is told %v, want feature_unavailable", name, version, err)
			}
		}
		if !proto.Equal(msg, original) {
			t.Errorf("%s: ForContract changed its input", name)
		}
	}
}
