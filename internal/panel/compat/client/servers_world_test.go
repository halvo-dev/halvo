package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/halvo/halvo/gen/compat"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The client routes on a whole panel that has the data set of the recordings
// (test/compat/testdata/RECORDING.md), created natively in the order of its
// numbers. Every request has a compatible key that its user has created.

var fixtures = sync.OnceValue(func() map[string]coretest.Fixture {
	out := map[string]coretest.Fixture{}
	for _, f := range coretest.Fixtures(&testing.T{}) {
		out[f.Name()] = f
	}
	return out
})

type world struct {
	*paneltest.Panel
	t       testing.TB
	dialect compat.Dialect
	ids     *identity.Service

	// admin is a root admin without a part in any server. owner has Alpha,
	// Beta and Delta, member is a subuser of Alpha, and stranger has Gamma and
	// Epsilon.
	admin, owner, member, stranger paneltest.User
	keys                           map[string]string // by user name
	keyIDs                         map[string]string
	nodes                          []*paneltest.Daemon
	servers                        map[string]string // native IDs by name
	own                            *strings.Replacer // recorded values that every panel has its own of
}

// The egg of the recording has a start command for a shell, which needs a node
// with NodeLink v1.13. The panel does not negotiate that version yet, so these
// tests allow it for their process.
func TestMain(m *testing.M) {
	if !slices.Contains(infra.SupportedContractVersions, infra.DeleteFilesContractVersion) {
		infra.SupportedContractVersions = append([]string{infra.DeleteFilesContractVersion}, infra.SupportedContractVersions...)
		nodelink.SupportedContractVersions = infra.SupportedContractVersions
	}
	os.Exit(m.Run())
}

func both(t *testing.T, test func(t *testing.T, d compat.Dialect)) {
	t.Helper()
	t.Parallel()
	for _, d := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
		t.Run(d.String(), func(t *testing.T) {
			t.Parallel()
			test(t, d)
		})
	}
}

func newWorld(t *testing.T, d compat.Dialect, o paneltest.Options) *world {
	t.Helper()
	w := &world{Panel: paneltest.New(t, o), t: t, dialect: d, keys: map[string]string{}, keyIDs: map[string]string{}, servers: map[string]string{}}
	w.App.Auth.SetKeyRates(func(context.Context) (auth.KeyRates, error) { return auth.KeyRates{Client: 1e6, Application: 1e6}, nil })
	numbers, err := identity.New(w.Pool, w.Clock, func(context.Context) (bool, error) { return true, nil })
	w.must(err)
	w.ids = numbers
	if o.Workers > 0 {
		// The job that numbers what has no number runs when the panel starts. The
		// next run is five minutes later, so after this one the numbers are the test's own.
		paneltest.Eventually(t, 20*time.Second, "the numbers of the start are given", func() bool {
			return w.count(`SELECT count(*) FROM river_job WHERE kind = $1 AND state = 'completed'`, identity.SyncArgs{}.Kind()) > 0
		})
	}
	for i, u := range []*paneltest.User{&w.admin, &w.owner, &w.member, &w.stranger} {
		*u = w.CreateUser([]string{"admin", "owner", "member", "stranger"}[i], i == 0)
		u.Email = u.Username + "@example.com"
		w.exec(`UPDATE auth.users SET email = $2, first_name = username, last_name = 'Example' WHERE id = $1`, u.ID, u.Email)
		w.number(identity.User, u.ID)
	}
	cookie := w.Login(w.admin)
	w.seedNodes()
	w.seedServers(cookie, w.importEgg())
	for _, u := range []paneltest.User{w.admin, w.owner, w.member, w.stranger} {
		w.key(u)
	}
	w.own = strings.NewReplacer(w.replacements()...)
	return w
}

func (w *world) must(err error) {
	w.t.Helper()
	var refused *problem.Error
	if errors.As(err, &refused) {
		w.t.Fatalf("%v: %s %+v", err, refused.Detail, refused.Fields)
	}
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) exec(query string, args ...any) {
	w.t.Helper()
	_, err := w.Pool.Exec(w.t.Context(), query, args...)
	w.must(err)
}

func (w *world) count(query string, args ...any) (n int) {
	w.t.Helper()
	w.must(w.Pool.QueryRow(w.t.Context(), query, args...).Scan(&n))
	return n
}

