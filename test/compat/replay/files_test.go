package replay_test

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/daemonapi"
	contract "github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/test/compat/record"
)

// file is a file or a directory of the first server.
type file struct {
	content string
	size    int64 // instead of the length of content
	dir     bool
	mode    string
	changed time.Time
}

// files is the File API of the first node (contracts/openapi/daemon.yaml), as
// far as the recorded requests need it. What a token may do there and what the
// daemon refuses, the tests of the routes and those of the daemon cover.
type files struct {
	t   testing.TB
	now func() time.Time

	// hold, if it is set, runs before a file is written, without the lock.
	hold atomic.Pointer[func(name string)]

	mu   sync.Mutex
	list map[string]file
}

func newFiles(t testing.TB, d record.Dialect, now func() time.Time) *files {
	// What the installation of the recorded server left. The node of Pelican
	// has not changed the port yet.
	properties := "port=25565\ngreeting=none \n"[:25]
	if d == record.Pelican {
		properties = "port=0\ngreeting=none\n"[:20]
	}
	script := "echo \"listening on port $1\"\necho \"ready\"\nwhile read -r line; do\n  [ \"$line\" = stop ] && exit 0\n  echo \"$2: $line\"\ndone\n"
	at := now()
	return &files{t: t, now: now, list: map[string]file{
		"logs": {dir: true, mode: "0755", changed: at}, "logs/latest.log": {content: "first line\n", mode: "0644", changed: at}, "serve.sh": {content: script, mode: "0644", changed: at},
		"server.properties": {content: properties, mode: "0644", changed: at}, "world.bin": {size: 256 << 20, mode: "0644", changed: at},
	}}
}

func (f *files) entry(name string) daemonapi.Entry {
	e := f.list[name]
	out := daemonapi.Entry{Addressable: true, Name: path.Base(name), Mode: e.mode, ModifiedAt: e.changed, Size: cmp.Or(e.size, int64(len(e.content))), Type: daemonapi.EntryTypeFile}
	if e.dir {
		out.Type, out.Size = daemonapi.EntryTypeDirectory, 4096
	}
	return out
}

func answerJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func refuse(w http.ResponseWriter, code apierrors.Code) {
	known, _ := apierrors.Describe(code)
	answerJSON(w, known.Status, daemonapi.Problem{Code: code, Status: daemonapi.ProblemStatus(known.Status), Title: known.Title})
}

func (f *files) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	i := slices.IndexFunc(contract.Endpoints(), func(e contract.Endpoint) bool {
		before, behind, _ := strings.Cut(e.Path, "{server_id}")
		return e.Method == r.Method && strings.HasPrefix(r.URL.Path, before) && strings.HasSuffix(r.URL.Path, behind) &&
			!strings.Contains(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, before), behind), "/")
	})
	body, err := io.ReadAll(r.Body)
	if i < 0 || err != nil {
		f.t.Errorf("%s %s is no request to a node: %v", r.Method, r.URL.Path, err)
		refuse(w, apierrors.NotFound)
		return
	}
	if hold := f.hold.Load(); hold != nil && r.Method == http.MethodPut {
		(*hold)(r.URL.Query().Get("path"))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.serve(w, r, contract.Endpoints()[i].OperationID, body)
}

