package permcatalog_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/permcatalog"
)

// entry is one catalog item as the contract names its members.
type entry struct {
	Key           string   `json:"key"`
	Group         string   `json:"group"`
	Action        string   `json:"action"`
	Scope         string   `json:"scope"`
	DescriptionEN string   `json:"description_en"`
	DescriptionDE string   `json:"description_de"`
	GrantableTo   []string `json:"grantable_to"`
	Implies       []string `json:"implies"`
	NodeScoped    bool     `json:"node_scoped"`
}

// The endpoint returns exactly the generated catalog: every key once, in
// catalog order, with every member, and empty lists as [] instead of null.
// Task: TASK-0540 AC-01
func TestListPermissionsIsTheGeneratedCatalog(t *testing.T) {
	want := []entry{}
	for _, key := range permissions.All() {
		d, ok := permissions.Describe(key)
		if !ok {
			t.Fatalf("no description of %s", key)
		}
		e := entry{Key: string(key), Group: d.Group, Action: d.Action, Scope: string(d.Scope), DescriptionEN: d.DescriptionEN,
			DescriptionDE: d.DescriptionDE, GrantableTo: []string{}, Implies: []string{}, NodeScoped: d.NodeScoped}
		for _, g := range d.GrantableTo {
			e.GrantableTo = append(e.GrantableTo, string(g))
		}
		for _, i := range d.Implies {
			e.Implies = append(e.Implies, string(i))
		}
		want = append(want, e)
	}
	if len(want) == 0 {
		t.Fatal("the generated catalog is empty")
	}

	rec := httptest.NewRecorder()
	permcatalog.New().ListPermissions(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/client/permissions", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	var got struct {
		Permissions []entry `json:"permissions"`
	}
	dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Permissions, want) {
		t.Fatalf("the endpoint differs from gen/permissions:\n got %+v\nwant %+v", got.Permissions, want)
	}
}
