package client_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/daemonapi"
	contract "github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/application"
	"github.com/halvo/halvo/internal/panel/compat/client"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// entry is a file or a directory of a fileNode.
type entry struct {
	content  string
	dir      bool
	mode     string
	modified time.Time
	size     int64 // instead of the length of content
}

// fileNode is the File API of a node as contracts/openapi/daemon.yaml has it,
// over a tree in memory. It takes a request only with a token that has
// exactly the scope and the permissions of its endpoint (S-02).
type fileNode struct {
	t        testing.TB
	verifier *tokens.DataPathVerifier
	server   string
	now      func() time.Time

	mu    sync.Mutex
	files map[string]entry
	calls []fileCall
	// answer replaces the answer to an operation.
	answer map[string]func(w http.ResponseWriter)
}

// fileCall is a request that a fileNode took.
type fileCall struct {
	operation string
	perms     string
	query     url.Values
	body      string
}

// denied is the file that the egg of the servers keeps from everybody whose
// token does not say otherwise.
const denied = "secret.txt"

func (n *fileNode) put(name, content string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.files[name] = entry{content: content, mode: "0644", modified: n.now()}
}

// tree is what is on the node: the names of the directories with a slash, the
// files with their content.
func (n *fileNode) tree() map[string]string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := map[string]string{}
	for name, e := range n.files {
		if e.dir {
			out[name+"/"] = ""
		} else {
			out[name] = e.content
		}
	}
	return out
}

// take returns the requests since the last take.
func (n *fileNode) take() []fileCall {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.calls
	n.calls = nil
	return out
}

func (n *fileNode) operations() (out []string) {
	for _, c := range n.take() {
		out = append(out, c.operation)
	}
	return out
}

// on makes answer the one to an operation, or takes that back with nil.
func (n *fileNode) on(operation string, answer func(w http.ResponseWriter)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.answer == nil {
		n.answer = map[string]func(http.ResponseWriter){}
	}
	n.answer[operation] = answer
}

func answerJSON(w http.ResponseWriter, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func answerProblem(w http.ResponseWriter, code apierrors.Code, pointer string) {
	known, _ := apierrors.Describe(code)
	p := daemonapi.Problem{Code: code, Status: daemonapi.ProblemStatus(known.Status), Title: known.Title}
	if pointer != "" {
		p.Errors = &[]daemonapi.FieldError{{Code: code, Pointer: pointer}}
	}
	answerJSON(w, known.Status, p)
}

// permsOf are the token permissions that a request to e needs. An archive that
// is extracted over the files that are there replaces them.
func permsOf(e contract.Endpoint, query url.Values, body []byte) []string {
	perms := e.Perms
	for _, p := range e.ParamPerms {
		if p.Value == query.Get(e.PermsParam) {
			perms = p.Perms
		}
	}
	out := []string{}
	for _, p := range perms {
		out = append(out, string(p))
	}
	var in daemonapi.ExtractionRequest
	if e.OperationID == "extractArchive" && json.Unmarshal(body, &in) == nil && in.Mode != nil && *in.Mode == daemonapi.ExtractionModeMerge {
		out = append(out, tokens.PermFilesUpdate)
	}
	return out
}

func (n *fileNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	i := slices.IndexFunc(contract.Endpoints(), func(e contract.Endpoint) bool {
		return e.Method == r.Method && strings.ReplaceAll(e.Path, "{server_id}", n.server) == r.URL.Path
	})
	if i < 0 {
		n.t.Errorf("%s %s is no request to the node of the server", r.Method, r.URL.Path)
		answerProblem(w, apierrors.NotFound, "")
		return
	}
	e := contract.Endpoints()[i]
	body, err := io.ReadAll(r.Body)
	if err != nil || int64(len(body)) != max(r.ContentLength, 0) {
		answerProblem(w, apierrors.BadRequest, "")
		return
	}
	perms := permsOf(e, r.URL.Query(), body)
	claims, err := n.verifier.Verify(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), tokens.Scope(e.Scope), n.server)
	if err != nil || !slices.Equal(slices.Sorted(slices.Values(claims.Perms)), slices.Sorted(slices.Values(perms))) || claims.DenylistBypass || claims.ExpiresAt.Sub(claims.IssuedAt) > time.Minute {
		n.t.Errorf("%s: the token has %q %q, %v", e.OperationID, claims.Scope, claims.Perms, err)
		answerProblem(w, apierrors.TokenInvalid, "")
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, fileCall{operation: e.OperationID, perms: strings.Join(perms, " "), query: r.URL.Query(), body: string(body)})
	if answer := n.answer[e.OperationID]; answer != nil {
		answer(w)
		return
	}
	n.serve(w, e.OperationID, r.URL.Query(), body)
}

