package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// SPEC-0004 D89 (TASK-0049 follow-up): a writer that waited for the repair
// gate answers 409 server_busy with Retry-After, no longer
// file_operation_timeout.
func TestRepairGateAnswersServerBusy(t *testing.T) {
	code, retry := fsCode(fs.ErrBusy)
	if code != apierrors.ServerBusy || retry != "10" {
		t.Fatal(code, retry)
	}
}

// SPEC-0005 D47 (2), D73: the File API of a server whose root is retired
// answers 409 server_deleting.
func TestRetiredRootAnswersServerDeleting(t *testing.T) {
	h := newFilesHarness(t)
	h.start()
	h.roots.err = runtime.Failure("server_deleting")
	res, body := h.do(http.MethodGet, "/entries?path=.", readToken(h), nil)
	var problem struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(body, &problem)
	if res.StatusCode != http.StatusConflict || problem.Type == "" || !strings.Contains(problem.Type, string(apierrors.ServerDeleting)) {
		t.Fatal(res.StatusCode, string(body))
	}
}
