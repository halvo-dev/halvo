package link

import (
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/version"
)

// SPEC-0012 D16: an UpdateDaemon refused by the dispatcher still carries
// its outcome; a foreign run ID is never echoed.
func TestUpdateDaemonFailureHasOutcome(t *testing.T) {
	run := ids.New(ids.UpdateRun)
	for value, want := range map[string]string{run: run, "upd_<script>": ""} {
		c := &daemonv1.Command{CommandId: ids.New(ids.Command), Action: &daemonv1.Command_UpdateDaemon{UpdateDaemon: &daemonv1.UpdateDaemon{RunId: value}}}
		r := commandFailure(c, runtime.Failure("server_busy")).GetCommandResult()
		installed := strings.TrimPrefix(version.Version, "v")
		if r.GetErrorCode() != "server_busy" || r.GetUpdateDaemon() == nil || r.GetUpdateDaemon().GetRunId() != want ||
			r.GetUpdateDaemon().GetFromVersion() != installed || r.GetUpdateDaemon().GetToVersion() != installed {
			t.Fatal(r)
		}
	}
}
