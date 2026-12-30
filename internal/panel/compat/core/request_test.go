package core_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

const (
	jsonType = "application/json"
	formType = "application/x-www-form-urlencoded"
)

// ask is a request on a route with a key that holds everything.
type ask struct {
	t      testing.TB
	route  string
	path   string // instead of the one of the route
	query  string
	media  string
	body   io.Reader
	kind   compat.Dialect
	limit  int // of the answer
	change func(*front, *world)
}

// answer sends the request to an API whose handler of the route is handler.
func (a ask) answer(handler core.HandlerFunc) *httptest.ResponseRecorder {
	a.t.Helper()
	api, r := a.request(handler)
	res := coretest.NewRecorder()
	api.ServeHTTP(res, r)
	return res.ResponseRecorder
}

// request returns the API and the request that answer sends to it.
func (a ask) request(handler core.HandlerFunc) (http.Handler, *http.Request) {
	a.t.Helper()
	f, w, cfg := newWorld(a.t)
	if handler != nil {
		cfg.Handlers[a.route] = handler
	}
	cfg.MaxAnswerBytes = a.limit
	api, err := core.New(*cfg)
	if err != nil {
		a.t.Fatal(err)
	}
	f.handler = api.Wrap(f.native)
	routes := compat.Routes()
	method, path, key := requestOf(routes[slices.IndexFunc(routes, func(r compat.Route) bool { return r.ID == a.route })])
	if a.kind == compat.Pelican {
		key = map[string]string{"ptla_": "papp_", "ptlc_": "pacc_", "papp_": "papp_", "pacc_": "pacc_"}[key[:5]] + keyChars
	}
	w.Hold(map[bool]auth.KeyKind{true: auth.KeyAccount, false: auth.KeyApplication}[strings.HasPrefix(path, "/api/client")], permissions.All()...)
	if a.change != nil {
		a.change(f, w)
	}
	if a.path != "" {
		path = a.path
	}
	r := httptest.NewRequestWithContext(a.t.Context(), method, path, a.body)
	r.URL.RawQuery = a.query
	r.Header.Set("Authorization", "Bearer "+key)
	if a.media != "" {
		r.Header.Set("Content-Type", a.media)
	}
	return f.handler, r
}

// decoded sends a body to a route and returns what its handler decodes.
func decoded[T any](t testing.TB, route, media, body string, kind compat.Dialect) (T, *httptest.ResponseRecorder) {
	t.Helper()
	var got T
	res := ask{t: t, route: route, media: media, body: strings.NewReader(body), kind: kind}.answer(func(_ context.Context, call *core.Call) (_ core.Reply, err error) {
		got, err = core.Decode[T](call)
		return core.Reply{}, orPending(err)
	})
	return got, res
}