// number gives an entity its number, which is the next one of its kind.
func (w *world) number(kind identity.Kind, id string) identity.ID {
	w.t.Helper()
	assigned, err := w.ids.Assign(w.t.Context(), kind, id)
	w.must(err)
	return assigned[id]
}

// key creates the account key of a user in a session of theirs.
func (w *world) key(u paneltest.User) {
	w.t.Helper()
	res := w.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Cookie: w.SudoLogin(u),
		Body: map[string]string{"description": "compat", "format": w.dialect.String()}})
	if res.Status != http.StatusCreated {
		w.t.Fatalf("key of %s: %d %s", u.Username, res.Status, res.Body)
	}
	var created struct{ ID, Key string }
	res.JSON(w.t, &created)
	w.keys[u.Username], w.keyIDs[u.Username] = created.Key, created.ID
}

// seedNodes creates the two nodes of the recording with the addresses that
// its servers have.
func (w *world) seedNodes() {
	w.t.Helper()
	ctx, admin := w.t.Context(), paneltest.Subject(w.admin)
	ip := map[compat.Dialect]string{compat.Pterodactyl: "192.0.2.10", compat.Pelican: "192.0.2.20"}[w.dialect]
	second := map[compat.Dialect]string{compat.Pterodactyl: "192.0.2.11", compat.Pelican: "192.0.2.11"}[w.dialect]
	for i, n := range []struct {
		addresses servers.NodeAllocationInput
		first     int64
	}{
		{servers.NodeAllocationInput{IP: ip, Ports: []string{"25565-25575"}, Alias: new("play.example.com")}, 1},
		{servers.NodeAllocationInput{IP: second, Ports: []string{"25565-25569"}}, 12},
	} {
		name := "node" + strconv.Itoa(i+1)
		_, enrollment, err := w.App.Infra.CreateNode(ctx, name, "https://"+name+"."+w.dialect.String()+".example.com:8443")
		w.must(err)
		d, _, err := w.EnrollWith(enrollment.Token)
		w.must(err)
		d.Contract = infra.DeleteFilesContractVersion
		w.nodes = append(w.nodes, d)
		_, err = d.HelloWith(&daemonv1.SftpInfo{Port: 2022, HostKeyFingerprint: "SHA256:" + strings.Repeat("A", 43)}, 0)
		w.must(err)
		// The first contact of a node gives it addresses that the recorded
		// panel did not have.
		w.exec(`DELETE FROM infra.allocations WHERE node_id = $1`, d.NodeID)
		_, err = w.App.Servers.CreateNodeAllocations(ctx, admin, d.NodeID, n.addresses, nil)
		w.must(err)
		rows, err := w.Pool.Query(ctx, `SELECT id FROM infra.allocations WHERE node_id = $1 ORDER BY port`, d.NodeID)
		w.must(err)
		var list []string
		for rows.Next() {
			var id string
			w.must(rows.Scan(&id))
			list = append(list, id)
		}
		w.must(rows.Err())
		for j, id := range list {
			if got := w.number(identity.Allocation, id).Number; got != n.first+int64(j) {
				w.t.Fatalf("number of allocation %d of %s: %d", j, name, got)
			}
		}
	}
}

// echoEgg is the egg of the recording (test/compat/record).
const echoEgg = `{"meta": {"version": "PTDL_v2", "update_url": null}, "exported_at": "2026-12-27T00:00:00+00:00", "name": "Echo Server",
	"author": "author@example.com", "description": "An invented game for the recording.", "features": ["eula"],
	"docker_images": {"Alpine": "ghcr.io/pterodactyl/yolks:alpine", "Debian": "ghcr.io/pterodactyl/yolks:debian"}, "file_denylist": ["secret.txt"],
	"startup": "sh ./serve.sh {{SERVER_PORT}} {{GREETING}}",
	"config": {"files": "{}", "startup": "{\"done\": \"ready\"}", "logs": "{}", "stop": "stop"},
	"scripts": {"installation": {"script": "#!/bin/sh\ntrue\n", "container": "ghcr.io/pterodactyl/installers:alpine", "entrypoint": "ash"}},
	"variables": [
		{"name": "Greeting", "description": "A variable of the recording.", "env_variable": "GREETING", "default_value": "hello",
			"user_viewable": true, "user_editable": true, "rules": "required|string|max:20", "field_type": "text"},
		{"name": "Build number", "description": "A variable of the recording.", "env_variable": "BUILD_NUMBER", "default_value": "7",
			"user_viewable": true, "user_editable": false, "rules": "required|string|max:20", "field_type": "text"}]}`

