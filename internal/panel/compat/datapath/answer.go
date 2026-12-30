package datapath

import (
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

// maxDepth bounds the JSON of a node, which can be under foreign control
// (S-07).
const maxDepth = 32

// maxRefusal bounds the problem of a node that refuses a call. A longer one is
// cut, so it is no JSON and gives no known reason.
const maxRefusal = 64 << 10

// decode reads an answer into target and closes it.
func decode(answer io.ReadCloser, target any) error {
	defer func() { _ = answer.Close() }()
	raw, err := io.ReadAll(answer)
	if err != nil {
		return err
	}
	if strictjson.Check(raw, strictjson.Limits{MaxDepth: maxDepth}) != nil || json.Unmarshal(raw, target) != nil {
		return errAnswer
	}
	return nil
}

const (
	// maxEntry bounds one entry of an answer that Each reads. The longest name
	// of a file has 255 bytes, up to six times as many in JSON.
	maxEntry = 64 << 10
	// maxMembers bounds what stands beside the entries.
	maxMembers = 16
)

// Each reads the answer to a list and closes it. It gives use every entry of
// the array member, one at a time, and returns the other members. The panel
// holds one entry and the other members, together at most 17 values of 64 KiB,
// however long the list is. An error, also one after many entries, means that
// the list is not whole. A member that the contract requires can still be
// missing in an entry: use checks what it needs.
func Each[T any](answer io.ReadCloser, member string, use func(T) error) (map[string]json.RawMessage, error) {
	defer func() { _ = answer.Close() }()
	d, err := strictjson.NewReader(answer, maxEntry, strictjson.Limits{MaxDepth: maxDepth})
	if err != nil {
		return nil, err
	}
	// failed tells a node that is gone from one that answers nonsense.
	failed := func(err error) error {
		if _, ok := errors.AsType[*strictjson.Error](err); ok || err == nil {
			return errAnswer
		}
		return err
	}
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, failed(err)
	}
	others, found := map[string]json.RawMessage{}, false
	for d.More() {
		name, err := d.Token()
		if err != nil {
			return nil, failed(err)
		}
		if name != member {
			key, ok := name.(string)
			v, err := d.Value()
			if err != nil || !ok || len(others) == maxMembers {
				return nil, failed(err)
			}
			others[key] = v
			continue
		}
		if t, err := d.Token(); err != nil || t != json.Delim('[') {
			return nil, failed(err)
		}
		found = true
		for d.More() {
			raw, err := d.Value()
			if err != nil {
				return nil, failed(err)
			}
			var entry T
			if json.Unmarshal(raw, &entry) != nil {
				return nil, errAnswer
			}
			if err := use(entry); err != nil {
				return nil, err
			}
		}
		if _, err := d.Token(); err != nil {
			return nil, failed(err)
		}
	}
	if _, err := d.Token(); err != nil || !found {
		return nil, failed(err)
	}
	if err := d.End(); err != nil {
		return nil, failed(err)
	}
	return others, nil
}

// errAnswer has no cause, which could quote a value of the server's owner.
var errAnswer = errors.New("datapath: the answer of a node is not what the contract says")

// refusalOf returns the native error for a problem that a node answered with.
// Only a code that the contract names for the endpoint counts, without the
// texts of the node, and a refused field only if the call has it. fault says
// what the panel or the node did wrong; the caller of the API cannot do
// anything about it.
func refusalOf(endpoint datapath.Endpoint, call Call, body io.ReadCloser) (fault string, refusal error) {
	var p daemonapi.Problem
	if err := decode(body, &p); err != nil && !errors.Is(err, errAnswer) {
		return "", err
	} else if err != nil || !slices.Contains(endpoint.Errors, p.Code) {
		return "no known reason", problem.New(apierrors.Internal, "datapath: a node gave no known reason")
	}
	switch p.Code {
	case apierrors.TokenInvalid, apierrors.TokenExpired, apierrors.CrossOriginRejected, apierrors.Internal:
		// Never the 401 of the API: the key of the request works.
		return string(p.Code), problem.New(apierrors.Internal, "datapath: a node answered "+string(p.Code))
	case apierrors.SessionRevoked:
		// The permissions changed after the token was signed. The next
		// request gets the answer for the new ones.
		return "", problem.New(apierrors.AuthorizationUnavailable, "")
	}
	if p.Code != apierrors.ValidationFailed {
		return "", &Refusal{problem.New(p.Code, "")}
	}
	fields := []problem.FieldError{}
	if p.Errors != nil {
		request := document(call)
		for _, f := range *p.Errors {
			if _, known := apierrors.Describe(f.Code); known && has(request, f.Pointer) && len(fields) < maxFields {
				fields = append(fields, problem.Field(f.Pointer, f.Code))
			}
		}
	}
	return "", &Refusal{problem.Validation(fields...)}
}

// maxFields bounds the refused fields of an answer.
const maxFields = 100

// document is what a node can name a field of: the JSON body of a call and
// its query.
func document(call Call) map[string]any {
	out := map[string]any{}
	if raw, err := json.Marshal(call.Body); err == nil && call.Body != nil {
		_ = json.Unmarshal(raw, &out) // a body that is no object has no fields
	}
	for name, values := range call.Query {
		list := make([]any, len(values))
		for i := range values {
			list[i] = values[i]
		}
		out[name] = list
	}
	return out
}

// has reports whether pointer (RFC 6901) leads to a member of document.
func has(document any, pointer string) bool {
	rest, ok := strings.CutPrefix(pointer, "/")
	if !ok {
		return false
	}
	for token := range strings.SplitSeq(rest, "/") {
		switch at := document.(type) {
		case map[string]any:
			if document, ok = at[strings.NewReplacer("~1", "/", "~0", "~").Replace(token)]; !ok {
				return false
			}
		case []any:
			i, err := strconv.Atoi(token)
			if err != nil || i < 0 || i >= len(at) || strconv.Itoa(i) != token {
				return false
			}
			document = at[i]
		default:
			return false
		}
	}
	return true
}