// check is what the node says to a path: nothing, or a code.
func (n *fileNode) check(name string, deny bool) apierrors.Code {
	switch {
	case name != "." && (strings.ContainsAny(name, "\x00\\") || path.Clean("/"+name) != "/"+name):
		return apierrors.ValidationFailed
	case deny && path.Base(name) == denied:
		return apierrors.FileDenied
	}
	return ""
}

// child reports whether name is in the directory dir and not below it.
func child(dir, name string) bool { return path.Dir(name) == dir }

func (n *fileNode) entry(name string) daemonapi.Entry {
	e := n.files[name]
	out := daemonapi.Entry{Addressable: true, Name: path.Base(name), Mode: e.mode, ModifiedAt: e.modified, Size: cmp.Or(e.size, int64(len(e.content))), Type: daemonapi.EntryTypeFile}
	if e.dir {
		out.Type, out.Size = daemonapi.EntryTypeDirectory, 4096
	}
	return out
}

// create puts a new file or directory into the tree.
func (n *fileNode) create(name string, e entry) apierrors.Code {
	dir := path.Dir(name)
	if _, there := n.files[name]; there || name == "." {
		return apierrors.FileExists
	}
	if dir != "." && !n.files[dir].dir {
		return apierrors.NotFound
	}
	e.modified, e.mode = n.now(), cmp.Or(e.mode, "0644")
	n.files[name] = e
	return ""
}