func (w *world) importEgg() string {
	w.t.Helper()
	admin := paneltest.Subject(w.admin)
	preview, err := w.App.Eggs.ImportContent(w.t.Context(), admin, []byte(echoEgg))
	w.must(err)
	if preview.ErrorCount > 0 {
		w.t.Fatalf("import: %+v", preview)
	}
	egg, _, err := w.App.Eggs.Confirm(w.t.Context(), admin, preview.ID, eggs.ConfirmInput{})
	w.must(err)
	return egg.ID
}

// seedServers creates the five servers of the recording, installed and
// offline, with the subuser of the first one.
func (w *world) seedServers(cookie, egg string) {
	w.t.Helper()
	allocation := func(number int64) string {
		id, ok, err := w.ids.NativeID(w.t.Context(), identity.Allocation, number)
		if err != nil || !ok {
			w.t.Fatalf("allocation %d: %v", number, err)
		}
		return id
	}
	for i, s := range []struct {
		name       string
		owner      paneltest.User
		node       int
		primary    int64
		additional []string
	}{
		{"Alpha", w.owner, 0, 1, []string{allocation(2)}}, {"Beta", w.owner, 0, 3, []string{}}, {"Gamma", w.stranger, 0, 4, []string{}},
		{"Delta", w.owner, 1, 12, []string{}}, {"Epsilon", w.stranger, 0, 6, []string{}},
	} {
		body := map[string]any{"name": s.name, "description": "Recorded server " + s.name, "owner_id": s.owner.ID, "node_id": w.nodes[s.node].NodeID, "egg": "egg_id", "egg_id": egg,
			"limits":      map[string]int{"memory_mib": 128, "cpu_percent": 50, "disk_mib": 1024},
			"allocations": map[string]any{"primary_id": allocation(s.primary), "additional_ids": s.additional}, "allocation_limit": 3, "backup_limit": 3, "database_limit": 2}
		if s.name == "Alpha" {
			body["external_id"] = "srv-1001"
		}
		res := w.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: cookie, Body: body})
		if res.Status != http.StatusCreated {
			w.t.Fatalf("server %s: %d %s", s.name, res.Status, res.Body)
		}
		var created struct{ ID string }
		res.JSON(w.t, &created)
		w.servers[s.name] = created.ID
		if w.number(identity.Server, created.ID).Number != int64(i+1) {
			w.t.Fatalf("number of %s", s.name)
		}
	}
	w.exec(`UPDATE servers.servers SET provisioning = 'ready', install_state = 'succeeded', runtime_state = 'offline'`)
	w.subuser("Alpha", w.member, "server.console.read", "server.console.command", "server.power.start", "server.files.read")
}

// subuser gives a user a membership with native permissions.
func (w *world) subuser(server string, u paneltest.User, list ...string) {
	w.t.Helper()
	w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $5)`,
		ids.New(ids.Subuser), w.servers[server], u.ID, list, w.Clock.Now())
}

// path is the one of a server for the clients.
func (w *world) path(server string) string {
	return "/api/client/servers/" + w.number(identity.Server, w.servers[server]).Short
}

var (
	gravatar = regexp.MustCompile(`https://gravatar\.com/avatar/[0-9a-f]+`)
	// A Halvo server listens on the port of its egg in its container, whatever
	// its address is, so that is the one in its start command.
	listensOn = regexp.MustCompile(`serve\.sh 255\d\d`)
)

// replacements are pairs of a recorded value and that of this panel: the
// identifiers of servers and users, and its address.
func (w *world) replacements() []string {
	w.t.Helper()
	out := []string{"http://" + w.dialect.String() + ".example.com/", w.PublicURL.JoinPath("/").String()}
	for _, s := range w.recorded("C01/type-admin-all").list() {
		id := w.servers[s.text("name")]
		uuid, err := identity.UUID(id)
		w.must(err)
		identifier, err := identity.ServerIdentifier(id)
		w.must(err)
		out = append(out, s.text("uuid"), uuid, s.text("identifier"), w.number(identity.Server, id).Short)
		if w.dialect == compat.Pterodactyl {
			out = append(out, s.text("server_identifier"), identifier)
		}
	}
	user := func(recorded object, u paneltest.User) {
		uuid, err := identity.UUID(u.ID)
		w.must(err)
		if out = append(out, recorded.text("uuid"), uuid); w.dialect == compat.Pterodactyl {
			identifier, err := identity.ServerIdentifier(u.ID)
			w.must(err)
			out = append(out, recorded.text("identifier"), "user_"+strings.TrimPrefix(identifier, "serv_"))
		}
	}
	user(w.recorded("C21/include").list()[0].relation("actor"), w.owner)
	if w.dialect == compat.Pelican {
		user(w.recorded("C03/account-admin").attributes(), w.admin)
	}
	return out
}

