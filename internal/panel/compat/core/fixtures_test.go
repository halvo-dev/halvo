package core_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// The API answers the requests that were recorded with the original panels
// (TASK-0617) as they did. The recordings have the keys of an object in
// alphabetical order, so two bodies are compared as values.

// Every body that an original panel accepted is accepted, and the fields that
// the contract knows fit the type of the route.
//
// Task: TASK-0527 AC-04 (D22)
func TestRecordedRequestsAreAccepted(t *testing.T) {
	t.Parallel()
	n := 0
	for _, f := range coretest.Fixtures(t) {
		if f.Response.Status >= 300 {
			continue
		}
		called := false
		res := f.Replay(t, func(_ context.Context, call *core.Call) (core.Reply, error) {
			called = true
			if call.Route.Request != nil {
				n++
				return core.Reply{}, orPending(core.DecodeInto(call, newRequest(call)))
			}
			return core.Reply{}, core.NotImplemented()
		}, nil)
		if mapped := isMapped(f.ID); called != mapped || mapped && res.Code != http.StatusNotImplemented {
			t.Errorf("%s: %d %s", f.Name(), res.Code, res.Body)
		}
	}
	if n < 100 {
		t.Errorf("only %d bodies", n)
	}
}

func orPending(err error) error {
	if err != nil {
		return err
	}
	return core.NotImplemented()
}

func isMapped(id string) bool {
	return slices.ContainsFunc(compat.Routes(), func(r compat.Route) bool { return r.ID == id && r.Mapping != compat.NotApplicable })
}

// An answer without a body has the recorded status and no media type, and a
// text is passed on with the recorded one.
//
// Task: TASK-0527 AC-04 (D18)
func TestRecordedAnswersWithoutJSON(t *testing.T) {
	t.Parallel()
	empty, texts := 0, 0
	for _, f := range coretest.Fixtures(t) {
		if !isMapped(f.ID) || f.Response.Status >= 300 {
			continue
		}
		switch text := f.Response.BodyText; {
		case text != nil:
			texts++
			f.Recorded(t, f.Replay(t, func(context.Context, *core.Call) (core.Reply, error) {
				return core.Reply{Raw: &core.Raw{MediaType: f.Response.Headers["content-type"], Length: int64(len(*text)), Body: strings.NewReader(*text)}}, nil
			}, nil))
		case f.Response.Body == nil:
			empty++
			f.Recorded(t, f.Replay(t, func(context.Context, *core.Call) (core.Reply, error) { return core.Reply{}, nil }, nil))
		}
	}
	if empty < 60 || texts != 3 {
		t.Errorf("%d empty answers and %d texts", empty, texts)
	}
}

// The description of a page is the recorded one, with its links: 114 lists of
// both panels with their default sizes, other pages, filters and orders.
//
// Task: TASK-0527 AC-04 (D21)
func TestRecordedPages(t *testing.T) {
	t.Parallel()
	n, links := 0, 0
	for _, f := range coretest.Fixtures(t) {
		body, _ := f.Response.Body.(map[string]any)
		meta, _ := body["meta"].(map[string]any)
		want, ok := meta["pagination"].(map[string]any)
		if !ok {
			continue
		}
		n++
		if len(want["links"].(map[string]any)) > 0 {
			links++
		}
		var got compat.PaginationMeta
		var page []int64
		res := f.Replay(t, func(ctx context.Context, call *core.Call) (_ core.Reply, err error) {
			items := make([]int64, int(want["total"].(float64)))
			for i := range items {
				items[i] = int64(len(items) - i)
			}
			keys := map[string]func(a, b int64) int{}
			for _, k := range call.Query.Sort {
				keys[k.Name] = func(int64, int64) int { return 0 }
			}
			if page, got, err = core.Paginate(ctx, call, items, func(i int64) int64 { return i }, keys); err != nil {
				return core.Reply{}, err
			}
			return core.Reply{}, core.NotImplemented()
		}, nil)
		if res.Code != http.StatusNotImplemented {
			t.Errorf("%s: %d %s", f.Name(), res.Code, res.Body)
			continue
		}
		raw, err := compat.Encode(f.Dialect(), got)
		if err != nil {
			t.Fatal(err)
		}
		var encoded map[string]any
		if err := json.Unmarshal(raw, &encoded); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(encoded["pagination"], any(want)) {
			t.Errorf("%s: %s, want %v", f.Name(), raw, want)
		}
		if first := int64((want["current_page"].(float64)-1)*want["per_page"].(float64)) + 1; len(page) > 0 && (page[0] != first || page[len(page)-1] != first+int64(len(page))-1) {
			t.Errorf("%s: the page has the numbers %d to %d", f.Name(), page[0], page[len(page)-1])
		}
	}
	if n != 114 || links < 30 {
		t.Errorf("%d lists, %d with links", n, links)
	}
}