func (n *fileNode) serve(w http.ResponseWriter, operation string, query url.Values, body []byte) {
	var in struct {
		Path, Directory, Destination, Mode, Format, URL string
		Filename                                        *string
		Paths                                           []string
		Items                                           []struct{ From, To string }
	}
	if len(body) > 0 && operation != "writeContent" {
		if err := json.Unmarshal(body, &in); err != nil {
			answerProblem(w, apierrors.BadRequest, "")
			return
		}
	}
	name := cmp.Or(query.Get("path"), in.Path, in.Directory)
	pointer := "/path"
	if operation == "createPull" {
		pointer = "/directory"
	}
	if operation != "moveEntries" && operation != "deleteEntries" && operation != "createArchive" {
		if code := n.check(name, operation != "listEntries"); code != "" {
			answerProblem(w, code, map[bool]string{true: pointer}[code == apierrors.ValidationFailed])
			return
		}
	}
	file, there := n.files[name]
	there = there || name == "."
	code := apierrors.Code("")
	item := func(code apierrors.Code) *daemonapi.ItemError {
		if code == "" {
			return nil
		}
		return new(string(code))
	}
	done := func(code apierrors.Code) {
		if code != "" {
			answerProblem(w, code, "")
			return
		}
		op := daemonapi.FileOperation{Id: "op_1", State: daemonapi.FileOperationSucceeded, CreatedAt: n.now()}
		answerJSON(w, http.StatusAccepted, op)
	}
	switch operation {
	case "listEntries":
		if !there {
			answerProblem(w, apierrors.NotFound, "")
			return
		}
		list := []daemonapi.Entry{}
		for other := range n.files {
			if child(name, other) {
				list = append(list, n.entry(other))
			}
		}
		slices.SortFunc(list, func(a, b daemonapi.Entry) int {
			return cmp.Or(cmp.Compare(a.Type, b.Type), strings.Compare(a.Name, b.Name))
		})
		answerJSON(w, http.StatusOK, map[string]any{"path": name, "entries": list, "truncated": false})
	case "readContent":
		if !there || file.dir {
			answerProblem(w, apierrors.NotFound, "")
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(file.content)))
		_, _ = w.Write([]byte(file.content))
	case "writeContent":
		switch {
		case query.Get("mode") == "create":
			code = n.create(name, entry{content: string(body)})
		case !there:
			code = apierrors.NotFound
		default:
			file.content = string(body)
			n.files[name] = file
		}
		if code != "" {
			answerProblem(w, code, "")
			return
		}
		answerJSON(w, http.StatusOK, n.entry(name))
	case "copyFile":
		if !there {
			answerProblem(w, apierrors.NotFound, "")
			return
		}
		ext := path.Ext(name)
		to := strings.TrimSuffix(name, ext) + " copy" + ext
		n.files[to] = file
		answerJSON(w, http.StatusCreated, map[string]any{"path": to, "entry": n.entry(to)})
	case "createDirectory":
		if code = n.create(name, entry{dir: true, mode: "0755"}); code != "" {
			answerProblem(w, code, "")
			return
		}
		answerJSON(w, http.StatusCreated, n.entry(name))
	case "changeMode":
		if !there {
			answerProblem(w, apierrors.NotFound, "")
			return
		}
		if len(strings.TrimPrefix(in.Mode, "0")) != 3 {
			answerProblem(w, apierrors.ValidationFailed, "/mode")
			return
		}
		file.mode = "0" + strings.TrimPrefix(in.Mode, "0")
		n.files[name] = file
		answerJSON(w, http.StatusOK, n.entry(name))
	case "moveEntries":
		results := []daemonapi.MoveResult{}
		for _, i := range in.Items {
			code := cmp.Or(n.check(i.From, true), n.check(i.To, true))
			if from, ok := n.files[i.From]; code == "" && !ok {
				code = apierrors.NotFound
			} else if code == "" {
				if code = n.create(i.To, from); code == "" {
					delete(n.files, i.From)
				}
			}
			results = append(results, daemonapi.MoveResult{From: i.From, To: i.To, Error: item(code)})
		}
		answerJSON(w, http.StatusOK, map[string]any{"results": results})
	case "deleteEntries":
		results := []daemonapi.DeleteResult{}
		for _, p := range in.Paths {
			code := n.check(p, true)
			if _, ok := n.files[p]; code == "" && !ok {
				code = apierrors.NotFound
			}
			if code == "" {
				maps.DeleteFunc(n.files, func(name string, _ entry) bool { return name == p || strings.HasPrefix(name, p+"/") })
			}
			results = append(results, daemonapi.DeleteResult{Path: p, Error: item(code)})
		}
		answerJSON(w, http.StatusOK, map[string]any{"results": results})
	case "createArchive":
		for i, p := range append(slices.Clone(in.Paths), in.Destination) {
			if code = n.check(p, true); code != "" {
				pointer := "/destination"
				if i < len(in.Paths) {
					pointer = fmt.Sprintf("/paths/%d", i)
				}
				answerProblem(w, code, map[bool]string{true: pointer}[code == apierrors.ValidationFailed])
				return
			}
		}
		done(n.create(in.Destination, entry{content: in.Format + ":" + strings.Join(in.Paths, ",")}))
	case "extractArchive":
		if !there || in.Mode != "merge" {
			answerProblem(w, apierrors.NotFound, "")
			return
		}
		_, names, _ := strings.Cut(file.content, ":")
		for p := range strings.SplitSeq(names, ",") {
			n.files[path.Join(in.Destination, path.Base(p))] = entry{content: "extracted", mode: "0644", modified: n.now()}
		}
		done("")
	case "createPull":
		target := path.Base(in.URL)
		if in.Filename != nil {
			target = *in.Filename
		}
		if code = n.check(path.Join(name, target), true); code == "" {
			code = n.create(path.Join(name, target), entry{content: in.URL})
		}
		done(code)
	default:
		n.t.Errorf("the panel calls %s", operation)
		answerProblem(w, apierrors.NotImplemented, "")
	}
}

// nodeFiles is the client of the data path without the connection: it signs
// with the panel's own service and gives the request to node. The connection
// has its tests in the package datapath, and files_linux_test.go goes all the
// way.
type nodeFiles struct {
	w    *world
	node *fileNode
}

