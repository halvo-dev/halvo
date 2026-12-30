package application

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/webhooks"
)

// The cases of the contract for masked values, without a database: what a
// request is for the native API, or which fields it refuses.
//
// Task: TASK-0528 AC-04
func TestWebhookMaskedVectors(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "test", "compat", "vectors", "webhook-masked.json"))
	if err != nil {
		t.Fatal(err)
	}
	type shown struct {
		Endpoint string            `json:"endpoint"`
		Headers  map[string]string `json:"headers"`
	}
	var vectors struct {
		Answers []struct {
			Name           string
			Stored, Answer shown
		}
		Cases []struct {
			Name, Operation, Answer string
			Request                 json.RawMessage
			Native                  map[string]any
			Problems                []string
		}
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	stored := map[string]*webhooks.Webhook{}
	for _, a := range vectors.Answers {
		endpoint, err := webhooks.ParseEndpoint(a.Stored.Endpoint, false, false)
		if err != nil || endpoint.Display() != a.Answer.Endpoint {
			t.Errorf("%s: endpoint %s: %v", a.Name, endpoint.Display(), err)
		}
		w := &webhooks.Webhook{EndpointDisplay: a.Answer.Endpoint}
		for _, name := range keys(a.Stored.Headers) {
			w.Headers = append(w.Headers, webhooks.HeaderInfo{Name: name, HasValue: true})
		}
		stored[a.Name] = w
	}
	if len(vectors.Cases) < 20 {
		t.Fatalf("%d cases", len(vectors.Cases))
	}
	for _, c := range vectors.Cases {
		if c.Name == "new endpoint" {
			continue // the native service refuses it, see TestAttackWebhookNewOrigin
		}
		var in compat.WebhookUpdateRequest
		if err := json.Unmarshal(c.Request, &in); err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if c.Operation == "update" && stored[c.Answer] == nil || c.Operation != "update" && c.Operation != "create" {
			t.Fatalf("%s: operation %s, answer %s", c.Name, c.Operation, c.Answer)
		}
		native, _, invalid := webhookInput(in, stored[c.Answer])
		var problems []string
		for _, field := range invalid {
			problems = append(problems, field.Field)
		}
		if !reflect.DeepEqual(problems, c.Problems) {
			t.Errorf("%s: refused %v, want %v", c.Name, problems, c.Problems)
		}
		if len(problems) > 0 {
			continue
		}
		got := map[string]any{}
		if endpoint, ok := native["endpoint"]; ok {
			got["endpoint"] = endpoint
		}
		switch headers := native["headers"].(type) {
		case []any: // of a new webhook
			set := map[string]any{}
			for _, h := range headers {
				header := maps.Clone(h.(jsonbody.Object)) //nolint:forcetypeassert // of webhookHeaders
				name := header["name"].(string)           //nolint:forcetypeassert // of webhookHeaders
				delete(header, "name")
				set[name] = header
			}
			got["headers"] = set
		case jsonbody.Object:
			got["headers"] = headers
		}
		data, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var plain map[string]any
		if err := json.Unmarshal(data, &plain); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(plain, c.Native) {
			t.Errorf("%s: native %s, want %v", c.Name, data, c.Native)
		}
	}
}

// What an answer shows of a payload is no change when it comes back.
//
// Task: TASK-0528 AC-04
func TestWebhookPayload(t *testing.T) {
	t.Parallel()
	object, list := `{"content":"<@1> {{event}}","n":1}`, `["a"]`
	for _, tt := range []struct {
		stored *string
		sent   string
		want   any
		set    bool
	}{
		{nil, `null`, nil, false},
		{&object, `{"content":"<@1> {{event}}","n":1}`, nil, false},
		{&list, `null`, nil, false},
		{&object, `null`, nil, true},
		{&object, `{"content":"<b>"}`, `{"content":"<b>"}`, true},
		{&list, `{"n":2}`, `{"n":2}`, true},
	} {
		var in compat.WebhookUpdateRequest
		if err := json.Unmarshal([]byte(`{"payload":`+tt.sent+`}`), &in); err != nil {
			t.Fatal(err)
		}
		native, _, invalid := webhookInput(in, &webhooks.Webhook{PayloadTemplate: tt.stored})
		if got, set := native["payload_template"]; got != tt.want || set != tt.set || len(invalid) > 0 {
			t.Errorf("%s: %v %v %v, want %v %v", tt.sent, got, set, invalid, tt.want, tt.set)
		}
	}
}

// The texts of a set of cores and of a port range.
//
// Task: TASK-0528 AC-02 (D32, S-07)
func TestServerNumbers(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]int32{"": 0, "0": 1, "0,1,3": 3, "0-3": 4, "0-3,2-5,7": 7, "1,1": 1, "0-1023": 1024,
		strings.Repeat("0,", 1023) + "0": 1, strings.Repeat("0,", 1024) + "0": -1, // 1,024 parts are the most
		"-1": -1, "1-": -1, "3-1": -1, "1,,2": -1, ",": -1, "0-1024": -1, "0-99999999999999999999": -1, "a": -1, " 1": -1} {
		got, ok := coresOf(text)
		if ok != (want >= 0) || ok && got != want {
			t.Errorf("cores %q: %d %v, want %d", text, got, ok, want)
		}
	}
	for text, want := range map[string]int32{"25565": 1, "25565-25570": 6, "1024-65535": 64512,
		"": -1, "80": -1, "25565-": -1, "-25565": -1, "25570-25565": -1, "25565-65536": -1, "a-b": -1, "25565-25566-25567": -1, "+25565": -1} {
		got, ok := portsOf(text)
		if ok != (want >= 0) || ok && got.End-got.Start+1 != want {
			t.Errorf("ports %q: %+v %v, want %d", text, got, ok, want)
		}
	}
	if got := invalidFormat("external_id"); got != (core.Invalid{Field: "external_id", Rule: "regex", Detail: "The external id format is invalid."}) {
		t.Errorf("%+v", got)
	}
}