// A body has the same meaning as JSON and as a form, with the loose types of a
// client in PHP: numbers and truth values as texts, lists with gaps, and spaces
// around a text. An empty text is null, and a field that the dialect does not
// know is no field.
//
// Task: TASK-0527 AC-04 (D22)
func TestLooseBodies(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]struct{ media, text string }{
		"JSON": {jsonType, `{"name":" web ","description":"","user":"7","egg":3.0,"docker_image":"img","startup":"run","oom_disabled":"1","skip_scripts":0,
			"environment":{"A":" x ","B":"","C":12,"D":true},"limits":{"memory":"1024","swap":-1,"disk":2048,"io":500,"cpu":"0","threads":null},
			"feature_limits":{"databases":null,"backups":"2"},"allocation":{"default":"5","additional":{"3":"8","1":7}},"deploy":[],"oom_killer":"ignored","nobody":"knows"}`},
		"JSON of an API": {"application/vnd.api+json; charset=utf-8", `{"name":"web","description":null,"user":7,"egg":3,"docker_image":"img","startup":"run","oom_disabled":true,"skip_scripts":false,
			"environment":{"A":"x","B":null,"C":12,"D":true},"limits":{"memory":1024,"swap":-1,"disk":2048,"io":500,"cpu":0,"threads":""},
			"feature_limits":{"databases":"","backups":2},"allocation":{"default":5,"additional":[7,8]},"deploy":{}}`},
		"form": {formType + "; charset=UTF-8", "name=+web+&description=&user=7&egg=3&docker_image=img&startup=run&oom_disabled=1&skip_scripts=0" +
			"&environment[A]=x&environment[B]=&environment%5BC%5D=12&environment[D]=true&limits[memory]=1024&limits[swap]=-1&limits[disk]=2048&limits[io]=500&limits[cpu]=0&limits[threads]=" +
			"&feature_limits[databases]=&feature_limits[backups]=2&allocation[default]=5&allocation[additional][]=7&allocation[additional][]=8&nobody=knows&limits[nobody]=knows"},
	} {
		got, res := decoded[compat.ServerRequest](t, "A30", body.media, body.text, compat.Pterodactyl)
		if res.Code != http.StatusNotImplemented {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
			continue
		}
		additional := got.Allocation.Value.Additional.Value
		env := got.Environment.Value
		if got.Name.Value != "web" || !got.Description.Null || got.User.Value != 7 || got.Egg.Value != 3 || !got.OOMDisabled.Value || !got.SkipScripts.Set || got.SkipScripts.Value ||
			got.OOMKiller.Set || got.ExternalID.Set || got.Limits.Value.Memory.Value != 1024 || got.Limits.Value.Swap.Value != -1 || !got.Limits.Value.CPU.Set || !got.Limits.Value.Threads.Null ||
			!got.FeatureLimits.Value.Databases.Null || got.FeatureLimits.Value.Backups.Value != 2 || got.FeatureLimits.Value.Allocations.Set || !slices.Equal(additional, []int64{7, 8}) ||
			env["A"] != "x" || env["B"] != nil || fmt.Sprint(env["C"]) != "12" || fmt.Sprint(env["D"]) != "true" || len(env) != 4 {
			t.Errorf("%s: %+v", name, got)
		}
	}

	// The spaces of a password count, and nothing prints it.
	user, res := decoded[compat.UserRequest](t, "A04", formType, "email=a@example.test&username=a&first_name=A&last_name=B&password=%20two%20words%20", compat.Pterodactyl)
	if res.Code != http.StatusNotImplemented || user.Password.Value.Reveal() != " two words " || strings.Contains(fmt.Sprintf("%v %+v %#v", user, user, user), "words") {
		t.Errorf("%d: %+v", res.Code, user)
	}
	// A mode of a file is a text or a number.
	mode, res := decoded[compat.FilesModeRequest](t, "C38", jsonType, `{"root":"/","files":[{"file":"a","mode":755},{"file":"b","mode":"0644"}]}`, compat.Pelican)
	if files := mode.Files.Value; res.Code != http.StatusNotImplemented || len(files) != 2 || files[0].Mode.Value != "755" || files[1].Mode.Value != "0644" {
		t.Errorf("%d: %+v", res.Code, mode)
	}
}

