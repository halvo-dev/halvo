package client_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/daemonapi"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// everyFile are the native permissions on files.
var everyFile = []string{"server.files.read", "server.files.read_content", "server.files.create", "server.files.update", "server.files.delete", "server.files.archive"}

// except is list without some of its permissions.
func except(list []string, without ...string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(p string) bool { return slices.Contains(without, p) })
}

// only makes a user a subuser of Alpha with exactly these permissions.
func (w *world) only(u paneltest.User, list ...string) {
	w.t.Helper()
	w.exec(`DELETE FROM authz.subusers WHERE server_id = $1 AND user_id = $2`, w.servers["Alpha"], u.ID)
	w.subuser("Alpha", u, list...)
}

// The files of a server answer as recorded, one request after the other as
// the recording made them, and each of them reaches the node with the
// operations of its route and nothing else.
//
// Task: TASK-0531 AC-01
// Task: TASK-0531 AC-02
func TestFilesAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		routes := map[string][]string{}
		for _, r := range compat.Routes() {
			routes[r.ID] = r.Daemon
		}
		properties := w.recorded("C28/root").list()[2]
		node.put("server.properties", strings.Repeat("a", int(properties["size"].(float64))))
		// The time of a change is also the one of the creation, which the node
		// does not know, and a file has the time of the test.
		replay := func(name string, u paneltest.User, adapt func(want object)) {
			t.Helper()
			node.take()
			w.replay(t, name, u, func(want object) {
				items := []object{want}
				if want["data"] != nil {
					items = want.list()
				} else if want["attributes"] != nil {
					items = []object{want.attributes()}
				}
				for _, item := range items {
					if item["modified_at"] == nil {
						continue
					}
					item["modified_at"] = regexpOf(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\+00:00$`)
				}
				if adapt != nil {
					adapt(want)
				}
			})
			route, _, _ := strings.Cut(name, "/")
			for _, operation := range node.operations() {
				if !slices.Contains(routes[route], operation) && (route != "C34" || operation != "listEntries") {
					t.Errorf("%s: calls %s", name, operation)
				}
			}
		}
		replay("C28/root", w.owner, nil)
		replay("C28/directory", w.owner, nil)
		replay("C28/subuser", w.member, nil)
		w.replayText(t, "C29/text", w.owner)
		// The contract has one answer for everything that a node does not have,
		// without the class of the exception.
		replay("C29/not-found", w.owner, func(want object) {
			e := want["errors"].([]any)[0].(map[string]any)
			e["code"], e["detail"] = "HttpException", "An unexpected error was encountered while processing this request, please try again."
		})
		replay("C33/new", w.owner, nil)
		if got := node.tree()["notes.txt"]; got != "one\ntwo\n" {
			t.Errorf("notes.txt is %q", got)
		}
		replay("C32/copy", w.owner, nil)
		replay("C31/rename", w.owner, nil)
		replay("C38/chmod", w.owner, nil)
		if e := node.files["renamed.txt"]; e.mode != "0600" || e.content != "one\ntwo\n" {
			t.Errorf("renamed.txt is %+v", e)
		}
		archive := w.Clock.Now().UTC().Format("archive-2006-01-02T150405Z.tar.gz")
		replay("C34/compress", w.owner, func(want object) {
			want.attributes()["name"], want.attributes()["size"] = archive, float64(len(node.tree()[archive]))
		})
		if got := node.tree()[archive]; got != "tar.gz:notes.txt,renamed.txt" {
			t.Errorf("the archive has %q", got)
		}
		recorded := w.recorded("C34/compress").attributes().text("name")
		res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/files/decompress", strings.ReplaceAll(string(w.fixture("C35/decompress").Request.Body), recorded, archive))
		if res.Status != http.StatusNoContent || len(res.Body) > 0 || node.tree()["renamed.txt"] != "extracted" {
			t.Errorf("C35/decompress: %d %s, %v", res.Status, res.Body, node.tree())
		}
		replay("C39/pull", w.owner, nil)
		if got := node.tree()["pulled.txt"]; !strings.HasPrefix(got, "https://raw.githubusercontent.com/") {
			t.Errorf("pulled.txt is %q", got)
		}
		node.put(recorded, "")
		replay("C36/delete", w.owner, nil)
		replay("C37/create", w.owner, nil)
		replay("C33/overwrite", w.owner, nil)
		want := map[string]string{"logs/": "", "maps/": "", "logs/latest.log": "hello world", "notes.txt": "three\n", archive: "tar.gz:notes.txt,renamed.txt",
			"serve.sh": node.files["serve.sh"].content, "server.properties": node.files["server.properties"].content, "world.bin": ""}
		if got := node.tree(); !maps.Equal(got, want) {
			t.Errorf("the node has %v, want %v", got, want)
		}
		// Both dialects answer in JSON; the recorded web server of
		// Pterodactyl did not.
		refused(t, "C33/too-large", w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/files/write?file=/big.bin", strings.Repeat("a", 4<<20+1)),
			http.StatusRequestEntityTooLarge, "PostTooLargeException", "The POST data is too large.")
		if _, there := node.tree()["big.bin"]; there {
			t.Error("a part of the file is there")
		}
	})
}

// replayText is replay for an answer that is no JSON.
func (w *world) replayText(t testing.TB, name string, u paneltest.User) {
	t.Helper()
	f := w.fixture(name)
	res := w.send(t, u, f.Request.Method, f.Request.Path+"?"+f.Request.Query, nil)
	media := res.Header.Get("Content-Type")
	if res.Status != f.Response.Status || string(res.Body) != *f.Response.BodyText || media != f.Response.Headers["content-type"] {
		t.Errorf("%s: %d %s %q", name, res.Status, media, res.Body)
	}
}

// The answer says UTF-8 for every file, as recorded; a file that is something
// else still passes byte for byte, both ways.
//
// Task: TASK-0531 AC-01
func TestFilesThatAreNotUTF8(t *testing.T) {
	var every [256]byte
	for i := range every {
		every[i] = byte(i)
	}
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		for name, content := range map[string]string{"every byte": string(every[:]), "Latin-1": "motd=Gr\xfc\xdfe\r\n", "UTF-16": "\xff\xfea\x00\n\x00", "half a character": "a\xc3"} {
			res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/files/write?file=/bytes", content)
			if got := node.tree()["bytes"]; res.Status != http.StatusNoContent || got != content {
				t.Errorf("%s: write answers %d, and the node has %q", name, res.Status, got)
			}
			res = w.send(t, w.owner, http.MethodGet, w.path("Alpha")+"/files/contents?file=/bytes", nil)
			if string(res.Body) != content || res.Header.Get("Content-Type") != "text/plain; charset=utf-8" || res.Header.Get("Content-Length") != strconv.Itoa(len(content)) {
				t.Errorf("%s: read answers %d %v %q", name, res.Status, res.Header, res.Body)
			}
		}
	})
}

// A server that cannot be used answers as recorded, and the node hears
// nothing.
//
// Task: TASK-0531 AC-01
func TestFileStatesAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := newFileWorld(t, d)
		beta := w.servers["Beta"]
		for _, c := range []struct{ name, set, unset string }{
			{"installing", `UPDATE servers.servers SET install_state = 'running' WHERE id = $1`, `UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1`},
			{"restoring", `UPDATE servers.servers SET restore_state = 'running' WHERE id = $1`, `UPDATE servers.servers SET restore_state = NULL WHERE id = $1`},
			{"suspended", `UPDATE servers.servers SET suspended_at = now() WHERE id = $1`, `UPDATE servers.servers SET suspended_at = NULL WHERE id = $1`},
			{"node-maintenance", `UPDATE infra.nodes SET maintenance_mode = true WHERE id = (SELECT node_id FROM servers.servers WHERE id = $1)`,
				`UPDATE infra.nodes SET maintenance_mode = false WHERE id = (SELECT node_id FROM servers.servers WHERE id = $1)`},
			{"transferring", insertTransfer, `DELETE FROM servers.transfers WHERE server_id = $1`},
			{"daemon-offline", `UPDATE infra.nodes SET last_seen_at = NULL WHERE id = (SELECT node_id FROM servers.servers WHERE id = $1)`,
				`UPDATE infra.nodes SET last_seen_at = now() WHERE id = (SELECT node_id FROM servers.servers WHERE id = $1)`},
		} {
			w.exec(c.set, beta)
			f := w.fixture("C28/" + c.name)
			e := f.Response.Body.(map[string]any)["errors"].([]any)[0].(map[string]any)
			res := w.send(t, w.owner, http.MethodGet, w.path("Beta")+"/files/list?directory=/", nil)
			if c.name == "daemon-offline" && d == compat.Pelican {
				e["code"] = "HttpException" // as everywhere, see TestServersThatCannotAnswer
			}
			refused(t, c.name, res, f.Response.Status, e["code"].(string), e["detail"].(string))
			w.exec(c.unset, beta)
		}
	})
}

// fileRoutes are requests to every route that reaches the node, about the
// file %s in the directory %d, with what the node gets.
var fileRoutes = []struct {
	name, method, path string
	body               any
	operation          string
	field              string
}{
	{"list", http.MethodGet, "/files/list?directory=%p", nil, "listEntries", "directory"},
	{"read", http.MethodGet, "/files/contents?file=%p", nil, "readContent", "file"},
	{"rename from", http.MethodPut, "/files/rename", map[string]any{"root": "%d", "files": []any{map[string]string{"from": "serve.sh", "to": "a"}, map[string]string{"from": "%s", "to": "b"}}}, "moveEntries", "files.1"},
	{"rename to", http.MethodPut, "/files/rename", map[string]any{"root": "%d", "files": []any{map[string]string{"from": "logs", "to": "%s"}}}, "moveEntries", "files.0"},
	{"copy", http.MethodPost, "/files/copy", map[string]any{"location": "%p"}, "copyFile", "location"},
	{"write", http.MethodPost, "/files/write?file=%p", "text", "writeContent", "file"},
	{"compress", http.MethodPost, "/files/compress", map[string]any{"root": "%d", "files": []string{"serve.sh", "%s"}}, "createArchive", "files.1"},
	{"decompress", http.MethodPost, "/files/decompress", map[string]any{"root": "%d", "file": "%s"}, "extractArchive", "file"},
	{"delete", http.MethodPost, "/files/delete", map[string]any{"root": "%d", "files": []string{"%s"}}, "deleteEntries", "files.0"},
	{"folder", http.MethodPost, "/files/create-folder", map[string]any{"root": "%d", "name": "%s"}, "createDirectory", "name"},
	{"chmod", http.MethodPost, "/files/chmod", map[string]any{"root": "%d", "files": []any{map[string]string{"file": "%s", "mode": "777"}}}, "changeMode", "files.0.file"},
}

// about is v with the file name in directory.
func about(v any, directory, name string) any {
	switch v := v.(type) {
	case string:
		return strings.NewReplacer("%p", directory+name, "%d", directory, "%s", name).Replace(v)
	case []string:
		out := []string{}
		for _, s := range v {
			out = append(out, about(s, directory, name).(string))
		}
		return out
	case []any:
		out := []any{}
		for _, item := range v {
			out = append(out, about(item, directory, name))
		}
		return out
	case map[string]string:
		out := map[string]string{}
		for k, s := range v {
			out[k] = about(s, directory, name).(string)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, item := range v {
			out[k] = about(item, directory, name)
		}
		return out
	}
	return v
}

// A path that leaves the server is a text like any other for the panel: the
// node gets it as it was sent and refuses it, and the answer names the field
// of the request. Nothing changes.
//
// Task: TASK-0531 AC-02 (S-12)
func TestAttackFilePaths(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		before := node.tree()
		for _, hostile := range []string{"../../etc/passwd", "logs/../../x", "a//b", "logs/./latest.log", `..\x`, "..", "$(id)/../x"} {
			for _, r := range fileRoutes {
				node.take()
				moved := node.files["serve.sh"]
				res := w.send(t, w.owner, r.method, w.path("Alpha")+about(r.path, "/", hostile).(string), about(r.body, "/", hostile))
				var body struct {
					Errors []struct {
						Code string
						Meta struct {
							SourceField string `json:"source_field"`
						}
					}
				}
				res.JSON(t, &body)
				if res.Status != http.StatusUnprocessableEntity || len(body.Errors) != 1 || body.Errors[0].Code != "ValidationException" || body.Errors[0].Meta.SourceField != r.field {
					t.Errorf("%s of %q: %d %s", r.name, hostile, res.Status, res.Body)
				}
				if r.name == "rename from" { // the first of the two was fine and has happened
					node.mu.Lock()
					if _, ok := node.files["a"]; !ok {
						t.Errorf("%s of %q: the other file is not renamed", r.name, hostile)
					}
					delete(node.files, "a")
					node.files["serve.sh"] = moved
					node.mu.Unlock()
				}
				calls := node.take()
				if len(calls) != 1 || calls[0].operation != r.operation {
					t.Errorf("%s of %q: %+v", r.name, hostile, calls)
					continue
				}
				if sent := calls[0].query.Get("path") + calls[0].body; !strings.Contains(sent, strings.ReplaceAll(hostile, `\`, `\\`)) && !strings.Contains(sent, hostile) {
					t.Errorf("%s: the node got %q for %q", r.name, sent, hostile)
				}
			}
		}
		if got := node.tree(); !maps.Equal(got, before) {
			t.Errorf("the node has %v, want %v", got, before)
		}
	})
}

// "notes", "notes " and one with a line break are three files, and a request
// about one of them never reaches another, whatever way the name takes.
//
// Task: TASK-0531 AC-02 (D22, S-12)
func TestAttackSpacesInNames(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		for _, name := range []string{"notes ", " notes", "notes\n", "\tnotes"} {
			for _, r := range fileRoutes[1:] {
				if r.name == "rename to" || r.name == "decompress" {
					continue // the first makes the file, the other reads it as an archive
				}
				node.put("notes", "keep me")
				node.put(name, "the other")
				node.take()
				res := w.send(t, w.owner, r.method, w.path("Alpha")+about(r.path, "/", name).(string), about(r.body, "/", name))
				calls := node.take()
				quoted, _ := json.Marshal(name)
				if len(calls) == 0 || calls[0].query.Get("path") != name && !strings.Contains(calls[0].body, string(quoted)) {
					t.Errorf("%s of %q: %d %s, %+v", r.name, name, res.Status, res.Body, calls)
				}
				if got := node.tree()["notes"]; got != "keep me" {
					t.Errorf("%s of %q: the file without it has %q", r.name, name, got)
				}
			}
			// So does a directory, in the query and in the root.
			node.mu.Lock()
			node.files["logs"], node.files[name] = entry{dir: true}, entry{dir: true}
			node.files["logs/a"], node.files[name+"/a"] = entry{content: "keep me"}, entry{content: "the other"}
			node.mu.Unlock()
			if res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/files/delete", map[string]any{"root": "/" + name, "files": []string{"a"}}); res.Status != http.StatusNoContent {
				t.Errorf("in %q: %d %s", name, res.Status, res.Body)
			}
			if _, there := node.tree()[name+"/a"]; there || node.tree()["logs/a"] != "keep me" {
				t.Errorf("in %q: %v", name, node.tree())
			}
		}
	})
}

// A request about a file without a name is refused: it would be one about
// the directory.
//
// Task: TASK-0531 AC-02
func TestAttackFileWithoutAName(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		for _, name := range []string{"", "/", "//"} {
			for _, r := range fileRoutes[2:] {
				if r.name == "write" {
					continue // the node decides about its own root
				}
				res := w.send(t, w.owner, r.method, w.path("Alpha")+r.path, about(r.body, "", name))
				if res.Status != http.StatusUnprocessableEntity || strings.Count(string(res.Body), `"code"`) != 1 ||
					!strings.Contains(string(res.Body), "field is required.") && !strings.Contains(string(res.Body), "must be a string.") {
					t.Errorf("%s of %q: %d %s", r.name, name, res.Status, res.Body)
				}
			}
		}
		many := slices.Repeat([]string{"a"}, 101)
		for _, files := range [][]string{{}, many} {
			res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/files/delete", map[string]any{"root": "/", "files": files})
			if res.Status != http.StatusUnprocessableEntity {
				t.Errorf("%d files: %d %s", len(files), res.Status, res.Body)
			}
		}
		if calls := node.take(); len(calls) > 0 {
			t.Errorf("the node got %+v", calls)
		}
	})
}

// A file that the egg keeps from the users of a server stays denied on every
// way to it, for a subuser with every permission as for the owner: no key
// has the right to pass over that.
//
// Task: TASK-0531 AC-02
func TestAttackDeniedFiles(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		w.only(w.member, everyFile...)
		node.put(denied, "password")
		for _, u := range []paneltest.User{w.owner, w.member} {
			for _, r := range fileRoutes[1:] {
				if r.name == "rename from" {
					continue // its first file is fine; "rename to" is the same way
				}
				node.take()
				res := w.send(t, u, r.method, w.path("Alpha")+about(r.path, "/", denied).(string), about(r.body, "/", denied))
				refused(t, r.name, res, http.StatusForbidden, "AccessDeniedHttpException", forbidden)
				if strings.Contains(string(res.Body), "password") || len(node.take()) == 0 {
					t.Errorf("%s: the node did not decide: %s", r.name, res.Body)
				}
			}
			for _, r := range []struct {
				method, path string
				body         any
			}{
				{http.MethodPut, "/files/rename", map[string]any{"root": "/", "files": []any{map[string]string{"from": denied, "to": "a"}}}},
				{http.MethodPost, "/files/pull", map[string]any{"url": "https://example.com/a", "directory": "/", "filename": denied, "foreground": true}},
			} {
				refused(t, r.path, w.send(t, u, r.method, w.path("Alpha")+r.path, r.body), http.StatusForbidden, "AccessDeniedHttpException", forbidden)
			}
		}
		if got := node.tree()[denied]; got != "password" {
			t.Errorf("the file has %q", got)
		}
	})
}

// A write is a new file with one permission and a changed one with another,
// and the answer does not say more than that.
//
// Task: TASK-0531 AC-02 (S-01, S-02)
func TestAttackWriteWithOnePermission(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		const create, update = "server.files.create", "server.files.update"
		for _, c := range []struct {
			name  string
			perms []string
			file  string
			ok    bool
			modes string
		}{
			{"a new file with create", []string{create}, "new.txt", true, "create"},
			{"a file that is there with create", []string{create}, "serve.sh", false, "create"},
			{"a new file with update", []string{update}, "new.txt", false, "replace"},
			{"a file that is there with update", []string{update}, "serve.sh", true, "replace"},
			{"a new file with both", []string{create, update}, "new.txt", true, "replace create"},
			{"a file that is there with both", []string{create, update}, "serve.sh", true, "replace"},
			{"a new file with neither", except(everyFile, create, update), "new.txt", false, ""},
			{"a file that is there with neither", except(everyFile, create, update), "serve.sh", false, ""},
		} {
			w.only(w.member, c.perms...)
			node.mu.Lock()
			delete(node.files, "new.txt")
			node.mu.Unlock()
			node.put("serve.sh", "old")
			node.take()
			res := w.send(t, w.member, http.MethodPost, w.path("Alpha")+"/files/write?file=/"+c.file, "text")
			modes := []string{}
			for _, call := range node.take() {
				modes = append(modes, call.query.Get("mode"))
			}
			if got := strings.Join(modes, " "); got != c.modes {
				t.Errorf("%s: the node was asked to %q, want %q", c.name, got, c.modes)
			}
			if !c.ok {
				refused(t, c.name, res, http.StatusForbidden, "AccessDeniedHttpException", forbidden)
			} else if res.Status != http.StatusNoContent {
				t.Errorf("%s: %d %s", c.name, res.Status, res.Body)
			}
			if got := node.tree()[c.file]; (got == "text") != c.ok {
				t.Errorf("%s: the file has %q", c.name, got)
			}
		}
		w.only(w.member, create, update)
		if res := w.send(t, w.member, http.MethodPost, w.path("Alpha")+"/files/write?file=/none/new.txt", "text"); res.Status == http.StatusNoContent {
			t.Errorf("a file in a directory that is not there: %d", res.Status)
		}
	})
}

// An archive is extracted over the files that are there, so it needs the
// permission to change files besides those to extract and to create.
//
// Task: TASK-0531 AC-02 (S-01, S-02)
func TestAttackDecompressReplacesFiles(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		const archive, create, update = "server.files.archive", "server.files.create", "server.files.update"
		extract := func(perms ...string) paneltest.Response {
			w.only(w.member, perms...)
			node.put("a.zip", "zip:serve.sh")
			node.put("serve.sh", "old")
			node.take()
			return w.send(t, w.member, http.MethodPost, w.path("Alpha")+"/files/decompress", map[string]any{"root": "/", "file": "a.zip"})
		}
		for _, missing := range []string{archive, create, update} {
			res := extract(except(everyFile, missing)...)
			refused(t, "without "+missing, res, http.StatusForbidden, "AccessDeniedHttpException", forbidden)
			if calls := node.take(); len(calls) > 0 || node.tree()["serve.sh"] != "old" {
				t.Errorf("without %s: %+v, %v", missing, calls, node.tree())
			}
		}
		res := extract(archive, create, update)
		calls := node.take()
		if res.Status != http.StatusNoContent || node.tree()["serve.sh"] != "extracted" || len(calls) != 1 || calls[0].perms != "files.archive files.create files.update" {
			t.Errorf("%d %s, %+v, %v", res.Status, res.Body, calls, node.tree())
		}
	})
}

// An answer of the node that is not whole, or that says that something was
// not done, is never an answer to the client that looks like a success.
//
// Task: TASK-0531 AC-01
func TestAttackPartialFileAnswers(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		one := `{"addressable":true,"mode":"0644","modified_at":"2026-12-01T00:00:00Z","name":"a","size":1,"type":"file"}`
		text := func(s string) func(http.ResponseWriter) {
			return func(rw http.ResponseWriter) { _, _ = rw.Write([]byte(s)) }
		}
		list := w.path("Alpha") + "/files/list?directory=/"
		remove := map[string]any{"root": "/", "files": []string{"a", "b"}}
		for _, c := range []struct {
			name, operation, answer string
			method, path            string
			body                    any
			status                  int
		}{
			{"a list with more entries", "listEntries", `{"path":".","entries":[` + one + `],"truncated":true}`, http.MethodGet, list, nil, http.StatusBadRequest},
			{"a list that breaks off", "listEntries", `{"path":".","entries":[` + one, http.MethodGet, list, nil, http.StatusInternalServerError},
			{"a list that says nothing about more", "listEntries", `{"path":".","entries":[` + one + `]}`, http.MethodGet, list, nil, http.StatusInternalServerError},
			{"a list with too many entries", "listEntries", `{"path":".","entries":[` + strings.Repeat(one+",", 5000) + one + `],"truncated":false}`, http.MethodGet, list, nil, http.StatusInternalServerError},
			{"a mode that is none", "listEntries", `{"path":".","entries":[` + strings.ReplaceAll(one, "0644", "rw") + `],"truncated":false}`, http.MethodGet, list, nil, http.StatusInternalServerError},
			{"an entry without a name", "listEntries", `{"path":".","entries":[` + strings.Replace(one, `"name":"a",`, "", 1) + `],"truncated":false}`, http.MethodGet, list, nil, http.StatusInternalServerError},
			{"an entry without a size", "listEntries", `{"path":".","entries":[` + strings.Replace(one, `"size":1,`, "", 1) + `],"truncated":false}`, http.MethodGet, list, nil, http.StatusInternalServerError},
			{"an entry with a size below zero", "listEntries", `{"path":".","entries":[` + strings.Replace(one, `"size":1`, `"size":-1`, 1) + `],"truncated":false}`, http.MethodGet, list, nil, http.StatusInternalServerError},
			{"an entry without a type", "listEntries", `{"path":".","entries":[` + strings.Replace(one, `,"type":"file"`, "", 1) + `],"truncated":false}`, http.MethodGet, list, nil, http.StatusInternalServerError},
			{"an entry of a kind that nobody knows", "listEntries", `{"path":".","entries":[` + strings.Replace(one, `"type":"file"`, `"type":"door"`, 1) + `],"truncated":false}`, http.MethodGet, list, nil, http.StatusInternalServerError},
			{"an entry without a time", "listEntries", `{"path":".","entries":[` + strings.Replace(one, `"modified_at":"2026-12-01T00:00:00Z",`, "", 1) + `],"truncated":false}`, http.MethodGet, list, nil, http.StatusInternalServerError},
			{"an answer for one of two files", "deleteEntries", `{"results":[{"path":"a","deleted_entries":1,"error":null,"partial":false}]}`, http.MethodPost, w.path("Alpha") + "/files/delete", remove, http.StatusInternalServerError},
			{"a file without a result", "deleteEntries", `{"results":[{"path":"a","deleted_entries":1,"error":null,"partial":false},{"path":"b","deleted_entries":0,"partial":false}]}`,
				http.MethodPost, w.path("Alpha") + "/files/delete", remove, http.StatusInternalServerError},
			{"a second file that is not gone", "deleteEntries", `{"results":[{"path":"a","deleted_entries":1,"error":null,"partial":false},{"path":"b","deleted_entries":0,"error":"file_denied","partial":false}]}`,
				http.MethodPost, w.path("Alpha") + "/files/delete", remove, http.StatusForbidden},
			{"a directory that is not gone", "deleteEntries", `{"results":[{"path":"a","deleted_entries":1,"error":null,"partial":false},{"path":"b","deleted_entries":9,"error":null,"partial":true}]}`,
				http.MethodPost, w.path("Alpha") + "/files/delete", remove, http.StatusInternalServerError},
			{"a reason that nobody knows", "deleteEntries", `{"results":[{"path":"a","deleted_entries":0,"error":"no such code","partial":false},{"path":"b","deleted_entries":1,"error":null,"partial":false}]}`,
				http.MethodPost, w.path("Alpha") + "/files/delete", remove, http.StatusInternalServerError},
			{"results that break off", "deleteEntries", `{"results":[{"path":"a","deleted_entries":1,"error":null,"partial":false}`, http.MethodPost, w.path("Alpha") + "/files/delete", remove, http.StatusInternalServerError},
		} {
			node.on(c.operation, text(c.answer))
			if res := w.send(t, w.owner, c.method, c.path, c.body); res.Status != c.status || strings.Contains(string(res.Body), "file_object") || strings.Contains(string(res.Body), "no such code") {
				t.Errorf("%s: %d %s, want %d", c.name, res.Status, res.Body, c.status)
			}
			node.on(c.operation, nil)
		}
		node.on("listEntries", text(`{"path":".","entries":[],"truncated":false}`))
		if data := w.get(t, w.owner, list)["data"]; len(data.([]any)) != 0 {
			t.Errorf("an empty directory: %v", data)
		}
	})
}

// The kinds of files that the recording does not have.
//
// Task: TASK-0531 AC-01
func TestFileKinds(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		node.on("listEntries", func(rw http.ResponseWriter) {
			list := []daemonapi.Entry{}
			for _, e := range []daemonapi.Entry{{Name: "link.zip", Type: daemonapi.EntryTypeSymlink, Mode: "0777"}, {Name: "pipe", Type: daemonapi.EntryTypeOther, Mode: "0600"},
				{Name: "World.ZIP", Type: daemonapi.EntryTypeFile, Mode: "0750"}, {Name: "config", Type: daemonapi.EntryTypeFile, Mode: "0000"}} {
				e.ModifiedAt = w.Clock.Now()
				list = append(list, e)
			}
			answerJSON(rw, http.StatusOK, map[string]any{"path": ".", "entries": list, "truncated": false})
		})
		want := []string{"link.zip Lrwxrwxrwx 777 inode/symlink true true", "pipe ?rw------- 600 application/octet-stream true false",
			"World.ZIP -rwxr-x--- 750 application/zip true false", "config ---------- 0 text/plain; charset=utf-8 true false"}
		got := []string{}
		for _, f := range w.get(t, w.owner, w.path("Alpha")+"/files/list?directory=").list() {
			got = append(got, strings.Join([]string{f.text("name"), f.text("mode"), f.text("mode_bits"), f.text("mimetype"), yes(f["is_file"]), yes(f["is_symlink"])}, " "))
		}
		if !slices.Equal(got, want) {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	})
}

func yes(v any) string { return map[bool]string{true: "true", false: "false"}[v == true] }

// A key that may make archives but not look into directories gets the archive
// without its size; one that may not read files gets none (S-01).
//
// Task: TASK-0531 AC-02
func TestCompressFollowsThePermissions(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		in := map[string]any{"root": "/logs/", "files": []string{"latest.log"}}
		w.only(w.member, "server.files.archive")
		refused(t, "archive alone", w.send(t, w.member, http.MethodPost, w.path("Alpha")+"/files/compress", in), http.StatusForbidden, "AccessDeniedHttpException", forbidden)
		if calls := node.take(); len(calls) > 0 {
			t.Errorf("the node got %+v", calls)
		}
		for _, c := range []struct {
			perms []string
			calls []string
			known bool
		}{
			{[]string{"server.files.archive", "server.files.read_content"}, []string{"createArchive"}, false},
			{[]string{"server.files.archive", "server.files.read_content", "server.files.read"}, []string{"createArchive", "listEntries"}, true},
		} {
			w.only(w.member, c.perms...)
			w.Clock.Advance(1e9)
			res := w.send(t, w.member, http.MethodPost, w.path("Alpha")+"/files/compress", in)
			var out object
			res.JSON(t, &out)
			if size := out.attributes()["size"].(float64); res.Status != http.StatusOK || size > 0 != c.known {
				t.Errorf("with %v: %d %s", c.perms, res.Status, res.Body)
			}
			if got := node.operations(); !slices.Equal(got, c.calls) {
				t.Errorf("with %v the node got %v", c.perms, got)
			}
		}
		// The archive is made; that the list fails now does not undo it.
		w.Clock.Advance(1e9)
		node.on("listEntries", func(rw http.ResponseWriter) { answerProblem(rw, apierrors.StorageFailed, "") })
		if res := w.send(t, w.member, http.MethodPost, w.path("Alpha")+"/files/compress", in); res.Status != http.StatusOK {
			t.Errorf("without a list: %d %s", res.Status, res.Body)
		}
	})
}

// The name and the format of an archive, which only Pelican takes.
//
// Task: TASK-0531 AC-04
func TestArchiveNames(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		for _, c := range []struct{ extension, format, mime string }{
			{"zip", "zip", "application/zip"}, {"tgz", "tar.gz", "application/gzip"}, {"tar.gz", "tar.gz", "application/gzip"}, {"txz", "tar.xz", "application/x-xz"},
			{"tar.xz", "tar.xz", "application/x-xz"}, {"tbz2", "tar.bz2", "application/x-bzip2"}, {"tar.bz2", "tar.bz2", "application/x-bzip2"},
		} {
			node.take()
			res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/files/compress", map[string]any{"root": "/logs", "files": []string{"latest.log"}, "name": "backup", "extension": c.extension})
			if d == compat.Pterodactyl {
				if tree := node.tree(); tree["logs/backup."+c.extension] != "" {
					t.Errorf("%s: %d %s", c.extension, res.Status, res.Body)
				}
				continue
			}
			var out object
			res.JSON(t, &out)
			if a := out.attributes(); res.Status != http.StatusOK || a.text("name") != "backup."+c.extension || a.text("mimetype") != c.mime {
				t.Errorf("%s: %d %s", c.extension, res.Status, res.Body)
			}
			if got := node.tree()["logs/backup."+c.extension]; got != c.format+":logs/latest.log" {
				t.Errorf("%s: the archive has %q", c.extension, got)
			}
		}
		if d == compat.Pelican {
			res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/files/compress", map[string]any{"files": []string{"logs"}, "name": "a", "extension": "rar"})
			if res.Status != http.StatusUnprocessableEntity {
				t.Errorf("a format that is none: %d %s", res.Status, res.Body)
			}
			res = w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/files/compress", map[string]any{"files": []string{"logs"}, "name": "../a", "extension": "zip"})
			if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"name"`) {
				t.Errorf("a name that is a path: %d %s", res.Status, res.Body)
			}
		}
	})
}

// A pull in the foreground answers with what came of it, and never with a
// success before that.
//
// Task: TASK-0531 AC-01
func TestPullWaits(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		in := map[string]any{"url": "https://example.com/file.jar", "directory": nil, "foreground": true}
		pull := func(state daemonapi.FileOperationState, reason *string) paneltest.Response {
			t.Helper()
			node.take()
			node.on("createPull", func(rw http.ResponseWriter) {
				answerJSON(rw, http.StatusAccepted, daemonapi.FileOperation{Id: "op_1", State: state, ErrorType: reason})
			})
			return w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/files/pull", in)
		}
		for _, c := range []struct {
			state  daemonapi.FileOperationState
			reason *string
			status int
		}{
			{daemonapi.FileOperationSucceeded, nil, http.StatusNoContent},
			{daemonapi.FileOperationQueued, nil, http.StatusGatewayTimeout},
			{daemonapi.FileOperationRunning, nil, http.StatusGatewayTimeout},
			{daemonapi.FileOperationCleaning, nil, http.StatusGatewayTimeout},
			{daemonapi.FileOperationFailed, new("pull_target_forbidden"), http.StatusUnprocessableEntity},
			{daemonapi.FileOperationFailed, new("pull_too_large"), http.StatusRequestEntityTooLarge},
			{daemonapi.FileOperationFailed, nil, http.StatusInternalServerError},
			{daemonapi.FileOperationCanceled, nil, http.StatusConflict},
			{"", nil, http.StatusInternalServerError},
		} {
			if res := pull(c.state, c.reason); res.Status != c.status {
				t.Errorf("%s: %d %s, want %d", c.state, res.Status, res.Body, c.status)
			}
		}
		if body := node.take()[0].body; body != `{"directory":".","foreground":true,"url":"https://example.com/file.jar","use_header_name":false}` {
			t.Errorf("the node got %s", body)
		}
		// The wait of the panel can end first.
		node.on("createPull", func(rw http.ResponseWriter) { answerProblem(rw, apierrors.FileOperationTimeout, "") })
		if res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/files/pull", in); res.Status != http.StatusGatewayTimeout || !strings.Contains(string(res.Body), string(apierrors.OperationPending)) {
			t.Errorf("the end of the wait: %d %s", res.Status, res.Body)
		}
		in["foreground"], in["use_header"], in["filename"], in["directory"] = false, true, "b.jar", "/logs/"
		if res := pull(daemonapi.FileOperationQueued, nil); res.Status != http.StatusNoContent {
			t.Errorf("in the background: %d %s", res.Status, res.Body)
		}
		if body := node.take()[0].body; body != `{"directory":"logs","filename":"b.jar","foreground":false,"url":"https://example.com/file.jar","use_header_name":true}` {
			t.Errorf("the node got %s", body)
		}
	})
}