// recorded returns the body of a recording of the dialect.
func (w *world) recorded(name string) object {
	w.t.Helper()
	body, _ := w.fixture(name).Response.Body.(map[string]any)
	return body
}

// fixture is a recording of the dialect with the identifiers of this panel.
// Halvo has no picture of a user in this version.
func (w *world) fixture(name string) coretest.Fixture {
	w.t.Helper()
	f, ok := fixtures()[w.dialect.String()+" "+name]
	if !ok {
		w.t.Fatalf("no fixture %s", name)
	}
	data, err := json.Marshal(f.Response.Body) // a copy: the tests share the fixtures
	w.must(err)
	text := listensOn.ReplaceAllString(gravatar.ReplaceAllString(string(data), ""), "serve.sh 25565")
	if w.own != nil {
		text, f.Request.Path = w.own.Replace(text), w.own.Replace(f.Request.Path)
	}
	f.Response.Body = nil
	w.must(json.Unmarshal([]byte(text), &f.Response.Body))
	return f
}

// object is a JSON object of an answer.
type object map[string]any

func (o object) attributes() object { return o["attributes"].(map[string]any) }

func (o object) relation(name string) object {
	return object(o["relationships"].(map[string]any)[name].(map[string]any)).attributes()
}

func (o object) list() []object {
	out := []object{}
	for _, item := range o["data"].([]any) {
		out = append(out, object(item.(map[string]any)).attributes())
	}
	return out
}

func (o object) text(name string) string { return o[name].(string) }

// names are the names of the servers in a list.
func (o object) names() []string {
	out := []string{}
	for _, s := range o.list() {
		out = append(out, s.text("name"))
	}
	return out
}

// send sends a request with the key of a user.
func (w *world) send(t testing.TB, u paneltest.User, method, path string, body any) paneltest.Response {
	t.Helper()
	address, query, _ := strings.Cut(path, "?")
	if query != "" {
		// The recordings name the queries as they are read. The links of a
		// page keep their order.
		separator := "?"
		for pair := range strings.SplitSeq(query, "&") {
			name, value, _ := strings.Cut(pair, "=")
			address += separator + url.QueryEscape(name) + "=" + url.QueryEscape(value)
			separator = "&"
		}
	}
	return w.Do(paneltest.Request{Method: method, Path: address, Body: body, Headers: map[string]string{"Authorization": "Bearer " + w.keys[u.Username]}})
}

// get is send for a request that has to be answered.
func (w *world) get(t testing.TB, u paneltest.User, path string) object {
	t.Helper()
	res := w.send(t, u, http.MethodGet, path, nil)
	if res.Status != http.StatusOK {
		t.Fatalf("%s: %d %s", path, res.Status, res.Body)
	}
	var out object
	res.JSON(t, &out)
	return out
}

// refused checks the status, the code and the text of an error.
func refused(t testing.TB, name string, res paneltest.Response, status int, code, detail string) {
	t.Helper()
	var body struct {
		Errors []struct{ Code, Status, Detail string }
	}
	if err := json.Unmarshal(res.Body, &body); err != nil || res.Status != status || len(body.Errors) != 1 || body.Errors[0].Code != code ||
		body.Errors[0].Status != strconv.Itoa(status) || detail != "" && body.Errors[0].Detail != detail {
		t.Errorf("%s: %d %s, want %d %s %q", name, res.Status, res.Body, status, code, detail)
	}
}

// The texts of the other panels for servers and requests that are refused.
const (
	noServer  = "The requested resource does not exist on this server."
	forbidden = "This action is unauthorized."
)