// differs are the recorded refusals that Halvo answers in another way.
var differs = map[string]string{
	"pterodactyl A01/no-key": "without a key the native API answers", "pelican A01/no-key": "without a key the native API answers",
	"pterodactyl C18/not-found": "one answer for a server that is not there and one of somebody else (T-A07)", "pelican C18/not-found": "one answer for a server that is not there and one of somebody else (T-A07)",
	"pelican A06/api-created-role": "a fault of the panel", "pelican A76/api-created-role": "a fault of the panel",
	"pterodactyl A25/include-transfer": "a fault of the panel", "pterodactyl A25/transferring-include": "a fault of the panel",
	"pterodactyl A15/has-servers": "the route is closed to every key", "pelican A15/has-servers": "the route is closed to every key",
	// The rows of the contract that say differs (TASK-0526).
	"pelican A09/internal-error": "one code for every fault", "pterodactyl A09/internal-error": "one code for every fault",
	"pelican A35/not-transferring": "no body", "pelican A36/daemon-offline": "the answer of Pterodactyl", "pelican C23/daemon-offline": "the answer of Pterodactyl",
	"pelican C28/daemon-offline": "the answer of Pterodactyl", "pelican C29/not-found": "404 for a file that is not there", "pterodactyl C29/not-found": "404 for a file that is not there",
	"pterodactyl C33/too-large": "no body",
}

// states are the texts of the states in which a server answers nothing.
var states = map[string]func(*servers.Server){
	"This server is currently suspended": func(s *servers.Server) { s.SuspendedAt = new(time.Now()) },
	"The node of this server":            func(s *servers.Server) { s.NodeMaintenance = true },
	"This server has not yet completed":  func(s *servers.Server) { s.InstallState = servers.InstallRunning },
	"This server is currently restoring": func(s *servers.Server) { s.RestoreState = new("running") },
	"This server is currently being":     func(s *servers.Server) { s.Transferring = true },
}

var placeholder = regexp.MustCompile(`\\\{([a-z]+)\\\}`)

// nativeErrors are the errors with which a native service causes the recorded
// answer, by the error table. Several of them can.
func nativeErrors(f fixture, detail string) []error {
	var out []error
	for _, row := range compat.ErrorRows() {
		answer := row.Pterodactyl
		if f.Dialect() == compat.Pelican {
			answer = row.Pelican
		}
		text := regexp.MustCompile("^" + placeholder.ReplaceAllString(regexp.QuoteMeta(answer.Detail), "(?P<$1>.+)") + "$")
		match := text.FindStringSubmatch(detail)
		if match == nil || answer.Status != f.Response.Status || answer.Detail == "" || len(row.Routes) > 0 && !slices.Contains(row.Routes, f.ID) {
			continue
		}
		values := reflect.New(reflect.TypeFor[compat.ErrorValues]()).Elem()
		for i, name := range text.SubexpNames() {
			if name != "" {
				values.FieldByNameFunc(func(field string) bool { return strings.EqualFold(field, name) }).SetString(match[i])
			}
		}
		out = append(out, core.Fail(problem.New(row.Native[0], ""), row.Condition, values.Interface().(compat.ErrorValues)))
	}
	return out
}

