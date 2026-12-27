package record

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testdata = "../testdata"

// Task: TASK-0617 AC-01. Every mapped route has a fixture with a successful
// answer in each dialect it exists in, and every error row has one.
func TestFixturesCoverTheInventory(t *testing.T) {
	t.Parallel()
	problems, err := Coverage(testdata)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// Task: TASK-0617 AC-01, negative cases of the coverage check.
func TestCoverageFindsGaps(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	put := func(name, body string) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("pelican-1.0.0/C03/account.json", `{"dialect": "pelican-1.0.0", "id": "C03", "case": "account", "request": {"method": "GET", "path": "/api/client/account"}, "response": {"status": 200}}`)
	put("pelican-1.0.0/C02/list.json", `{"dialect": "pelican-1.0.0", "id": "C02", "case": "list", "request": {"method": "GET", "path": "/api/client/account"}, "response": {"status": 200}}`)
	put("pelican-1.0.0/A02/not-found.json", `{"dialect": "pelican-1.0.0", "id": "A02", "case": "not-found", "error_row": "E-made-up", "request": {"method": "GET", "path": "/api/application/users/9"}, "response": {"status": 404}}`)
	problems, err := Coverage(dir)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(problems, "\n")
	for _, want := range []string{
		"pelican-1.0.0/C02/list.json: GET /api/client/account is not a request to C02",
		"pelican-1.0.0: route A02 GET /users/{user} has no fixture with a successful answer",
		"pterodactyl-1.15.3: route C03 GET /account has no fixture",
		"pelican-1.0.0: error row E-validation",
		"unknown error row E-made-up",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing problem %q", want)
		}
	}
	for _, wrong := range []string{"pelican-1.0.0: route C03", "route A12", "pelican-1.0.0: route A19"} {
		if strings.Contains(all, wrong) {
			t.Errorf("unexpected problem %q", wrong)
		}
	}
}

// The inventory has the totals of SPEC-0016 § Route tables.
func TestInventoryTotals(t *testing.T) {
	t.Parallel()
	count := func(prefix string, d Dialect, status ...Status) int {
		n := 0
		for _, r := range Routes {
			if strings.HasPrefix(r.ID, prefix) && r.Dialects.Has(d) && slices.Contains(status, r.Status) {
				n++
			}
		}
		return n
	}
	all := []Status{Mapped, Difference, NotApplicable}
	for _, tt := range []struct {
		name string
		got  int
		want int
	}{
		{"client routes of Pterodactyl", count("C", Pterodactyl, all...), 69},
		{"client routes of Pelican", count("C", Pelican, all...), 69},
		{"application routes of Pterodactyl", count("A", Pterodactyl, all...), 42},
		{"application routes of Pelican", count("A", Pelican, all...), 85},
		{"client routes that are not applicable", count("C", Both, NotApplicable), 13},
		{"application routes that are not applicable", count("A", Both, NotApplicable), 11},
	} {
		if tt.got != tt.want {
			t.Errorf("%s: %d, want %d", tt.name, tt.got, tt.want)
		}
	}
	for _, e := range ErrorRows {
		if (e.Dialects != Both) != (e.None != "") {
			t.Errorf("%s: a row without a dialect needs the reason, a full one has none", e.ID)
		}
	}
}

