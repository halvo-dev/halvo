package http_test

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// An admin keeps a list of advertised addresses per node: replaced as a
// whole, stored in canonical form and in the given order, kept by null and
// absence, removed by an empty list, recorded once per change and never sent
// to the node.
//
// Task: TASK-0580 AC-01
func TestNodeAdvertisedIPs(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	node, other := p.EnrollNode("node"), p.EnrollNode("other")
	path := "/api/application/nodes/" + node.NodeID
	do := func(method, path string, body map[string]any) paneltest.Response {
		request := paneltest.Request{Method: method, Path: path, Cookie: admin}
		if body != nil {
			request.Body = body
		}
		return p.Do(request)
	}
	patch := func(fields map[string]any) paneltest.Response {
		body := map[string]any{"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil}
		for k, v := range fields {
			body[k] = v
		}
		return do(http.MethodPatch, path, body)
	}
	want := func(what string, res paneltest.Response, ips ...string) {
		t.Helper()
		if res.Status != http.StatusOK {
			t.Fatalf("%s: %d %s", what, res.Status, res.Body)
		}
		var out struct {
			IPs *[]string `json:"advertised_ips"`
		}
		res.JSON(t, &out)
		if out.IPs == nil || !slices.Equal(*out.IPs, ips) {
			t.Fatalf("%s: %s, want advertised_ips %q", what, res.Body, ips)
		}
	}
	revision := func() (rev int64) {
		t.Helper()
		if err := p.Pool.QueryRow(t.Context(), `SELECT settings_revision FROM infra.nodes WHERE id = $1`, node.NodeID).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	before := revision()
	want("a new node", do(http.MethodGet, path, nil))
	want("set", patch(map[string]any{"advertised_ips": []string{"203.0.113.7", "2001:DB8:0::7", "10.0.0.1"}}), "203.0.113.7", "2001:db8::7", "10.0.0.1")
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.Prop("changed", []string{"advertised_ips"}))
	want("read", do(http.MethodGet, path, nil), "203.0.113.7", "2001:db8::7", "10.0.0.1")
	want("the other node", do(http.MethodGet, "/api/application/nodes/"+other.NodeID, nil))
	want("the same list", patch(map[string]any{"advertised_ips": []string{"203.0.113.7", "2001:db8::7", "10.0.0.1"}}), "203.0.113.7", "2001:db8::7", "10.0.0.1")
	if n := len(activitytest.Events(t, p.Pool, genactivity.AdminNodeUpdate)); n != 1 {
		t.Fatalf("%d update events, want 1: an unchanged list records nothing", n)
	}
	want("null", patch(map[string]any{"advertised_ips": nil, "description": "Rack 7"}), "203.0.113.7", "2001:db8::7", "10.0.0.1")
	want("absent", patch(map[string]any{"description": "Rack 8"}), "203.0.113.7", "2001:db8::7", "10.0.0.1")
	want("with another field", patch(map[string]any{"advertised_ips": []string{"203.0.113.8"}, "description": "Rack 9"}), "203.0.113.8")
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.Prop("changed", []string{"description", "advertised_ips"}))

	many := func(n int) []string {
		var out []string
		for i := range n {
			out = append(out, "10.0.0."+strconv.Itoa(i+1))
		}
		return out
	}
	want("32 addresses", patch(map[string]any{"advertised_ips": many(32)}), many(32)...)
	for name, tc := range map[string]struct {
		value   any
		pointer string
	}{
		"33 addresses": {many(33), "/advertised_ips"},
		"no list":      {"203.0.113.7", "/advertised_ips"},
		"no string":    {[]any{"203.0.113.7", 7}, "/advertised_ips/1"},
		"null inside":  {[]any{nil}, "/advertised_ips/0"},
		"host name":    {[]string{"node.example.test"}, "/advertised_ips/0"},
		"wildcard":     {[]string{"0.0.0.0"}, "/advertised_ips/0"},
		"loopback":     {[]string{"203.0.113.7", "::1"}, "/advertised_ips/1"},
		"link-local":   {[]string{"169.254.169.254"}, "/advertised_ips/0"},
		"multicast":    {[]string{"ff02::1"}, "/advertised_ips/0"},
		"twice":        {[]string{"2001:db8::7", "2001:DB8:0::7"}, "/advertised_ips/1"},
	} {
		res := patch(map[string]any{"advertised_ips": tc.value, "description": "not saved"})
		if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"`+tc.pointer+`"`) {
			t.Errorf("%s: %d %s, want 422 for %s", name, res.Status, res.Body, tc.pointer)
		}
	}
	want("after refused updates", do(http.MethodGet, path, nil), many(32)...)
	if res := patch(map[string]any{"advertised_ips": nil}); res.Status != http.StatusUnprocessableEntity {
		t.Errorf("an update without a value: %d %s", res.Status, res.Body)
	}
	if res := do(http.MethodPost, "/api/application/nodes", map[string]any{"name": "new", "public_url": "http://127.0.0.1:8443", "advertised_ips": []string{"203.0.113.7"}}); res.Status != http.StatusUnprocessableEntity {
		t.Errorf("a create with advertised_ips: %d %s; the contract has no such field", res.Status, res.Body)
	}
	want("empty list", patch(map[string]any{"advertised_ips": []string{}}))
	if got := revision(); got != before {
		t.Fatalf("settings revision %d → %d; the addresses are not sent to the node", before, got)
	}
}