// replay sends the request of a recording with the key of a user and compares
// the answer with it. adapt changes the recorded answer where Halvo differs.
func (w *world) replay(t testing.TB, name string, u paneltest.User, adapt func(want object)) {
	t.Helper()
	f := w.fixture(name)
	var body any
	switch {
	case f.Request.BodyText != nil:
		body = *f.Request.BodyText
	case len(f.Request.Body) > 0:
		body = []byte(f.Request.Body)
	}
	path := f.Request.Path
	if f.Request.Query != "" {
		path += "?" + f.Request.Query
	}
	res := w.send(t, u, f.Request.Method, path, body)
	if res.Status != f.Response.Status {
		t.Errorf("%s: status %d, want %d: %s", name, res.Status, f.Response.Status, res.Body)
		return
	}
	if f.Response.Body == nil {
		if len(res.Body) > 0 {
			t.Errorf("%s: %s", name, res.Body)
		}
		return
	}
	want := object(f.Response.Body.(map[string]any))
	if adapt != nil {
		adapt(want)
	}
	if w.dialect == compat.Pelican {
		withMounts(map[string]any(want))
	}
	var got any
	res.JSON(t, &got)
	compare(t, name, "", got, map[string]any(want))
}

// withMounts adds the one permission of Pelican that Halvo has no grant for:
// it comes with every membership (contracts/openapi/compat/permissions.yaml).
func withMounts(v any) {
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			withMounts(item)
		}
	case map[string]any:
		for k, item := range v {
			list, ok := item.([]any)
			if (k == "permissions" || k == "user_permissions") && ok && !slices.Contains(list, any("*")) && !slices.Contains(list, any("mount.read")) {
				list = append(list, "mount.read")
				slices.SortFunc(list, func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
				v[k] = list
				continue
			}
			withMounts(item)
		}
	}
}

// ownForm are the values that every panel has its own of, with their form.
var ownForm = map[string]*regexp.Regexp{
	"created_at": regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\+00:00$`),
	"updated_at": regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\+00:00$`),
	"timestamp":  regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\+00:00$`),
}

// compare reports every place where got is not want: the names of the fields,
// their types and their values. A regular expression in want is the form of a
// value.
func compare(t testing.TB, name, at string, got, want any) {
	t.Helper()
	switch want := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			t.Errorf("%s: %s is %v, want %v", name, at, got, want)
			return
		}
		if meta, ok := g["meta"].(map[string]any); ok && meta["halvo_code"] != nil { // of an error
			if delete(meta, "halvo_code"); len(meta) == 0 {
				delete(g, "meta")
			}
		}
		for k := range g {
			if _, ok := want[k]; !ok {
				t.Errorf("%s: %s.%s = %v is not in the recording", name, at, k, g[k])
			}
		}
		for k, v := range want {
			value, ok := g[k]
			if !ok {
				t.Errorf("%s: %s.%s is missing, want %v", name, at, k, v)
				continue
			}
			if form := ownForm[k]; form != nil {
				v = form
			}
			compare(t, name, at+"."+k, value, v)
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(want) {
			t.Errorf("%s: %s is %v, want %v", name, at, got, want)
			return
		}
		for i := range want {
			compare(t, name, at+"["+strconv.Itoa(i)+"]", g[i], want[i])
		}
	case *regexp.Regexp:
		if s, ok := got.(string); !ok || !want.MatchString(s) {
			t.Errorf("%s: %s is %#v, want %s", name, at, got, want)
		}
	default:
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %s is %#v, want %#v", name, at, got, want)
		}
	}
}

var uuidForm = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// report sends what a node measures of its servers.
func (w *world) report(node int, list ...*daemonv1.ServerResources) {
	w.t.Helper()
	d := w.nodes[node]
	for _, s := range list {
		s.CpuBurst = daemonv1.CpuBurstState_CPU_BURST_STATE_DISABLED
	}
	_, err := w.App.NodeLink.Process(w.t.Context(), d.NodeID, int64(d.Epoch), &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ //nolint:gosec // epoch ≥ 1
		ResourceReport: &daemonv1.ResourceReport{SampledAt: timestamppb.New(w.Clock.Now()), Epoch: d.Epoch, Servers: list,
			Node: &daemonv1.NodeResources{MemoryAvailableBytes: 1 << 30, DataCapacityBytes: 10 << 30, DataFreeBytes: 6 << 30}}}})
	w.must(err)
	// The panel drops a report that it does not accept without an error.
	for _, s := range list {
		if w.count(`SELECT count(*) FROM servers.resource_samples WHERE server_id = $1 AND sampled_at = $2`, s.GetServerId(), w.Clock.Now()) != 1 {
			w.t.Fatal("the report was dropped")
		}
	}
}

func regexpOf(form string) *regexp.Regexp { return regexp.MustCompile(form) }
