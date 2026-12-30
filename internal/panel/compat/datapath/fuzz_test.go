package datapath_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/daemonapi"
	contract "github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

// FuzzRefusal: whatever a node answers with, the error of the call has a code
// that the contract names for the endpoint, or one of the panel, and no text
// of the node. Read as a list, the body gives the entries that a reader of the
// whole document finds, or an error.
//
// Task: TASK-0527 AC-07 (S-07, T-A08)
// Task: TASK-0698 AC-01 (S-07)
func FuzzRefusal(f *testing.F) {
	f.Add(uint8(0), []byte(`{"code":"not_found","detail":"a detail of the node"}`))
	f.Add(uint8(3), []byte(`{"code":"validation_failed","errors":[{"pointer":"/path","code":"validation_failed"}]}`))
	f.Add(uint8(5), []byte(`{"code":"session_revoked"}`))
	f.Add(uint8(7), []byte(`{"code":"unauthorized","errors":null}`))
	f.Add(uint8(9), []byte(strings.Repeat(`{"errors":[`, 40)))
	f.Add(uint8(0), []byte(`{"path":".","entries":[{"name":"a","size":1},{"name":"b"}],"truncated":true}`))
	f.Add(uint8(0), []byte(`{"entries":[{"name":"a"}],"entries":[]}`))
	f.Add(uint8(0), []byte(`{"entries":[{"name":"a"}]} x`))
	f.Add(uint8(0), []byte(`{"entries":[null,{}],"ENTRIES":1}`))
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

		got, want := []daemonapi.Entry{}, []daemonapi.Entry{}
		_, listErr := datapath.Each(io.NopCloser(bytes.NewReader(body)), "entries", func(e daemonapi.Entry) error { got = append(got, e); return nil })
		if whole := entriesOf(body, &want); whole != (listErr == nil) || whole && !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: %v (%v), want %v (%v)", body, got, listErr, want, whole)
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

// entriesOf reads the whole document. It says no where Each has a bound that
// the document exceeds.
func entriesOf(body []byte, out *[]daemonapi.Entry) bool {
	var members map[string]json.RawMessage
	if strictjson.Check(body, strictjson.Limits{MaxDepth: 32}) != nil || json.Unmarshal(body, &members) != nil || members["entries"] == nil || len(members) > 17 {
		return false
	}
	raw := members["entries"]
	return raw[0] == '[' && json.Unmarshal(raw, out) == nil
}
