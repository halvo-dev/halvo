package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/daemonapi"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/fs"
)

// The real ext4/SFTP reserve test lives in datadir's root suite; this part
// verifies the File API's response boundary for the same wrapped fs error.
// AC: SPEC-0004 AC-11
func TestDiskReserveMapsToFileAPIProblem(t *testing.T) {
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/servers/test/fs/content?path=upload", nil)
	w := httptest.NewRecorder()
	f := &Files{}
	f.fsError(&request{w: w, r: r, ctx: r.Context()}, fmt.Errorf("/private/host/data: %w", fs.ErrNoSpace))
	var problem daemonapi.Problem
	if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusInsufficientStorage || problem.Code != apierrors.DiskReserveExceeded || w.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatal("wrong reserve response", w.Code, w.Header(), problem)
	}
	if strings.Contains(w.Body.String(), "/private/host/data") {
		t.Fatal("reserve response disclosed a host path")
	}
}