func (f *files) serve(w http.ResponseWriter, r *http.Request, operation string, body []byte) {
	var in struct {
		Path, Directory, Destination, Mode, Filename string
		Paths                                        []string
		Items                                        []struct{ From, To string }
	}
	if len(body) > 0 && operation != "writeContent" {
		if err := json.Unmarshal(body, &in); err != nil {
			refuse(w, apierrors.BadRequest)
			return
		}
	}
	name := cmp.Or(r.URL.Query().Get("path"), in.Path, in.Directory)
	it, there := f.list[name]
	created := operation == "createDirectory" || operation == "writeContent" && r.URL.Query().Get("mode") == "create"
	if !there && !created && name != "." && name != "" {
		refuse(w, apierrors.NotFound)
		return
	}
	put := func(name string, e file) {
		e.changed = f.now()
		f.list[name] = e
	}
	done := func() {
		answerJSON(w, http.StatusAccepted, daemonapi.FileOperation{Id: "op_1", State: daemonapi.FileOperationSucceeded, CreatedAt: f.now()})
	}
	switch operation {
	case "listEntries":
		entries := []daemonapi.Entry{}
		for other := range f.list {
			if path.Dir(other) == name {
				entries = append(entries, f.entry(other))
			}
		}
		slices.SortFunc(entries, func(a, b daemonapi.Entry) int {
			return cmp.Or(cmp.Compare(a.Type, b.Type), strings.Compare(a.Name, b.Name))
		})
		answerJSON(w, http.StatusOK, map[string]any{"path": name, "entries": entries, "truncated": false})
	case "readContent":
		_, _ = w.Write([]byte(it.content))
	case "writeContent":
		if there && r.URL.Query().Get("mode") == "create" {
			refuse(w, apierrors.FileExists)
			return
		}
		put(name, file{content: string(body), mode: cmp.Or(it.mode, "0644")})
		answerJSON(w, http.StatusOK, f.entry(name))
	case "copyFile":
		ext := path.Ext(name)
		to := strings.TrimSuffix(name, ext) + " copy" + ext
		put(to, it)
		answerJSON(w, http.StatusCreated, map[string]any{"path": to, "entry": f.entry(to)})
	case "createDirectory":
		put(name, file{dir: true, mode: "0755"})
		answerJSON(w, http.StatusCreated, f.entry(name))
	case "changeMode":
		it.mode = "0" + strings.TrimPrefix(in.Mode, "0")
		put(name, it)
		answerJSON(w, http.StatusOK, f.entry(name))
	case "moveEntries":
		results := []daemonapi.MoveResult{}
		for _, i := range in.Items {
			result := daemonapi.MoveResult{From: i.From, To: i.To}
			if from, ok := f.list[i.From]; ok {
				put(i.To, from)
				delete(f.list, i.From)
			} else {
				result.Error = new(string(apierrors.NotFound))
			}
			results = append(results, result)
		}
		answerJSON(w, http.StatusOK, map[string]any{"results": results})
	case "deleteEntries":
		results := []daemonapi.DeleteResult{}
		for _, p := range in.Paths {
			result := daemonapi.DeleteResult{Path: p}
			if _, ok := f.list[p]; !ok {
				result.Error = new(string(apierrors.NotFound))
			}
			delete(f.list, p)
			results = append(results, result)
		}
		answerJSON(w, http.StatusOK, map[string]any{"results": results})
	case "createArchive":
		put(in.Destination, file{content: strings.Join(in.Paths, "\n"), size: 151, mode: "0644"})
		done()
	case "extractArchive":
		for p := range strings.SplitSeq(it.content, "\n") {
			put(path.Join(in.Destination, path.Base(p)), file{content: "extracted", mode: "0644"})
		}
		done()
	case "createPull":
		put(path.Join(name, in.Filename), file{content: "pulled", mode: "0644"})
		done()
	default:
		f.t.Errorf("the panel calls %s", operation)
		refuse(w, apierrors.NotImplemented)
	}
}

// onNode reports whether the panel asks the File API of a node for the answer
// to a request. The links to a file only name the node.
func onNode(r *http.Request) bool {
	_, action, ok := strings.Cut(r.URL.Path, "/files/")
	return ok && action != "download" && action != "upload"
}

// nodeRoutes are the ones that onNode is true for.
var nodeRoutes = []string{"C28", "C29", "C31", "C32", "C33", "C34", "C35", "C36", "C37", "C38", "C39"}

// reachFiles leads the panel to the File API for one request. The node keeps
// the address of the recording otherwise, which its answers show.
func (w *world) reachFiles() (back func() error, err error) {
	ctx, node := w.t.Context(), w.nodes[0].daemon.NodeID
	var address string
	var pin []byte
	if err := w.Pool.QueryRow(ctx, `SELECT public_url, data_tls_spki_sha256 FROM infra.nodes WHERE id = $1`, node).Scan(&address, &pin); err != nil {
		return nil, err
	}
	set := func(address string, pin []byte) error {
		return w.exec(`UPDATE infra.nodes SET public_url = $2, data_tls_spki_sha256 = $3 WHERE id = $1`, node, address, pin)
	}
	return func() error { return set(address, pin) }, set(cmp.Or(w.filesURL, address), w.filesPin)
}
