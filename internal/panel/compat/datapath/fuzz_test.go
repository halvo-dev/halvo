package datapath_test

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	contract "github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// FuzzRefusal: whatever a node answers with, the error of the call has a code
// that the contract names for the endpoint, or one of the panel, and no text
// of the node.
//
// Task: TASK-0527 AC-07 (S-07, T-A08)
func FuzzRefusal(f *testing.F) {
	f.Add(uint8(0), []byte(`{"code":"not_found","detail":"a detail of the node"}`))
	f.Add(uint8(3), []byte(`{"code":"validation_failed","errors":[{"pointer":"/path","code":"validation_failed"}]}`))
	f.Add(uint8(5), []byte(`{"code":"session_revoked"}`))
	f.Add(uint8(7), []byte(`{"code":"unauthorized","errors":null}`))
	f.Add(uint8(9), []byte(strings.Repeat(`{"errors":[`, 40)))
	endpoints := contract.Endpoints()
	f.Fuzz(func(t *testing.T, index uint8, body []byte) {
		endpoint := endpoints[int(index)%len(endpoints)]
		_, err := datapath.RefusalOf(endpoint, datapath.Call{Body: map[string]any{"path": "/a"}}, io.NopCloser(bytes.NewReader(body)))
		code := problem.CodeOf(err)
		if err == nil || code == apierrors.TokenInvalid || code == apierrors.TokenExpired || code == apierrors.SessionRevoked ||
			code != apierrors.Internal && code != apierrors.AuthorizationUnavailable && !slices.Contains(endpoint.Errors, code) {
			t.Fatalf("%s: %q is %v", endpoint.OperationID, body, err)
		}
		if strings.Contains(err.Error(), "a detail of the node") {
			t.Fatalf("%v", err)
		}
		var p *problem.Error
		if errors.As(err, &p) {
			for _, f := range p.Fields {
				if _, known := apierrors.Describe(f.Code); !known || f.Pointer != "/path" {
					t.Fatalf("%q names the field %+v", body, f)
				}
			}
		}
	})
}