// Every recorded refusal is answered in the same way: those that the API
// decides by the same request, and those of the native services by the error
// that they return.
//
// Task: TASK-0527 AC-04 (D23, D24)
func TestRecordedRefusals(t *testing.T) {
	t.Parallel()
	used := map[string]bool{}
	byRequest, byService := 0, 0
	for _, f := range coretest.Fixtures(t) {
		if f.Response.Status < 400 {
			continue
		}
		if differs[f.Name()] != "" {
			used[f.Name()] = true
			continue
		}
		detail := f.Response.Body.(map[string]any)["errors"].([]any)[0].(map[string]any)["detail"].(string)
		byRequest++
		switch f.ErrorRow {
		case "E-validation":
			f.Recorded(t, f.Replay(t, decodeRecorded, nil))
			continue
		case "E-malformed-json", "E-unknown-filter", "E-unknown-sort", "E-method-not-allowed", "E-not-found-route":
			f.Recorded(t, f.Replay(t, coretest.Pending, nil))
			continue
		case "E-unauthenticated":
			f.Recorded(t, f.Replay(t, coretest.Pending, func(w *world) { w.KeyErr = auth.ErrKeyInvalid }))
			continue
		case "E-two-factor-required":
			f.Recorded(t, f.Replay(t, coretest.Pending, func(w *world) { w.KeyErr = auth.ErrMfaRequired }))
			continue
		case "E-ip-denied":
			address := regexp.MustCompile(`\((.+)\)`).FindStringSubmatch(detail)[1]
			f.Recorded(t, f.Replay(t, coretest.Pending, func(w *world) { w.Client, w.KeyErr = netip.MustParseAddr(address), auth.ErrKeyIPDenied }))
			continue
		case "E-wrong-key-kind":
			f.Recorded(t, f.Replay(t, coretest.Pending, func(w *world) {
				w.Key.Kind = map[auth.KeyKind]auth.KeyKind{auth.KeyAccount: auth.KeyApplication, auth.KeyApplication: auth.KeyAccount}[w.Key.Kind]
			}))
			continue
		}
		if f.Response.Status == http.StatusConflict {
			for text, set := range states {
				if strings.HasPrefix(detail, text) {
					f.Recorded(t, f.Replay(t, coretest.Pending, func(w *world) { set(&w.Server) }))
				}
			}
			continue
		}
		if f.Case == "of-another-user" {
			f.Recorded(t, f.Replay(t, coretest.Pending, func(w *world) { w.Server.ID = "srv_other" }))
			continue
		}
		byRequest--
		byService++
		causes := nativeErrors(f, detail)
		if len(causes) == 0 {
			t.Errorf("%s: %d %s has no native error", f.Name(), f.Response.Status, detail)
		}
		for _, cause := range causes {
			f.Recorded(t, f.Replay(t, func(context.Context, *core.Call) (core.Reply, error) { return core.Reply{}, cause }, nil))
		}
	}
	for name := range differs {
		if !used[name] {
			t.Errorf("there is no refusal %s", name)
		}
	}
	if byRequest < 50 || byService < 40 {
		t.Errorf("%d refusals by the request and %d by a service", byRequest, byService)
	}
}

// decodeRecorded refuses what the handlers of the recorded requests refuse: a
// name that is taken, and a server without an allocation.
func decodeRecorded(_ context.Context, call *core.Call) (core.Reply, error) {
	var err error
	required := func(field string) core.Invalid {
		return core.Invalid{Field: field, Rule: "required", Detail: "The " + field + " field is required."}
	}
	switch call.Route.ID {
	case "A04":
		_, err = core.Decode(call, func(u compat.UserRequest) (out []core.Invalid) {
			if u.Username.Value == "owner" {
				out = append(out, core.Invalid{Field: "username", Rule: "unique", Detail: "The username has already been taken."})
			}
			if u.Email.Value == "owner@example.com" {
				out = append(out, core.Invalid{Field: "email", Rule: "unique", Detail: "The email has already been taken."})
			}
			return out
		})
	case "A30":
		_, err = core.Decode(call, func(s compat.ServerRequest) (out []core.Invalid) {
			if !s.Deploy.Set && !s.Allocation.Value.Default.Set {
				out = append(out, required("allocation.default"))
			}
			return out
		})
	case "C23":
		_, err = core.Decode[compat.PowerRequest](call)
	case "C42":
		_, err = core.Decode[compat.ScheduleRequest](call)
	}
	return core.Reply{}, orPending(err)
}

