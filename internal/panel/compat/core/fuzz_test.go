package core_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
)

// FuzzDispatch: a request on the shared paths with a bearer in the form of a
// compatible key never gets to the native API, any other request always does,
// and a key that no panel has opens nothing.
//
// Task: TASK-0527 AC-07 (T-A06)
func FuzzDispatch(f *testing.F) {
	for key := range compatKeys {
		f.Add("GET", "/api/client/account", "Bearer "+key, "")
		f.Add("POST", "/api/application/users/", "bearer\t"+key[:12], "Bearer x")
	}
	f.Add("GET", "/api/clients", "Bearer ptlc_", "")
	f.Add("DELETE", "/api/client/servers/%2e%2e/databases/1?x=ptlc_", "Basic ptlc_", "Bearer  papp_")
	f.Add("OPTIONS", "//api/application//nodes", "", "Bearer ptla_\x00")
	api := newFront(f)
	f.Fuzz(func(t *testing.T, method, target, first, second string) {
		r, err := http.NewRequestWithContext(t.Context(), method, target, nil)
		if err != nil || r.URL.Host != "" {
			t.Skip()
		}
		r.RemoteAddr = "192.0.2.1:1234"
		compatible := false
		for _, value := range []string{first, second} {
			if value == "" {
				continue
			}
			r.Header.Add("Authorization", value)
			// The rule once more, independent of the code: case, blanks, prefix.
			fields := strings.FieldsFunc(value, func(c rune) bool { return c == ' ' || c == '\t' })
			if len(fields) > 1 && strings.EqualFold(fields[0], "Bearer") {
				compatible = compatible || slices.Contains([]string{"ptlc_", "ptla_", "pacc_", "papp_"}, fields[1][:min(5, len(fields[1]))])
			}
		}
		path := r.URL.Path + "/"
		compatible = compatible && (strings.HasPrefix(path, "/api/client/") || strings.HasPrefix(path, "/api/application/"))
		w := coretest.NewRecorder()
		*api.native = native{}
		api.handler.ServeHTTP(w, r)
		if (api.native.r == nil) != compatible {
			t.Fatalf("%s %q with %q and %q: native %v", method, target, first, second, api.native.r != nil)
		}
		if !compatible {
			return
		}
		var body compat.ErrorList
		if err := json.Unmarshal(w.Body.Bytes(), &body); method != http.MethodHead && (err != nil || len(body.Errors) != 1) || w.Code < 400 || w.Code == http.StatusInternalServerError {
			t.Fatalf("%s %q: %d %s", method, target, w.Code, w.Body)
		}
	})
}

// FuzzRequest: whatever the query and the body of a request that is allowed
// are, the answer is a refusal in the upstream shape or the handler gets
// values within the limits of D20 to D22.
//
// Task: TASK-0527 AC-07 (S-07)
func FuzzRequest(f *testing.F) {
	front, w, cfg := newWorld(f)
	var routes []compat.Route
	var got *core.Call
	var body any
	for _, route := range compat.Routes() {
		if route.Mapping == compat.NotApplicable {
			continue
		}
		routes = append(routes, route)
		cfg.Handlers[route.ID] = func(_ context.Context, call *core.Call) (core.Reply, error) {
			got = call
			if call.Route.Request != nil {
				body = newRequest(call)
				return core.Reply{}, orPending(core.DecodeInto(call, body))
			}
			return core.Reply{}, core.NotImplemented()
		}
	}
	api, err := core.New(*cfg)
	if err != nil {
		f.Fatal(err)
	}
	at := func(id string) uint8 {
		return uint8(slices.IndexFunc(routes, func(r compat.Route) bool { return r.ID == id })) //nolint:gosec // fewer than 256 routes
	}
	if len(routes) > 255 {
		f.Fatal("too many routes")
	}
	f.Add(at("A01"), false, "page=2&per_page=500&filter[email]=a,b&sort=-id&include=servers.allocations,x", uint8(0), []byte(nil))
	f.Add(at("A10"), true, "memory=1&disk=2&tags[]=a&tags[3]=b&page=99999999999999999999", uint8(0), []byte(nil))
	f.Add(at("A30"), false, "", uint8(0), []byte(`{"name":"a","user":"1","limits":{"memory":1e3},"environment":{"A":null},"allocation":{"additional":{"0":1}}}`))
	f.Add(at("A30"), true, "", uint8(1), []byte("name=a&limits[memory]=1&environment[A]=&allocation[additional][]=1&x[y][z][]=1"))
	f.Add(at("C23"), true, "", uint8(0), []byte(`{"signal":" kill"}`))
	f.Add(at("C38"), false, "", uint8(1), []byte("root=/&files[0][file]=a&files[0][mode]=755"))
	f.Add(at("C33"), false, "file=%2Fa", uint8(2), []byte("content"))
	f.Fuzz(func(t *testing.T, index uint8, pelican bool, query string, media uint8, content []byte) {
		route := routes[int(index)%len(routes)]
		dialect := compat.Pterodactyl
		if pelican && route.Dialects.Has(compat.Pelican) || !route.Dialects.Has(compat.Pterodactyl) {
			dialect = compat.Pelican
		}
		method, path, key := requestOf(route)
		path, _, _ = strings.Cut(path, "?")
		kind := auth.KeyApplication
		if strings.HasPrefix(path, "/api/client") {
			kind = auth.KeyAccount
		}
		if dialect == compat.Pelican {
			key = map[auth.KeyKind]string{auth.KeyAccount: "pacc_", auth.KeyApplication: "papp_"}[kind] + keyChars
		}
		w.Hold(kind, permissions.All()...)
		r := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(content))
		r.URL.RawQuery = query
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", []string{jsonType, formType, "text/plain"}[media%3])
		got, body = nil, nil
		res := coretest.NewRecorder()
		api.Wrap(front.native).ServeHTTP(res, r)
		var answer compat.ErrorList
		if err := json.Unmarshal(res.Body.Bytes(), &answer); err != nil || len(answer.Errors) == 0 || len(answer.Errors) > 100 {
			t.Fatalf("%s: %d %.300s", route.ID, res.Code, res.Body)
		}
		switch res.Code {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity, http.StatusNotImplemented:
		default:
			t.Fatalf("%s: %d %.300s", route.ID, res.Code, res.Body)
		}
		if got == nil {
			return
		}
		// What the handler got is within the limits.
		q := got.Query
		smallest, largest := 0, 0
		for _, p := range route.Parameters {
			if p.Name == "per_page" && p.Dialects.Has(dialect) {
				smallest, largest = int(*p.Min), int(*p.Max)
			}
		}
		if q.Page < 1 || q.Page > 1<<31 || q.PerPage < smallest || q.PerPage > largest || len(q.Sort) > 1000 || len(query) > 8<<10 {
			t.Fatalf("%s: %+v", route.ID, q)
		}
		for name := range q.Filters {
			if !slices.ContainsFunc(route.Parameters, func(p compat.Parameter) bool { return p.Name == "filter["+name+"]" && p.Dialects.Has(dialect) }) {
				t.Fatalf("%s: filter %q", route.ID, name)
			}
		}
		for _, key := range q.Sort {
			if !slices.ContainsFunc(route.Parameters, func(p compat.Parameter) bool { return p.Name == "sort" && slices.Contains(p.Enum, key.Name) }) {
				t.Fatalf("%s: sort %q", route.ID, key.Name)
			}
		}
	})
}