func (f *nodeFiles) Do(ctx context.Context, subject authz.Subject, serverID string, call datapath.Call) (*datapath.Answer, error) {
	e, ok := contract.Lookup(call.Operation)
	if !ok {
		return nil, fmt.Errorf("no operation %q", call.Operation)
	}
	content, length := call.Content, call.Length
	var raw []byte
	if call.Body != nil {
		var err error
		if raw, err = json.Marshal(call.Body); err != nil {
			return nil, err
		}
		content, length = bytes.NewReader(raw), int64(len(raw))
	}
	token, err := f.w.App.Servers.IssueCallToken(ctx, subject, serverID, tokens.Scope(e.Scope), permsOf(e, call.Query, raw)...)
	if err != nil {
		return nil, err
	}
	r := httptest.NewRequestWithContext(ctx, e.Method, strings.ReplaceAll(e.Path, "{server_id}", serverID)+"?"+call.Query.Encode(), content)
	r.ContentLength = length
	r.Header.Set("Authorization", "Bearer "+token.Token.Reveal())
	rec := httptest.NewRecorder()
	f.node.ServeHTTP(rec, r)
	res := rec.Result()
	if res.StatusCode < 300 {
		if limit := cmp.Or(call.Limit, datapath.DefaultAnswer); int64(rec.Body.Len()) > limit {
			return nil, problem.New(apierrors.FileTooLarge, "")
		}
		return &datapath.Answer{Header: res.Header, Length: res.ContentLength, ReadCloser: res.Body}, nil
	}
	var p daemonapi.Problem
	if err := json.NewDecoder(res.Body).Decode(&p); err != nil {
		return nil, err
	}
	if p.Code != apierrors.ValidationFailed {
		return nil, &datapath.Refusal{Err: problem.New(p.Code, "")}
	}
	fields := []problem.FieldError{}
	if p.Errors != nil {
		for _, field := range *p.Errors {
			fields = append(fields, problem.Field(field.Pointer, field.Code))
		}
	}
	return nil, &datapath.Refusal{Err: problem.Validation(fields...)}
}

func (f *nodeFiles) Archive(ctx context.Context, subject authz.Subject, serverID string, call datapath.Call) (op daemonapi.FileOperation, err error) {
	answer, err := f.Do(ctx, subject, serverID, call)
	if err != nil {
		return op, err
	}
	return op, json.NewDecoder(answer).Decode(&op)
}

// newFileWorld is a world whose compatible API reaches the files of Alpha on
// a fileNode: those of the recording and one that is denied.
func newFileWorld(t *testing.T, d compat.Dialect) (*world, *fileNode) {
	t.Helper()
	w := newWorld(t, d, paneltest.Options{})
	n := w.fileNode("Alpha")
	a := w.App
	services := &core.Services{
		Logger: w.Logger, Clock: w.Clock, PublicURL: func(context.Context) (*url.URL, error) { return w.PublicURL, nil }, Identity: w.ids,
		Auth: a.Auth, Authz: a.Authz, Settings: a.Settings, AdminUsers: a.AdminUsers, Roles: a.Roles, Subusers: a.Subusers, Infra: a.Infra, Servers: a.Servers,
		Eggs: a.Eggs, Databases: a.Databases, Backups: a.Backups, Schedules: a.Schedules, Webhooks: a.Webhooks, LinkTokens: a.LinkTokens,
		Files: datapath.New(w.Logger, w.Clock, a.Servers, a.Infra),
	}
	handlers := client.NewWithFiles(services, &nodeFiles{w: w, node: n}).Routes()
	maps.Copy(handlers, application.New(services).Routes())
	failures, err := ratelimit.New(w.Pool, w.Clock, core.FailuresClass, core.FailuresPerIP, core.FailuresWindow)
	w.must(err)
	api, err := core.New(core.Config{Logger: w.Logger, Clock: w.Clock, Settings: core.PanelSettings{Service: a.Settings}, Handlers: handlers, Keys: a.Auth, Failures: failures,
		Authz: a.Authz, Identities: w.ids, Servers: a.Servers, Maintenance: func() bool { return false }, PublicURL: services.PublicURL})
	w.must(err)
	s := httptest.NewServer(api.Wrap(http.NotFoundHandler()))
	t.Cleanup(s.Close)
	w.URL = s.URL
	return w, n
}

// fileNode is the node of a server with the files of the recording.
func (w *world) fileNode(server string) *fileNode {
	w.t.Helper()
	var node string
	w.must(w.Pool.QueryRow(w.t.Context(), `SELECT node_id FROM servers.servers WHERE id = $1`, w.servers[server]).Scan(&node))
	verifier, err := tokens.NewDataPathVerifier(node, tokens.KeySet{w.Signing.KID: w.Signing.Public}, w.Clock.Now)
	w.must(err)
	n := &fileNode{t: w.t, verifier: verifier, server: w.servers[server], now: w.Clock.Now, files: map[string]entry{}}
	n.files["logs"] = entry{dir: true, mode: "0755", modified: n.now()}
	n.put("logs/latest.log", "hello world")
	n.put("serve.sh", *w.fixture("C29/text").Response.BodyText)
	n.files["world.bin"] = entry{mode: "0644", modified: n.now(), size: 268435456}
	return n
}