// The relationships of an answer are the recorded ones: asked for, there by
// default, and withheld from a key.
//
// Task: TASK-0527 AC-04 (D18, D20)
func TestRecordedIncludes(t *testing.T) {
	t.Parallel()
	databases := coretest.FixtureOf(t, "pterodactyl C24/include-password")
	answer := func(ctx context.Context, call *core.Call) (core.Reply, error) {
		password, err := core.Relate(ctx, call.Query.Include, "password", func(context.Context, core.Includes) (compat.DatabasePasswordItem, error) {
			return compat.DatabasePasswordItem{Attributes: compat.DatabasePassword{Password: compat.NewSecret("REDACTED_PASSWORD")}}, nil
		})
		if err != nil {
			return core.Reply{}, err
		}
		d := compat.ClientDatabase{IDPterodactyl: "1ENxPNJn", Host: compat.DatabaseAddress{Address: "db.example.com", Port: 3306}, Name: "s1_world",
			Username: "u1_JPe5yTURND", ConnectionsFrom: "%", MaxConnections: new(int64(0))}
		if password != nil {
			d.Relationships = &compat.ClientDatabaseRelationships{Password: password}
		}
		return core.Reply{Body: compat.ClientDatabaseList{Data: []compat.ClientDatabaseItem{{Attributes: d}}}}, nil
	}
	databases.Recorded(t, databases.Replay(t, answer, nil))
	relationships := func(res *httptest.ResponseRecorder) any {
		t.Helper()
		var body struct {
			Data []struct{ Attributes map[string]any }
		}
		if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || res.Code != http.StatusOK || len(body.Data) != 1 {
			t.Fatalf("%d %s", res.Code, res.Body)
		}
		return body.Data[0].Attributes["relationships"]
	}
	withheld := databases.Replay(t, answer, func(w *world) {
		w.Hold(auth.KeyAccount, coretest.Without(permissions.ServerScope, permissions.ServerDatabasesViewPassword)...)
		w.Key.User = auth.User{ID: "usr_root", RootAdmin: true}
	})
	if got := relationships(withheld); !reflect.DeepEqual(got, map[string]any{"password": map[string]any{"object": "null_resource", "attributes": nil}}) {
		t.Errorf("a key without the permission sees %v", got)
	}
	databases.Request.Query = ""
	if got := relationships(databases.Replay(t, answer, nil)); got != nil {
		t.Errorf("nobody asked for %v", got)
	}

	schedules := coretest.FixtureOf(t, "pelican C41/list")
	at := func(text string) time.Time {
		parsed, err := time.Parse(time.RFC3339, text)
		if err != nil {
			t.Fatal(err)
		}
		return parsed.In(time.FixedZone("", 7200)) // every time is told in UTC
	}
	schedules.Recorded(t, schedules.Replay(t, func(ctx context.Context, call *core.Call) (core.Reply, error) {
		tasks, err := core.Relate(ctx, call.Query.Include, "tasks", func(context.Context, core.Includes) (compat.ScheduleTaskList, error) {
			return compat.ScheduleTaskList{Data: []compat.ScheduleTaskItem{
				{Attributes: compat.ScheduleTask{ID: 1, SequenceID: 1, Action: "power", Payload: "restart", TimeOffset: 5, CreatedAt: at("2026-12-27T17:37:30Z"), UpdatedAt: at("2026-12-27T17:37:31Z")}},
				{Attributes: compat.ScheduleTask{ID: 2, SequenceID: 2, Action: "backup", Payload: "*.log", TimeOffset: 60, ContinueOnFailure: true, CreatedAt: at("2026-12-27T17:37:30Z"), UpdatedAt: at("2026-12-27T17:37:30Z")}},
			}}, nil
		})
		if err != nil {
			return core.Reply{}, err
		}
		return core.Reply{Body: compat.ScheduleList{Data: []compat.ScheduleItem{{Attributes: compat.Schedule{ID: 1, Name: "Nightly",
			Cron:     compat.ScheduleCron{DayOfMonth: "*", DayOfWeek: "*", Hour: "4", Minute: "30", Month: "*"},
			IsActive: true, NextRunAt: new(at("2026-12-28T04:30:00Z")), CreatedAt: at("2026-12-27T17:37:29Z"), UpdatedAt: at("2026-12-27T17:37:31Z"),
			Relationships: compat.ScheduleRelationships{Tasks: *tasks.Value}}}}}}, nil
	}, nil))
}
