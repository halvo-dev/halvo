package application_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/application"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The routes of nodes, eggs, databases and mounts on a whole panel that has
// the data set of the recordings (test/compat/testdata/RECORDING.md): what an
// answer of the original panel shows is created natively, in the order of its
// numbers, and then read back through the compatible API.

var fixtures = sync.OnceValue(func() map[string]coretest.Fixture {
	out := map[string]coretest.Fixture{}
	for _, f := range coretest.Fixtures(&testing.T{}) {
		out[f.Name()] = f
	}
	return out
})

// The recorded eggs need a daemon with NodeLink v1.13, which the panel does not
// accept yet. The tests of this package run as if it did.
func TestMain(m *testing.M) {
	infra.SupportedContractVersions = append([]string{infra.DeleteFilesContractVersion}, infra.SupportedContractVersions...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
	os.Exit(m.Run())
}

// databasePassword is the password of every seeded database.
const databasePassword = "CommittedPassword1"

type world struct {
	*paneltest.Panel
	t        *testing.T
	dialect  compat.Dialect
	root     paneltest.User
	admin    authz.Subject
	ids      *identity.Service
	services *core.Services
	keyID    string

	nodes, eggs, servers []string // by number - 1
	daemons              []*paneltest.Daemon

	maxAnswer int // of core.Config
}

func newWorld(t *testing.T, d compat.Dialect) *world {
	t.Helper()
	t.Parallel()
	return newWorldAlone(t, d)
}

// newWorldAlone is newWorld for a test that no other one may run beside.
func newWorldAlone(t *testing.T, d compat.Dialect) *world {
	t.Helper()
	w := &world{Panel: paneltest.New(t, paneltest.Options{}), t: t, dialect: d, keyID: ids.New(ids.Key)}
	w.root = w.CreateUser("root", true)
	w.admin = paneltest.Subject(w.root)
	numbers, err := identity.New(w.Pool, w.Clock, func(context.Context) (bool, error) { return true, nil })
	w.must(err)
	w.ids = numbers
	w.services = &core.Services{
		Logger: w.Logger, Clock: w.Clock, Identity: numbers,
		PublicURL: func(context.Context) (*url.URL, error) { return url.Parse("http://" + d.String() + ".example.com") },
		Auth:      w.App.Auth, Authz: w.App.Authz, Settings: w.App.Settings, AdminUsers: w.App.AdminUsers, Roles: w.App.Roles, Subusers: w.App.Subusers,
		Infra: w.App.Infra, Servers: w.App.Servers, Eggs: w.App.Eggs, Databases: w.App.Databases, Backups: w.App.Backups, Schedules: w.App.Schedules,
		Webhooks: w.App.Webhooks,
	}
	return w
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		var p *problem.Error
		if errors.As(err, &p) {
			w.t.Fatalf("%v: %s %+v", err, p.Detail, p.Fields)
		}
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

// tables is what the routes of this package can change besides Snapshot.
func (w *world) tables() string {
	w.t.Helper()
	var all strings.Builder
	for _, table := range []string{"infra.allocations", "infra.node_tags", "infra.mounts", "infra.mount_nodes", "infra.mount_eggs", "servers.server_mounts",
		"eggs.eggs", "databases.hosts", "databases.host_nodes", "databases.databases", "compat.locations"} {
		var rows string
		w.must(w.Pool.QueryRow(w.t.Context(), `SELECT coalesce(string_agg(r::text, '|' ORDER BY r::text), '') FROM `+table+` r`).Scan(&rows))
		all.WriteString(table + ": " + rows + "\n")
	}
	return all.String()
}

// number gives an entity its number, which is the next one of its kind.
func (w *world) number(kind identity.Kind, id string) int64 {
	w.t.Helper()
	assigned, err := w.ids.Assign(w.t.Context(), kind, id)
	w.must(err)
	return assigned[id].Number
}

// recorded returns the body of a recording of the dialect.
func (w *world) recorded(name string) object {
	w.t.Helper()
	f, ok := fixtures()[w.dialect.String()+" "+name]
	if !ok {
		w.t.Fatalf("no fixture %s", name)
	}
	data, err := json.Marshal(f.Response.Body) // a copy: the tests share the fixtures
	w.must(err)
	var out object
	w.must(json.Unmarshal(data, &out))
	return out
}

// object is a JSON object of an answer.
type object map[string]any

func (o object) attributes() object { return object(o["attributes"].(map[string]any)) } //nolint:forcetypeassert // of a recording

func (o object) list(names ...string) []object {
	for _, name := range names {
		o = object(o[name].(map[string]any)) //nolint:forcetypeassert // of a recording
	}
	var out []object
	for _, item := range o["data"].([]any) { //nolint:forcetypeassert // of a recording
		out = append(out, object(item.(map[string]any)).attributes()) //nolint:forcetypeassert // of a recording
	}
	return out
}

func (o object) json(t testing.TB) string {
	t.Helper()
	data, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (o object) text(name string) string {
	s, _ := o[name].(string)
	return s
}

func (o object) int(name string) int64 {
	n, _ := o[name].(float64)
	return int64(n)
}

// seedNodes creates the two nodes with their locations and allocations, and
// gives them the values of the recording.
func (w *world) seedNodes() {
	w.t.Helper()
	ctx := w.t.Context()
	tags := []string{"fra", "nyc"}
	for i, n := range w.recorded("A09/include").list() {
		address := "https://" + n.text("fqdn") + ":" + strconv.FormatInt(n.int("daemon_listen"), 10)
		node, enrollment, err := w.App.Infra.CreateNode(ctx, n.text("name"), address)
		w.must(err)
		d, _, err := w.EnrollWith(enrollment.Token)
		w.must(err)
		d.SystemInfo = paneltest.System()
		d.SystemInfo.MemoryBytes = uint64(n.int("memory")) << 20 //nolint:gosec // of a recording
		d.Contract = infra.DeleteFilesContractVersion            // the first one that runs the recorded eggs
		w.daemons = append(w.daemons, d)
		w.nodes = append(w.nodes, node.ID)
		w.number(identity.Node, node.ID)

		for _, a := range n.list("relationships", "allocations") {
			in := servers.NodeAllocationInput{IP: a.text("ip"), Ports: []string{strconv.FormatInt(a.int("port"), 10)}}
			if alias := a.text("alias"); alias != "" {
				in.Alias = &alias
			}
			_, err := w.App.Servers.CreateNodeAllocations(ctx, w.admin, node.ID, in, nil)
			w.must(err)
			var id string
			w.must(w.Pool.QueryRow(ctx, `SELECT id FROM infra.allocations WHERE node_id = $1 AND port = $2`, node.ID, a.int("port")).Scan(&id))
			if w.number(identity.Allocation, id) != a.int("id") {
				w.t.Fatalf("allocation %v: %s", a, id)
			}
		}
		_, err = d.HelloWith(&daemonv1.SftpInfo{Port: uint32(n.int("daemon_sftp")), HostKeyFingerprint: "SHA256:" + strings.Repeat("A", 43)}, 0) //nolint:gosec // of a recording
		w.must(err)
		w.report(i, n.int("disk"))

		upload, cpu := int32(n.int("upload_size")), int32(400) //nolint:gosec // of a recording
		update := servers.SettingsUpdate{Tags: &[]string{tags[i]}, UploadSFTP: nodesettings.UploadSFTPUpdate{UploadLimitMiB: &upload},
			Profile: infra.NodeProfileUpdate{CPUCapacityPercent: &cpu}}
		_, err = w.App.Servers.UpdateNodeSettings(ctx, w.admin, node.ID, update)
		w.must(err)
		w.number(identity.Location, tags[i])
	}
	if w.dialect == compat.Pterodactyl {
		for _, l := range w.recorded("A19/list").list() {
			w.exec(`INSERT INTO compat.locations (tag, long, created_at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, l.text("short"), l.text("long"), w.Clock.Now())
		}
	}
}

// report tells the panel the disk of a node.
func (w *world) report(node int, diskMiB int64) {
	w.t.Helper()
	d := w.daemons[node]
	_, err := w.App.NodeLink.Process(w.t.Context(), d.NodeID, int64(d.Epoch), &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ //nolint:gosec // epoch ≥ 1
		ResourceReport: &daemonv1.ResourceReport{SampledAt: timestamppb.New(w.Clock.Now()), Epoch: d.Epoch,
			Node: &daemonv1.NodeResources{MemoryTotalBytes: d.SystemInfo.MemoryBytes, MemoryAvailableBytes: d.SystemInfo.MemoryBytes,
				DataCapacityBytes: uint64(diskMiB) << 20, DataFreeBytes: uint64(diskMiB) << 20}}}}) //nolint:gosec // of a recording
	w.must(err)
}

// eggFile is an egg of a recording as the file that it was imported from.
func eggFile(egg object) []byte {
	config := egg["config"].(map[string]any) //nolint:forcetypeassert // of a recording
	script := egg["script"].(map[string]any) //nolint:forcetypeassert // of a recording
	encoded := func(v any) string {
		if l, ok := v.([]any); ok && len(l) == 0 {
			return "{}"
		}
		data, _ := json.Marshal(v)
		return string(data)
	}
	variables := []any{}
	for _, v := range egg.list("relationships", "variables") {
		rules := v["rules"]
		if list, ok := rules.([]any); ok {
			parts := make([]string, len(list))
			for i, r := range list {
				parts[i] = fmt.Sprint(r)
			}
			rules = strings.Join(parts, "|")
		}
		variables = append(variables, map[string]any{"name": v["name"], "description": v["description"], "env_variable": v["env_variable"], "default_value": v["default_value"],
			"user_viewable": v["user_viewable"], "user_editable": v["user_editable"], "rules": rules, "field_type": "text"})
	}
	slices.SortFunc(variables, func(a, b any) int { // the order that they were created in
		return -cmp.Compare(a.(map[string]any)["name"].(string), b.(map[string]any)["name"].(string)) //nolint:forcetypeassert // as above
	})
	data, _ := json.Marshal(map[string]any{
		"meta": map[string]any{"version": "PTDL_v2", "update_url": nil}, "exported_at": "2026-12-27T00:00:00+00:00", "name": egg["name"], "author": egg["author"],
		"description": egg["description"], "features": orDefault(egg["features"], []any{"eula"}), "docker_images": egg["docker_images"],
		"file_denylist": config["file_denylist"], "startup": egg["startup"],
		"config":    map[string]any{"files": encoded(config["files"]), "startup": encoded(config["startup"]), "logs": encoded(config["logs"]), "stop": config["stop"]},
		"scripts":   map[string]any{"installation": map[string]any{"script": script["install"], "container": script["container"], "entrypoint": script["entry"]}},
		"variables": variables,
	})
	return data
}

func orDefault(v, otherwise any) any {
	if v == nil {
		return otherwise
	}
	return v
}

// seedEggs imports the three eggs with their tags, which are the nests.
func (w *world) seedEggs() {
	w.t.Helper()
	list, tags := []object{}, []string{}
	if w.dialect == compat.Pelican {
		for _, egg := range w.recorded("A47/include").list() {
			list, tags = append(list, egg), append(tags, egg["tags"].([]any)[0].(string)) //nolint:forcetypeassert // of a recording
		}
	} else {
		// The variables are recorded for the eggs of the first nest.
		variables := w.recorded("A45/include").list()[0]["relationships"].(map[string]any)["variables"] //nolint:forcetypeassert // of a recording
		for _, nest := range w.recorded("A43/include").list() {
			for _, egg := range nest.list("relationships", "eggs") {
				egg["relationships"] = map[string]any{"variables": variables}
				list, tags = append(list, egg), append(tags, nest.text("name"))
			}
		}
	}
	for i, egg := range list {
		id := w.importEgg(eggFile(egg), tags[i])
		w.eggs = append(w.eggs, id)
		if w.number(identity.Egg, id) != egg.int("id") {
			w.t.Fatalf("egg %s", egg.text("name"))
		}
		w.number(identity.EggVariable, id+"/GREETING")
		w.number(identity.EggVariable, id+"/BUILD_NUMBER")
		w.number(identity.Nest, tags[i])
	}
}

func (w *world) importEgg(file []byte, tag string) string {
	w.t.Helper()
	preview, err := w.App.Eggs.ImportContent(w.t.Context(), w.admin, file)
	w.must(err)
	if preview.ErrorCount > 0 {
		w.t.Fatalf("import: %+v", preview)
	}
	saved, _, err := w.App.Eggs.Confirm(w.t.Context(), w.admin, preview.ID, eggs.ConfirmInput{})
	w.must(err)
	w.tagEgg(saved.ID, tag)
	return saved.ID
}

// tagEgg gives an egg its tags.
func (w *world) tagEgg(id string, tags ...string) {
	w.t.Helper()
	egg, err := w.App.Eggs.Get(w.t.Context(), w.admin, id)
	w.must(err)
	definition := egg.Definition
	definition.Tags = append([]string{}, tags...)
	_, err = w.App.Eggs.Update(w.t.Context(), w.admin, id, egg.Version, definition)
	w.must(err)
}

// seedServers creates the five servers of the recording with their
// allocations.
func (w *world) seedServers() {
	w.t.Helper()
	cookie := w.Login(w.root)
	allocation := func(number int64) string {
		id, ok, err := w.ids.NativeID(w.t.Context(), identity.Allocation, number)
		if err != nil || !ok {
			w.t.Fatalf("allocation %d: %v", number, err)
		}
		return id
	}
	for i, s := range []struct {
		name       string
		node       int
		primary    int64
		additional []string
	}{
		{"Alpha", 0, 1, []string{allocation(2)}}, {"Beta", 0, 3, []string{}}, {"Gamma", 0, 4, []string{}}, {"Delta", 1, 12, []string{}}, {"Epsilon", 0, 6, []string{}},
	} {
		res := w.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: cookie, Body: map[string]any{
			"name": s.name, "node_id": w.nodes[s.node], "egg": servers.EggByID, "egg_id": w.eggs[0], "limits": map[string]int{"memory_mib": 128, "cpu_percent": 50, "disk_mib": 1024},
			"allocations": map[string]any{"primary_id": allocation(s.primary), "additional_ids": s.additional}, "skip_install": true, "database_limit": 2}})
		if res.Status != http.StatusCreated {
			w.t.Fatalf("server %s: %d %s", s.name, res.Status, res.Body)
		}
		var created struct{ ID string }
		res.JSON(w.t, &created)
		w.servers = append(w.servers, created.ID)
		if w.number(identity.Server, created.ID) != int64(i+1) {
			w.t.Fatal("number of a server")
		}
	}
	w.exec(`UPDATE servers.servers SET provisioning = 'ready', install_state = 'skipped'`)
}

func (w *world) seed() *world {
	w.t.Helper()
	w.seedNodes()
	w.seedEggs()
	w.seedServers()
	return w
}

// send sends the request of a recording, changed by change, for a key of user
// with the scopes. Without scopes the key holds everything.
func (w *world) send(name string, user paneltest.User, change func(*coretest.Fixture), scopes ...permissions.Permission) *httptest.ResponseRecorder {
	w.t.Helper()
	f, ok := fixtures()[w.dialect.String()+" "+name]
	if !ok {
		w.t.Fatalf("no fixture %s", name)
	}
	if change != nil {
		change(&f)
	}
	if len(scopes) == 0 {
		scopes = permissions.All()
	}
	return f.Replay(w.t, application.New(w.services).Routes()[f.ID], func(c *coretest.World) {
		w.hold(c, user, scopes)
	})
}

// sendAs is send for a request that Halvo accepts.
func (w *world) sendAs(user paneltest.User, name string, scopes ...permissions.Permission) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.send(name, user, native, scopes...)
}

// call sends any request to a route, for a key of the root admin.
func (w *world) call(route, method, path string, body any) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.callAs(w.root, route, method, path, body)
}

func (w *world) callAs(user paneltest.User, route, method, path string, body any, scopes ...permissions.Permission) *httptest.ResponseRecorder {
	w.t.Helper()
	f := coretest.Fixture{Panel: w.dialect.String(), ID: route, Case: method + " " + path}
	f.Request.Method = method
	f.Request.Path, f.Request.Query, _ = strings.Cut("/api/application"+path, "?")
	if body != nil {
		data, err := json.Marshal(body)
		w.must(err)
		f.Request.Body = data
	}
	if len(scopes) == 0 {
		scopes = permissions.All()
	}
	return f.Replay(w.t, application.New(w.services).Routes()[route], func(c *coretest.World) {
		w.hold(c, user, scopes)
	})
}

// hold makes the key of c one of user. Its ID has the form that the activity
// log asks for, and the cause of an internal error is in the output of the test.
func (w *world) hold(c *coretest.World, user paneltest.User, scopes []permissions.Permission) {
	c.Hold(auth.KeyApplication, scopes...)
	c.Key.ID, c.Key.User = w.keyID, auth.User{ID: user.ID, RootAdmin: user.Root}
	// A change of an account looks for the key and its user again.
	w.exec(`INSERT INTO auth.api_keys (id, kind, user_id, prefix, key_sha256, password_sha256, description, scopes, created_at)
SELECT $1, 'application', id, 'worldkey', sha256('world'), sha256(convert_to(password_hash, 'UTF8')), 'World', '{admin.users.read}', now() FROM auth.users WHERE id = $2
ON CONFLICT (id) DO UPDATE SET user_id = EXCLUDED.user_id, password_sha256 = EXCLUDED.password_sha256`, w.keyID, user.ID)
	w.must(w.Pool.QueryRow(w.t.Context(), `SELECT auth_version FROM auth.users WHERE id = $1`, user.ID).Scan(&c.Key.AuthVersion))
	c.Config.Authz, c.Config.MaxAnswerBytes = w.App.Authz, w.maxAnswer
	c.Config.Logger = slog.New(slog.NewTextHandler(w.t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn}))
}

// answer is a body with its status.
func answer(t testing.TB, res *httptest.ResponseRecorder, status int) object {
	t.Helper()
	if res.Code != status {
		t.Fatalf("status %d, want %d: %s", res.Code, status, res.Body)
	}
	if res.Body.Len() == 0 {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// refused checks the status and the code of an error, and its field if there
// is one.
func refused(t testing.TB, res *httptest.ResponseRecorder, status int, code, field string) {
	t.Helper()
	var body struct {
		Errors []struct {
			Code string
			Meta struct {
				Field string `json:"source_field"`
			}
		}
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || res.Code != status || len(body.Errors) == 0 || body.Errors[0].Code != code || body.Errors[0].Meta.Field != field {
		t.Errorf("%d %s, want %d %s %q", res.Code, res.Body, status, code, field)
	}
}

// replay sends the request of a recording and compares the answer with it.
func (w *world) replay(name string) {
	w.t.Helper()
	w.replayWith(name, nil, nil)
}

// replayWith is replay for a request that change adapts and a recording that
// expect adapts.
func (w *world) replayWith(name string, change func(*coretest.Fixture), expect func(want object)) {
	w.t.Helper()
	f := fixtures()[w.dialect.String()+" "+name]
	pending := w.serversPending()
	res := w.send(name, w.root, func(f *coretest.Fixture) {
		if pending {
			f.Request.Query = withoutServers(f.Request.Query)
		}
		if change != nil {
			change(f)
		}
	})
	if res.Code != f.Response.Status {
		w.t.Errorf("%s: status %d, want %d: %s", name, res.Code, f.Response.Status, res.Body)
		return
	}
	if f.Response.Body == nil {
		if res.Body.Len() > 0 {
			w.t.Errorf("%s: %s", name, res.Body)
		}
		return
	}
	var got, want any
	w.must(json.Unmarshal(res.Body.Bytes(), &got))
	recorded, _ := json.Marshal(f.Response.Body)
	w.must(json.Unmarshal(recorded, &want))
	if expect != nil {
		expect(want.(map[string]any)) //nolint:forcetypeassert // an object
	}
	compare(w.t, name, "", got, w.expected(want, pending))
}

// serversPending reports whether TASK-0528 has not brought the servers of an
// answer yet. The recordings are compared without them until then.
func (w *world) serversPending() bool {
	w.t.Helper()
	return w.call("A11", http.MethodGet, "/nodes/1?include=servers", nil).Code == http.StatusNotImplemented
}

func withoutServers(query string) string {
	parts := strings.Split(query, "&")
	for i, part := range parts {
		if names, ok := strings.CutPrefix(part, "include="); ok {
			parts[i] = "include=" + strings.Join(slices.DeleteFunc(strings.Split(names, ","), func(n string) bool { return n == "servers" || n == "server" }), ",")
		}
	}
	return strings.TrimSuffix(strings.Join(parts, "&"), "include=")
}

// expected is a recorded value as Halvo answers it: the differences that
// SPEC-0016 and TASK-0529 name.
func (w *world) expected(v any, pending bool) any {
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = w.expected(v[i], pending)
		}
	case map[string]any:
		attributes, _ := v["attributes"].(map[string]any)
		if attributes != nil {
			switch v["object"] {
			case "node":
				attributes["scheme"], attributes["daemon_base"] = "https", "/var/lib/halvod"
				for _, leftOver := range []string{"sum_memory", "sum_disk", "servers_sum_memory", "servers_sum_disk", "servers_sum_cpu", "mounts", "pivot"} {
					delete(attributes, leftOver) // of a query of the original panel
				}
			case "nest": // a tag has neither
				attributes["author"], attributes["description"] = "", nil
			case "egg":
				w.expectedEgg(attributes)
			case "server_database": // the panel names both
				attributes["database"], attributes["username"] = schemaForm, usernameForm
			case "database_password":
				attributes["password"] = regexp.MustCompile("^" + databasePassword + "$")
			}
			if relations, ok := attributes["relationships"].(map[string]any); ok && pending {
				delete(relations, "servers")
				if delete(relations, "server"); len(relations) == 0 {
					delete(attributes, "relationships")
				}
			}
		}
		for k := range v {
			v[k] = w.expected(v[k], pending)
		}
	}
	return v
}

// expectedEgg changes an egg of Pelican: the variables have the order of their
// field sort, and the address of the default allocation has its later name.
func (w *world) expectedEgg(egg object) {
	if w.dialect != compat.Pelican {
		return
	}
	if relations, ok := egg["relationships"].(map[string]any); ok {
		if variables, ok := relations["variables"].(map[string]any); ok {
			bySort(variables["data"], func(v any) any { return v.(map[string]any)["attributes"] }) //nolint:forcetypeassert // of a recording
		}
	}
	data, err := json.Marshal(egg["config"])
	w.must(err)
	var config any
	w.must(json.Unmarshal([]byte(laterNames(string(data))), &config))
	egg["config"] = config
}

func laterNames(config string) string {
	return strings.ReplaceAll(config, "server.build.default.port", "server.allocations.default.port")
}

// bySort sorts recorded variables by their field sort.
func bySort(list any, fields func(v any) any) {
	number := func(v any) float64 { return fields(v).(map[string]any)["sort"].(float64) }          //nolint:forcetypeassert // of a recording
	slices.SortFunc(list.([]any), func(a, b any) int { return cmp.Compare(number(a), number(b)) }) //nolint:forcetypeassert // of a recording
}

var (
	schemaForm   = regexp.MustCompile(`^s[0-9a-z]+_shop$|^s[0-9a-z]+_world$`)
	usernameForm = regexp.MustCompile(`^u[0-9a-z]+_[0-9A-Za-z]+$`)
)

// own are the values that every panel has its own of, with their form.
var own = map[string]*regexp.Regexp{
	"uuid":          regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`),
	"P_SERVER_UUID": regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`),
	"identifier":    regexp.MustCompile(`^[0-9a-f]{8}$`),
	"created_at":    regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\+00:00|\.\d{6}Z)$`),
	"updated_at":    regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\+00:00|\.\d{6}Z)$`),
	"exported_at":   regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\+00:00|Z)$`),
}

// compare reports every place where got is not want: the names of the fields,
// their types and their values.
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
			switch form := own[k]; {
			case !ok:
				t.Errorf("%s: %s.%s is missing, want %v", name, at, k, v)
			case form != nil:
				a, _ := value.(string)
				b, _ := v.(string)
				if !form.MatchString(a) || len(a) != len(b) {
					t.Errorf("%s: %s.%s = %v, recorded %v", name, at, k, value, v)
				}
			default:
				compare(t, name, at+"."+k, value, v)
			}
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

// role makes a user who may have an application key and holds the permissions
// on some nodes: a role that is not for every node cannot have the ones that
// belong to no node. A key has nothing without the permission for API keys on
// every node, whatever its creator may do besides.
func (w *world) role(name string, nodes authz.NodeScope, list ...permissions.Permission) paneltest.User {
	w.t.Helper()
	u, names := w.CreateUser(name, false), make([]string, 0, len(list))
	for _, p := range list {
		if nodes.All || authz.NodeScoped(p) {
			names = append(names, string(p))
		}
	}
	keys, everywhere := name+" keys", authz.AllNodes()
	roles := make([]string, 0, 2)
	for _, in := range []authz.RoleInput{
		{Name: &name, Permissions: &names, Nodes: &nodes}, {Name: &keys, Permissions: &[]string{string(permissions.AdminApiKeysManage)}, Nodes: &everywhere},
	} {
		role, err := w.App.Roles.Create(w.t.Context(), w.admin, in)
		w.must(err)
		roles = append(roles, role.ID)
	}
	_, err := w.App.Roles.AssignRoles(w.t.Context(), w.admin, u.ID, roles)
	w.must(err)
	return u
}

func both(t *testing.T, test func(t *testing.T, d compat.Dialect)) {
	t.Helper()
	t.Parallel()
	for _, d := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
		t.Run(d.String(), func(t *testing.T) { test(t, d) })
	}
}

// native is a request of a recording for an address that Halvo accepts: http
// is only for a node on the same machine.
func native(f *coretest.Fixture) {
	f.Request.Body = bytes.ReplaceAll(f.Request.Body, []byte(`"scheme": "http"`), []byte(`"scheme": "https"`))
	f.Request.Body = bytes.ReplaceAll(f.Request.Body, []byte(`"scheme":"http"`), []byte(`"scheme":"https"`))
}

// body returns a change of fields in the body of a recorded request; nil
// removes one.
func body(t testing.TB, fields map[string]any) func(*coretest.Fixture) {
	return func(f *coretest.Fixture) {
		native(f)
		var in map[string]any
		if err := json.Unmarshal(f.Request.Body, &in); err != nil {
			t.Fatal(err)
		}
		for k, v := range fields {
			if v == nil {
				delete(in, k)
			} else {
				in[k] = v
			}
		}
		f.Request.Body, _ = json.Marshal(in)
	}
}