// Each rule of the contract refuses a field with its name and a text.
//
// Task: TASK-0527 AC-04 (D22, D23)
func TestBrokenRules(t *testing.T) {
	t.Parallel()
	refused := func(res *httptest.ResponseRecorder) string {
		t.Helper()
		if res.Code != http.StatusUnprocessableEntity {
			return strconv.Itoa(res.Code) + res.Body.String()
		}
		return strings.Join(fieldsOf(t, res), "; ")
	}
	_, server := decoded[compat.ServerRequest](t, "A30", jsonType, `{"name":["x"],"user":"seven","egg":1.5,"docker_image":true,"startup":null,"oom_disabled":"yes",
		"environment":"A=1","limits":{"memory":-1,"swap":-2,"disk":"0x10","io":1001,"cpu":"NaN","threads":"all"},"feature_limits":[1],"allocation":{"additional":[1,"b",null]}}`, compat.Pterodactyl)
	if got, want := refused(server), "name string The name must be a string.; user integer The user must be an integer.; egg integer The egg must be an integer.; "+
		"docker_image string The docker image must be a string.; startup required The startup field is required.; environment array The environment must be an array.; "+
		"oom_disabled boolean The oom disabled field must be true or false.; limits.memory min The limits.memory must be at least 0.; limits.swap min The limits.swap must be at least -1.; "+
		"limits.disk integer The limits.disk must be an integer.; limits.io max The limits.io must not be greater than 1000.; limits.cpu integer The limits.cpu must be an integer.; "+
		"limits.threads regex The limits.threads format is invalid.; feature_limits array The feature limits must be an array.; "+
		"allocation.additional.1 integer The allocation.additional.1 must be an integer.; allocation.additional.2 integer The allocation.additional.2 must be an integer."; got != want {
		t.Errorf("server:\n%s\nwant\n%s", got, want)
	}
	for name, tc := range map[string]struct{ route, body, want string }{
		"a short text":           {"C25", `{"database":"ab","remote":"%"}`, "database min The database must be at least 3 characters."},
		"a long text":            {"C70", `{"name":"` + strings.Repeat("ü", 192) + `"}`, "name max The name must not be greater than 191 characters."},
		"a text of the length":   {"C70", `{"name":"` + strings.Repeat("ü", 191) + `"}`, "501"},
		"an empty list":          {"C36", `{"root":"/","files":[]}`, "files required The files field is required."},
		"a text as a list":       {"C36", `{"root":"/","files":"a"}`, "files array The files must be an array."},
		"an object as a list":    {"C36", `{"root":"/","files":{"a":"b"}}`, "files array The files must be an array."},
		"no member of a file":    {"C31", `{"root":"/","files":[{"from":"a"},"b"]}`, "files.0.to required The files.0.to field is required.; files.1 array The files.1 must be an array."},
		"a file mode":            {"C38", `{"root":"/","files":[{"file":"a","mode":"999"}]}`, "files.0.mode regex The files.0.mode format is invalid."},
		"an address":             {"C39", `{"url":"file:///etc/passwd","directory":"/"}`, "url url The url format is invalid."},
		"a field that is absent": {"C31", `{"files":[{"from":"a","to":"b"}]}`, "root present The root field must be present."},
	} {
		res := ask{t: t, route: tc.route, media: jsonType, body: strings.NewReader(tc.body)}.answer(func(_ context.Context, call *core.Call) (core.Reply, error) {
			return core.Reply{}, orPending(core.DecodeInto(call, newRequest(call)))
		})
		if got := refused(res); got != tc.want && !strings.HasPrefix(got, tc.want+"{") {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
	// The name of a header is a text of the request, not a format.
	header := ask{t: t, route: "A91", kind: compat.Pelican, media: jsonType, body: strings.NewReader(`{"endpoint":"https://a.example.test","name":"a","events":["server.created"],"headers":{"X-100%d-%s":{},"X-{}":{}}}`)}.answer(func(_ context.Context, call *core.Call) (core.Reply, error) {
		return core.Reply{}, orPending(core.DecodeInto(call, newRequest(call)))
	})
	if got, want := refused(header), "headers.X-100%d-%s string The headers.X-100%d-%s must be a string.; headers.X-{} string The headers.X-{} must be a string."; got != want {
		t.Errorf("header: %s, want %s", got, want)
	}
	// One answer never has more than 100 entries, however long the list is.
	_, res := decoded[compat.FilesDeleteRequest](t, "C36", jsonType, `{"root":"/","files":[`+strings.Repeat("[],", 5000)+`[]]}`, compat.Pterodactyl)
	if got := fieldsOf(t, res); len(got) != 100 {
		t.Errorf("%d entries", len(got))
	}
}

// Beyond the limits a body and a query are refused in the upstream shape
// before the handler runs, and within them they are not.
//
// Task: TASK-0527 AC-07, negative case 2 (D22, S-07)
// Task: TASK-0733 AC-01 (S-07)
func TestRequestLimits(t *testing.T) {
	t.Parallel()
	nested := func(depth int) string {
		return `{"root":"/","files":["a"],"x":` + strings.Repeat("[", depth-1) + strings.Repeat("]", depth-1) + "}"
	}
	keys := func(n int) string {
		var b strings.Builder
		b.WriteString(`{"root":"/","files":["a"]`)
		for i := range n - 2 {
			fmt.Fprintf(&b, `,"k%d":{}`, i)
		}
		return b.String() + "}"
	}
	// values is a list of n elements next to three other values.
	values := func(n int, element string) string {
		return `{"root":"/","files":["a"],"x":[` + element + strings.Repeat(","+element, n-1) + "]}"
	}
	brackets := func(depth int) string { return "root=/&files[]=a&x" + strings.Repeat("[a]", depth-1) + "=1" }
	pairs := func(n int) string { return "root=/&files[]=a" + strings.Repeat("&x[]=1", n-2) }
	padded := func(size int) string { return `{"root":"/","files":["a"]` + strings.Repeat(" ", size-26) + "}" }
	for name, tc := range map[string]struct {
		media, body string
		status      int
	}{
		"32 levels":               {jsonType, nested(32), 501},
		"33 levels":               {jsonType, nested(33), 400},
		"1000 keys":               {jsonType, keys(1000), 501},
		"1001 keys":               {jsonType, keys(1001), 400},
		"10000 values":            {jsonType, values(9996, "1"), 501},
		"10001 values":            {jsonType, values(9997, "1"), 400},
		"10001 empty lists":       {jsonType, values(9997, "[]"), 400},
		"32 brackets of a form":   {formType, brackets(32), 501},
		"33 brackets of a form":   {formType, brackets(33), 400},
		"1000 fields of a form":   {formType, pairs(1000), 501},
		"1001 fields of a form":   {formType, pairs(1001), 400},
		"1 MiB":                   {jsonType, padded(1 << 20), 501},
		"more than 1 MiB":         {jsonType, padded(1<<20 + 1), 413},
		"a list":                  {jsonType, `[1]`, 400},
		"a text":                  {jsonType, `"a"`, 400},
		"two values":              {jsonType, `{} {}`, 400},
		"a member twice":          {jsonType, `{"root":"/","root":"/etc"}`, 400},
		"half a character":        {jsonType, `{"root":"\ud800"}`, 400},
		"another media type":      {"text/xml", `<root/>`, 400},
		"no media type":           {"", `{"root":"/"}`, 400},
		"a file with form fields": {"multipart/form-data; boundary=x", "--x--", 400},
	} {
		called := false
		res := ask{t: t, route: "C36", media: tc.media, body: strings.NewReader(tc.body)}.answer(func(_ context.Context, call *core.Call) (core.Reply, error) {
			called = true
			_, err := core.Decode[compat.FilesDeleteRequest](call)
			return core.Reply{}, orPending(err)
		})
		if res.Code != tc.status || called != (tc.status == 501) {
			t.Errorf("%s: %d %.200s", name, res.Code, res.Body)
		}
		if code, _, _ := errorOf(t, res); tc.status == 400 && code != "BadRequestHttpException" || tc.status == 413 && code != "PostTooLargeException" {
			t.Errorf("%s: %s", name, code)
		}
	}
	// An empty body is one without fields.
	if _, res := decoded[compat.FilesDeleteRequest](t, "C36", "", "", compat.Pterodactyl); res.Code != http.StatusUnprocessableEntity {
		t.Errorf("no body: %d %s", res.Code, res.Body)
	}
	// A file may be larger, up to the limit of the editor.
	for size, status := range map[int]int{4 << 20: 501, 4<<20 + 1: 413} {
		res := ask{t: t, route: "C33", query: "file=/a", media: "text/plain", body: strings.NewReader(strings.Repeat("a", size))}.answer(func(_ context.Context, call *core.Call) (core.Reply, error) {
			_, err := io.Copy(io.Discard, call.RawBody)
			return core.Reply{}, orPending(err)
		})
		if res.Code != status {
			t.Errorf("a file of %d bytes: %d %s", size, res.Code, res.Body)
		}
	}
	names := func(n int) string { return strings.Repeat("servers,", n-1) + "servers" }
	for query, status := range map[string]int{
		"x=" + strings.Repeat("a", 8190): 501, "x=" + strings.Repeat("a", 8191): 400,
		strings.Repeat("a&", 1000): 501, strings.Repeat("a&", 1001): 400,
		"include=" + names(10): 501, "include=" + names(11): 400, "include[]=" + strings.Repeat("a&include[]=", 10) + "a": 400, "include=,,,,,,,,,,,,servers": 501,
		"include=servers.node": 501, "include=servers.node.location": 400, "include=a.b.c": 400,
		"include=" + strings.Repeat("a", 64): 501, "include=" + strings.Repeat("a", 65): 400,
		"include=servers%00": 400, "include=servers;drop": 400, "include=servers/../roles": 400, "include=serverß": 400, "include=.servers": 400, "include=servers.": 400,
		"include[a][b]=servers": 400, "include[0]=servers&include[1]=nope": 501,
		"filter[email][x]=a": 400, "filter=a": 501, "filter[]=a": 400,
	} {
		called := false
		res := ask{t: t, route: "A01", query: query}.answer(func(context.Context, *core.Call) (core.Reply, error) {
			called = true
			return core.Reply{}, core.NotImplemented()
		})
		if code, _, _ := errorOf(t, res); res.Code != status || called != (status == 501) || status == 400 && code != "BadRequestHttpException" && code != "InvalidFilterQuery" {
			t.Errorf("%.60s: %d %.200s", query, res.Code, res.Body)
		}
	}
}

// The size of a page is brought within its bounds and a page that is none is
// the first; the other parameters keep their rules.
//
// Task: TASK-0527 AC-04, negative case 2 (D21)
func TestQueries(t *testing.T) {
	t.Parallel()
	read := func(route, query string, kind compat.Dialect) (core.Query, *httptest.ResponseRecorder) {
		t.Helper()
		var got core.Query
		res := ask{t: t, route: route, query: query, kind: kind}.answer(func(_ context.Context, call *core.Call) (core.Reply, error) {
			got = call.Query
			return core.Reply{}, core.NotImplemented()
		})
		return got, res
	}
	for query, want := range map[string][2]int{
		"": {1, 50}, "page=3&per_page=7": {3, 7}, "page=0": {1, 50}, "page=-1": {1, 50}, "page=two": {1, 50}, "page[]=2": {1, 50}, "page=99999999999999999999": {1, 50},
		"per_page=0": {1, 1}, "per_page=-5": {1, 1}, "per_page=101": {1, 100}, "per_page=9223372036854775807": {1, 100}, "per_page=all": {1, 50}, "per_page=": {1, 50}, "page=9223372036854775807": {1 << 31, 50},
	} {
		if got, res := read("C01", query, compat.Pterodactyl); res.Code != 501 || got.Page != want[0] || got.PerPage != want[1] {
			t.Errorf("%q: %d, page %d with %d", query, res.Code, got.Page, got.PerPage)
		}
	}
	for route, want := range map[string]int{"C60": 50, "C10": 100, "A01": 9000} {
		if got, _ := read(route, "per_page=9000", compat.Pterodactyl); got.PerPage != want {
			t.Errorf("%s has pages of %d", route, got.PerPage)
		}
	}
	got, res := read("A01", "filter[email]=a@example.test,b@example.test&filter[username]=&sort=-id,uuid,id", compat.Pelican)
	if want := map[string][]string{"email": {"a@example.test", "b@example.test"}}; res.Code != 501 || !maps.EqualFunc(got.Filters, want, slices.Equal) ||
		!slices.Equal(got.Sort, []core.SortKey{{Name: "id", Desc: true}, {Name: "uuid"}}) {
		t.Errorf("%d: %+v", res.Code, got)
	}
	if got, res := read("C60", "filter[x]=1&sort=x&include=x&nobody=knows", compat.Pelican); res.Code != 501 || got.Filters != nil || got.Sort != nil {
		t.Errorf("a list without filters: %d %+v", res.Code, got)
	}
	_, res = read("A01", "filter[a]=1&filter[id]=2&filter[email]=x", compat.Pterodactyl)
	if _, detail, _ := errorOf(t, res); res.Code != 400 || detail != "Requested filter(s) `a, id` are not allowed. Allowed filter(s) are `email, uuid, username, external_id`." {
		t.Errorf("%d %s", res.Code, detail)
	}

	got, res = read("A10", "memory=128&disk=+256&location_ids[]=1&location_ids[]=2", compat.Pterodactyl)
	memory, _ := got.Integer("memory")
	if _, cpu := got.Integer("cpu"); res.Code != 501 || memory != 128 || cpu || !slices.Equal(got.Integers("location_ids"), []int64{1, 2}) {
		t.Errorf("%d: %+v", res.Code, got)
	}
	got, res = read("A10", "memory=128&disk=256&tags[]=eu&tags[]=fast", compat.Pelican)
	if res.Code != 501 || !slices.Equal(got.Texts("tags"), []string{"eu", "fast"}) {
		t.Errorf("%d: %+v", res.Code, got)
	}
	_, res = read("A10", "memory=x&location_ids[]=a", compat.Pterodactyl)
	if got := strings.Join(fieldsOf(t, res), "; "); got != "location_ids.0 integer The location ids.0 must be an integer.; memory integer The memory must be an integer.; disk required The disk field is required." &&
		got != "memory integer The memory must be an integer.; disk required The disk field is required.; location_ids.0 integer The location ids.0 must be an integer." {
		t.Errorf("%d: %s", res.Code, got)
	}
	got, res = read("C29", "file=/server.properties", compat.Pterodactyl)
	if file, ok := got.Text("file"); res.Code != 501 || !ok || file != "/server.properties" {
		t.Errorf("%d: %+v", res.Code, got)
	}
	if got, res := read("C01", "type=", compat.Pterodactyl); res.Code != 501 {
		t.Errorf("an empty type: %d %+v", res.Code, got)
	}
}

// A power request needs the permission of its signal and no other one.
//
// Task: TASK-0527 AC-02 (D8, S-01)
func TestAttackPowerSignal(t *testing.T) {
	t.Parallel()
	needs := map[string]permissions.Permission{"start": permissions.ServerPowerStart, "stop": permissions.ServerPowerStop, "restart": permissions.ServerPowerRestart, "kill": permissions.ServerPowerStop}
	for held := range maps.Values(needs) {
		for signal, needed := range needs {
			for _, body := range []string{`{"signal":"` + signal + `"}`, `{"signal":" ` + signal + ` "}`} {
				called := false
				res := ask{t: t, route: "C23", media: jsonType, body: strings.NewReader(body), change: func(_ *front, w *world) { w.Hold(auth.KeyAccount, held) }}.answer(func(_ context.Context, call *core.Call) (core.Reply, error) {
					called = true
					_, err := core.Decode[compat.PowerRequest](call)
					return core.Reply{}, orPending(err)
				})
				if allowed := held == needed; called != allowed || !allowed && res.Code != http.StatusForbidden {
					t.Errorf("%s with %s: called %v, %d %s", body, held, called, res.Code, res.Body)
				}
			}
		}
	}
}

// An unknown name changes nothing: neither what the others show nor what is
// checked for them. A relationship that the dialect does not have is unknown.
//
// Task: TASK-0527 AC-04, negative case 2 (D20, S-01)
func TestAttackUnknownIncludes(t *testing.T) {
	t.Parallel()
	shown := func(query string, kind compat.Dialect, held ...permissions.Permission) string {
		t.Helper()
		var out []string
		res := ask{t: t, route: "A24", query: query, kind: kind, change: func(_ *front, w *world) { w.Hold(auth.KeyApplication, held...) }}.answer(func(ctx context.Context, call *core.Call) (core.Reply, error) {
			var walk func(ctx context.Context, i core.Includes, names []string, prefix string) error
			walk = func(ctx context.Context, i core.Includes, names []string, prefix string) error {
				for _, name := range names {
					next := map[string][]string{"user": {"servers", "roles"}, "node": {"allocations", "servers", "location"}}[prefix+name]
					relation, err := core.Relate(ctx, i, name, func(ctx context.Context, below core.Includes) (int, error) {
						return 0, walk(ctx, below, next, prefix+name+".")
					})
					switch {
					case err != nil:
						return err
					case relation == nil:
					case relation.Value == nil:
						out = append(out, prefix+name+"=null")
					default:
						out = append(out, prefix+name)
					}
				}
				return nil
			}
			if err := walk(ctx, call.Query.Include, []string{"user", "node", "location", "databases"}, ""); err != nil {
				return core.Reply{}, err
			}
			return core.Reply{}, core.NotImplemented()
		})
		if res.Code != http.StatusNotImplemented {
			t.Fatalf("%s: %d %s", query, res.Code, res.Body)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	all := permissions.All()
	only := []permissions.Permission{permissions.AdminServersRead, permissions.AdminNodesRead}
	for _, tc := range []struct {
		query string
		kind  compat.Dialect
		held  []permissions.Permission
		want  string
	}{
		{"", compat.Pterodactyl, all, ""},
		{"include=user,node", compat.Pterodactyl, all, "node user"},
		{"include=user,node", compat.Pterodactyl, only, "node user=null"},
		{"include=nope,user,User,users,node,password", compat.Pterodactyl, only, "node user=null"},
		{"include=nope", compat.Pterodactyl, all, ""},
		{"include=nope.user,user.nope", compat.Pterodactyl, only, "user=null"},
		{"include=user.nope", compat.Pterodactyl, all, "user"},
		// The next level has its own permission, and implies the first one.
		{"include=user.servers,node.allocations", compat.Pterodactyl, all, "node node.allocations user user.servers"},
		{"include=user.servers,node.servers", compat.Pterodactyl, only, "node node.servers user=null"},
		{"include=node.location", compat.Pterodactyl, only, "node node.location"},
		{"include=databases,user", compat.Pterodactyl, only, "databases=null user=null"},
		// Pelican has no locations, Pterodactyl no roles of a user.
		{"include=location,node.location,user.roles", compat.Pelican, all, "node user user.roles"},
		{"include=user.roles", compat.Pterodactyl, all, "user"},
	} {
		if got := shown(tc.query, tc.kind, tc.held...); got != tc.want {
			t.Errorf("%s for %s with %d permissions shows %q, want %q", tc.query, tc.kind, len(tc.held), got, tc.want)
		}
	}
}

// A relationship with a condition in the contract is shown only by a handler
// that knows whether the condition holds. The test goes over every relationship
// of every resource that a route answers with, so it finds a later condition,
// too.
//
// Task: TASK-0527 AC-04 (D20, S-01)
func TestAttackConditionsOfIncludes(t *testing.T) {
	t.Parallel()
	seen, conditions := map[string]bool{}, 0
	// state says what relating a relationship gives, with and without a
	// condition that is met.
	state := func(ctx context.Context, i core.Includes, name string, met *bool) string {
		load := func(context.Context, core.Includes) (int, error) { return 1, nil }
		relation, err := core.Relate(ctx, i, name, load)
		if met != nil {
			relation, err = core.RelateIf(ctx, i, name, *met, load)
		}
		switch {
		case err != nil:
			return "error"
		case relation == nil:
			return "absent"
		case relation.Value == nil:
			return "null"
		}
		return "shown"
	}
	check := func(ctx context.Context, i core.Includes, resource string, include compat.Include) {
		t.Helper()
		want := []string{"shown", "error", "error"}
		if include.Condition != "" {
			want = []string{"null", "shown", "null"}
			conditions++
		}
		if got := []string{state(ctx, i, include.Name, nil), state(ctx, i, include.Name, new(true)), state(ctx, i, include.Name, new(false))}; !slices.Equal(got, want) {
			t.Errorf("%s of %s with the condition %q: %v, want %v", include.Name, resource, include.Condition, got, want)
		}
	}
	of := func(resource string, kind compat.Dialect) []compat.Include {
		return slices.DeleteFunc(slices.Clone(compat.Includes(resource)), func(i compat.Include) bool { return !i.Dialects.Has(kind) })
	}
	for _, route := range compat.Routes() {
		for _, kind := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
			if id := kind.String() + route.Resource; route.Mapping == compat.NotApplicable || !route.Dialects.Has(kind) || seen[id] {
				continue
			} else {
				seen[id] = true
			}
			for _, first := range of(route.Resource, kind) {
				for _, second := range append(of(first.Resource, kind), compat.Include{}) {
					query, called := "include="+strings.TrimSuffix(first.Name+"."+second.Name, "."), false
					ask{t: t, route: route.ID, kind: kind, query: query, change: func(_ *front, w *world) { w.Key.User.RootAdmin = true }}.answer(func(ctx context.Context, call *core.Call) (core.Reply, error) {
						called = true
						i := call.Query.Include
						if call.Server == nil {
							i = i.On(&servers.Server{ID: "srv_mine", OwnerID: call.Subject.UserID})
						}
						if second.Name == "" {
							check(ctx, i, route.Resource, first)
							return core.Reply{}, orPending(nil)
						}
						below := func(ctx context.Context, i core.Includes) (int, error) {
							check(ctx, i, first.Resource, second)
							return 1, nil
						}
						_, err := core.Relate(ctx, i, first.Name, below)
						if first.Condition != "" {
							_, err = core.RelateIf(ctx, i, first.Name, true, below)
						}
						return core.Reply{}, orPending(err)
					})
					if !called {
						t.Errorf("%s of %s with %s: the handler was not called", route.ID, kind, query)
					}
				}
			}
		}
	}
	if len(seen) < 20 || conditions == 0 {
		t.Errorf("only %d resources and %d conditions", len(seen), conditions)
	}
}

// The permission of a relationship in the list of servers is the one on each
// of them, and a refusal of the native service or a missing value is the
// null_resource; any other error is none.
//
// Task: TASK-0527 AC-04 (D8, D20)
func TestIncludesOfAList(t *testing.T) {
	t.Parallel()
	relate := func(i core.Includes, name string, err error) string {
		t.Helper()
		relation, got := core.Relate(t.Context(), i, name, func(context.Context, core.Includes) (int, error) { return 1, err })
		switch {
		case got != nil:
			return "error"
		case relation == nil:
			return "absent"
		case relation.Value == nil:
			return "null"
		}
		return "shown"
	}
	ask{t: t, route: "C01", query: "include=subusers", change: func(_ *front, w *world) {
		w.Hold(auth.KeyAccount)
		w.Key.User.RootAdmin, w.Key.Scopes = false, nil // every permission of the account
	}}.answer(func(_ context.Context, call *core.Call) (core.Reply, error) {
		i := call.Query.Include
		mine, other := &servers.Server{ID: "srv_mine", OwnerID: call.Subject.UserID}, &servers.Server{ID: "srv_other", OwnerID: "usr_other"}
		for _, tc := range []struct {
			i    core.Includes
			name string
			err  error
			want string
		}{
			{i, "variables", nil, "null"}, // no server, no permission
			{i.On(mine), "variables", nil, "shown"}, {i.On(other), "variables", nil, "null"},
			{i.On(mine), "subusers", nil, "shown"}, {i.On(other), "subusers", nil, "null"},
			{i.On(other), "allocations", nil, "shown"}, {i.On(mine), "egg", nil, "absent"},
			{i.On(mine), "variables", core.ErrWithheld, "null"}, {i.On(mine), "variables", problem.New(apierrors.Forbidden, ""), "null"},
			{i.On(mine), "variables", errors.New("database is gone"), "error"}, {i.On(mine), "variables", problem.New(apierrors.NotFound, ""), "error"},
			{i.On(mine), "nope", nil, "error"}, {core.Includes{}, "variables", nil, "error"},
		} {
			if got := relate(tc.i, tc.name, tc.err); got != tc.want {
				t.Errorf("%s of %+v with %v: %s, want %s", tc.name, tc.i, tc.err, got, tc.want)
			}
		}
		return core.Reply{}, core.NotImplemented()
	})
}

// A list is in the order that the request asks for and else in that of the
// numbers, and its links keep the parameters of a client request.
//
// Task: TASK-0527 AC-04 (D18, D21)
func TestPages(t *testing.T) {
	t.Parallel()
	type item struct {
		number int64
		memory int
	}
	items := []item{{3, 1}, {1, 2}, {5, 2}, {2, 1}, {4, 3}}
	page := func(route, path, query string, keys map[string]func(a, b item) int) (numbers string, links compat.PaginationLinks, res *httptest.ResponseRecorder) {
		t.Helper()
		res = ask{t: t, route: route, path: path, query: query}.answer(func(ctx context.Context, call *core.Call) (core.Reply, error) {
			got, meta, err := core.Paginate(ctx, call, items, func(i item) int64 { return i.number }, keys)
			for _, i := range got {
				numbers += strconv.FormatInt(i.number, 10)
			}
			links = meta.Pagination.Links
			return core.Reply{}, orPending(err)
		})
		return numbers, links, res
	}
	nodes := map[string]func(a, b item) int{"memory": func(a, b item) int { return a.memory - b.memory }, "id": func(a, b item) int { return int(a.number - b.number) }}
	for query, want := range map[string]string{"": "12345", "sort=memory": "23154", "sort=-memory": "41523", "sort=-memory,-id": "45132", "per_page=2&page=2": "34", "per_page=2&page=3": "5", "per_page=2&page=4": "", "page=99999999999": ""} {
		if got, _, res := page("A09", "", query, nodes); res.Code != 501 || got != want {
			t.Errorf("%q: %d, %s, want %s", query, res.Code, got, want)
		}
	}
	if _, _, res := page("A09", "", "sort=disk", nodes); res.Code != http.StatusInternalServerError {
		t.Errorf("an order that the handler does not have: %d", res.Code)
	}
	if _, _, res := page("A02", "", "", nil); res.Code != http.StatusInternalServerError {
		t.Errorf("a route without pages: %d", res.Code)
	}
	_, links, _ := page("C01", "/api/client/", "page=2&filter[name]=a%20b%26c&include[]=egg&include[]=subusers&per_page=2&page=2&x", nil)
	want := "https://panel.example.test/api/client?filter%5Bname%5D=a+b%26c&include%5B0%5D=egg&include%5B1%5D=subusers&per_page=2&x=&page="
	if links.Previous == nil || *links.Previous != want+"1" || links.Next == nil || *links.Next != want+"3" {
		t.Errorf("links %+v, want %s", links, want)
	}
	if u, err := url.Parse(*links.Next); err != nil || u.Query().Get("filter[name]") != "a b&c" {
		t.Errorf("%v (%v)", u, err)
	}
	if _, links, _ := page("A09", "", "per_page=2&filter[name]=x", nodes); links.Previous != nil || *links.Next != "https://panel.example.test/api/application/nodes?page=2" {
		t.Errorf("links %+v", links)
	}
}

// A native list is read to its end, up to 100 000 items and for ten seconds.
//
// Task: TASK-0527 AC-07, negative case 2 (D21, S-07)
func TestWalk(t *testing.T) {
	t.Parallel()
	tooLarge := func(err error) bool {
		var f *core.Failure
		return errors.As(err, &f) && f.Condition == compat.ConditionListTooLarge && problem.CodeOf(err) == apierrors.BadRequest
	}
	pages := func(n, size int) func(context.Context, string) ([]int, string, error) {
		return func(_ context.Context, cursor string) ([]int, string, error) {
			at, _ := strconv.Atoi(cursor)
			if at+1 == n {
				return make([]int, size), "", nil
			}
			return make([]int, size), strconv.Itoa(at + 1), nil
		}
	}
	if got, err := core.Walk(t.Context(), pages(500, 200)); err != nil || len(got) != 100_000 {
		t.Errorf("%d items (%v)", len(got), err)
	}
	if _, err := core.Walk(t.Context(), pages(501, 200)); !tooLarge(err) {
		t.Errorf("100 200 items: %v", err)
	}
	if _, err := core.Walk(t.Context(), func(context.Context, string) ([]int, string, error) { return nil, "same", nil }); err == nil || tooLarge(err) {
		t.Errorf("a list without an end: %v", err)
	}
	broken := errors.New("database is gone")
	if _, err := core.Walk(t.Context(), func(context.Context, string) ([]int, string, error) { return nil, "", broken }); !errors.Is(err, broken) {
		t.Errorf("%v", err)
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := core.Walk(t.Context(), func(ctx context.Context, _ string) ([]int, string, error) {
			<-ctx.Done()
			return nil, "", ctx.Err()
		})
		if took := time.Since(start); !tooLarge(err) || took != 10*time.Second {
			t.Errorf("after %s: %v", took, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := core.Walk(ctx, func(ctx context.Context, _ string) ([]int, string, error) { return nil, "", ctx.Err() }); !errors.Is(err, context.Canceled) {
			t.Errorf("a client that is gone: %v", err)
		}
	})
}