// Task: TASK-0617 AC-01. The case list itself is consistent: requests fit
// their routes, names are unique, rows exist, and nothing refers to a value
// that no earlier step saves.
func TestCases(t *testing.T) {
	t.Parallel()
	for _, d := range Dialects {
		t.Run(d.String(), func(t *testing.T) {
			t.Parallel()
			saved := map[string]bool{"user_password": true, "db_host_password": true, "totp_secret": true, "key_unknown": true, "key_malformed": true}
			for _, k := range KeyNames() {
				saved["key_"+k], saved["keyid_"+k], saved["keytoken_"+k] = true, true, true
			}
			seen := map[string]bool{}
			for _, s := range slices.Concat(Seed(d), setup(d), Cases(d)) {
				name := s.ID + "/" + s.Case
				if s.Case != "" && seen[name] {
					t.Errorf("%s is recorded twice", name)
				}
				seen[name] = s.Case != ""
				for _, op := range s.Hook {
					needs(t, name, op.Params, saved)
					needs(t, name, op.Args, saved)
					if op.Save != "" {
						saved[op.Save] = true
					}
				}
				path, _, _ := strings.Cut(s.Path, "?")
				if r, ok := RouteByID(s.ID); ok {
					if !r.MatchesRoute(s.Method, path) {
						t.Errorf("%s: %s %s is not a request to the route", name, s.Method, s.Path)
					}
					if !r.Dialects.Has(d) {
						t.Errorf("%s: the route does not exist in %s", name, d)
					}
				}
				vars := map[string]any{}
				for k := range saved {
					vars[k] = k
				}
				if _, err := expand(s.Path, vars); err != nil {
					t.Errorf("%s: %v", name, err)
				}
				if s.Key != "" && !saved["key_"+s.Key] {
					t.Errorf("%s: no key %s", name, s.Key)
				}
				needs(t, name, s.Body, saved)
				if s.Row != "" && !slices.ContainsFunc(ErrorRows, func(e ErrorRow) bool { return e.ID == s.Row && e.Dialects.Has(d) }) {
					t.Errorf("%s: %s does not produce the error row %s", name, d, s.Row)
				}
				for k := range s.Save {
					saved[k] = true
				}
				for _, op := range s.After {
					needs(t, name, op.Params, saved)
				}
			}
		})
	}
}

func needs(t *testing.T, name string, v any, saved map[string]bool) {
	t.Helper()
	switch v := v.(type) {
	case Ref:
		if !saved[string(v)] {
			t.Errorf("%s: %q is not saved before", name, string(v))
		}
	case map[string]any:
		for _, e := range v {
			needs(t, name, e, saved)
		}
	case []any:
		for _, e := range v {
			needs(t, name, e, saved)
		}
	}
}

// Task: TASK-0617 AC-04. Two recordings may differ in the normalized values
// only: another ID, time or measured value passes, another text, type or a
// missing field does not.
func TestCompare(t *testing.T) {
	t.Parallel()
	write := func(body string) string {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "x.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	base := write(`{"response": {"body": {"uuid": "11111111-1111-4111-8111-111111111111", "created_at": "2026-12-27T10:00:00+00:00", "name": "Alpha", "limit": 1, "gone": null}}}`)
	same := write(`{"response": {"body": {"uuid": "21111111-1111-4111-8111-111111111112", "created_at": "2026-12-28T11:00:00+00:00", "name": "Alpha", "limit": 1, "gone": null}}}`)
	diffs, err := Compare(base, same)
	if err != nil || len(diffs) != 0 {
		t.Errorf("Compare = %v, %v; want no difference", diffs, err)
	}
	for name, body := range map[string]string{
		"text":    `{"response": {"body": {"uuid": "x", "created_at": "2026-12-27T10:00:00+00:00", "name": "Beta", "limit": 1, "gone": null}}}`,
		"null":    `{"response": {"body": {"uuid": "11111111-1111-4111-8111-111111111111", "created_at": null, "name": "Alpha", "limit": 1, "gone": null}}}`,
		"missing": `{"response": {"body": {"uuid": "11111111-1111-4111-8111-111111111111", "created_at": "2026-12-27T10:00:00+00:00", "name": "Alpha", "limit": 1}}}`,
	} {
		if diffs, err := Compare(base, write(body)); err != nil || len(diffs) == 0 {
			t.Errorf("%s: Compare = %v, %v; want a difference", name, diffs, err)
		}
	}
	if diffs, err := Compare(base, t.TempDir()); err != nil || len(diffs) != 1 {
		t.Errorf("Compare with an empty recording = %v, %v; want one difference", diffs, err)
	}
	if _, err := Compare(t.TempDir(), base); err == nil {
		t.Error("Compare accepts an empty first recording")
	}
}

// Task: TASK-0617 AC-04. A field that is normalized for one route is
// compared in every other one.
func TestCompareFieldOfARoute(t *testing.T) {
	t.Parallel()
	write := func(route, uptime string) string {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "panel", route), 0o700); err != nil {
			t.Fatal(err)
		}
		body := `{"response": {"body": {"attributes": {"resources": {"uptime": ` + uptime + `}}}}}`
		if err := os.WriteFile(filepath.Join(dir, "panel", route, "x.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	for route, want := range map[string]int{"C20": 0, "C18": 1} {
		if diffs, err := Compare(write(route, "1169"), write(route, "1755")); err != nil || len(diffs) != want {
			t.Errorf("%s: Compare = %v, %v; want %d differences", route, diffs, err, want)
		}
	}
	if diffs, err := Compare(write("C20", "1169"), write("C20", "null")); err != nil || len(diffs) != 1 {
		t.Errorf("Compare with a null = %v, %v; want one difference", diffs, err)
	}
}

// The runner against a small panel: hooks run first, saved values reach the
// next request, a status that was not expected fails the run, and the
// fixture holds the request without losing its number types.
func TestRunner(t *testing.T) {
	t.Parallel()
	var got []string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hook-Token") != "hook" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		got = append(got, "hook")
		_, _ = w.Write([]byte(`[41]`))
	})
	mux.HandleFunc("POST /api/application/users", func(w http.ResponseWriter, r *http.Request) {
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		got = append(got, r.Header.Get("Authorization")+" "+strings.TrimSpace(body.String()))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Powered-By", "test")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"object": "user", "attributes": {"id": 7, "ratio": 1.0}}`))
	})
	mux.HandleFunc("GET /api/application/users/7", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	var log bytes.Buffer
	r := &Runner{
		Dialect: Pelican, Panel: srv.URL, Hook: srv.URL + "/hook", HookToken: "hook", Out: t.TempDir(),
		Client: srv.Client(), Log: &log, Vars: map[string]any{"key_app": "k"},
	}
	err := r.Run(context.Background(), []*Step{
		to("A04", "create", "users", obj{"role": Ref("role")}).before(Op{SQL: "insert", Save: "role"}).save("user", "attributes.id"),
		to("A02", "one", "users/{user}"),
	})
	if err == nil || !strings.Contains(log.String(), "status 418") {
		t.Errorf("err = %v, log = %s; want the unexpected status", err, log.String())
	}
	if want := []string{"hook", `Bearer k {"role":41}`}; !slices.Equal(got, want) {
		t.Errorf("requests = %q, want %q", got, want)
	}
	data, err := os.ReadFile(filepath.Join(r.Out, "pelican-1.0.0", "A04", "create.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Request struct {
			Path string
			Body map[string]any
		}
		Response struct {
			Status  int
			Headers map[string]string
		}
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if f.Request.Path != "/api/application/users" || f.Request.Body["role"] != 41.0 || f.Response.Status != 201 || len(f.Response.Headers) != 1 {
		t.Errorf("fixture = %+v", f)
	}
	if !strings.Contains(string(data), `"ratio": 1.0`) {
		t.Errorf("the number lost its form:\n%s", data)
	}
}

// The stand-in for a transfer target holds an upload open until the source
// closes it, and accepts everything else at once.
func TestTargetNode(t *testing.T) {
	t.Parallel()
	ended := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetNode(w, r)
		if r.Method == http.MethodPost {
			close(ended)
		}
	}))
	defer srv.Close()

	pr, pw := io.Pipe()
	up, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/transfers", pr)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if res, err := srv.Client().Do(up); err == nil {
			_ = res.Body.Close()
		}
	}()
	if _, err := pw.Write([]byte("part of an archive")); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, srv.URL+"/api/transfers/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Errorf("status %d, want 204", res.StatusCode)
	}
	select {
	case <-ended:
		t.Error("the upload ended before the source closed it")
	default:
	}
	_ = pw.CloseWithError(io.ErrUnexpectedEOF)
	<-ended
	<-done
}
