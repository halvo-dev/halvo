package api

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	iofs "io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// zipFiles packs files, given as name and content in turn.
func zipFiles(t testing.TB, files ...string) string {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for file := range slices.Chunk(files, 2) {
		e, err := w.Create(file[0])
		if err != nil {
			t.Fatal(err)
		}
		_, _ = e.Write([]byte(file[1]))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// finish waits for the operation a 202 answered with and reads it again.
func (h *filesHarness) finish(token string, body []byte) (daemonapi.FileOperation, string) {
	h.t.Helper()
	id := decodeJSON[daemonapi.FileOperation](h.t, body).Id
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h.ops.Wait(ctx, id)
	res, body := h.do(http.MethodGet, "/operations/"+id, token, nil)
	if res.StatusCode != http.StatusOK {
		h.t.Fatalf("operation: %d %s", res.StatusCode, body)
	}
	return decodeJSON[daemonapi.FileOperation](h.t, body), string(body)
}

func (h *filesHarness) content(name string) string {
	b, err := iofs.ReadFile(os.DirFS(h.data), name)
	if err != nil {
		return "missing"
	}
	return string(b)
}

// SPEC-0003 D59: every format of the contract is written under its own name,
// and an unknown one is refused, never written as another.
//
// AC: SPEC-0003 AC-54
// Task: TASK-0576 AC-01
func TestArchiveFormats(t *testing.T) {
	h := newFilesHarness(t)
	h.write("a.txt", "aaaa")
	h.reconcile()
	token := writeToken(h)
	for format, magic := range map[string]string{"zip": "PK", "tar.gz": "\x1f\x8b", "tar.bz2": "BZh", "tar.xz": "\xfd7zXZ\x00"} {
		res, body := h.do(http.MethodPost, "/archives", token, strings.NewReader(`{"paths":["a.txt"],"destination":"out.`+format+`","format":"`+format+`"}`))
		if res.StatusCode != http.StatusAccepted {
			t.Fatalf("%s: %d %s", format, res.StatusCode, body)
		}
		op, raw := h.finish(token, body)
		if op.State != "succeeded" || !strings.HasPrefix(h.content("out."+format), magic) {
			t.Errorf("%s: %s, file starts %.8q", format, raw, h.content("out."+format))
		}
		if op.Mode != nil || op.Phase != nil || op.SkippedByReason != nil {
			t.Errorf("%s: fields of an extraction: %s", format, raw)
		}
	}
	for _, format := range []string{"tar.zst", "tar", "gz", "TAR.XZ", "", "tar.xz "} {
		res, body := h.do(http.MethodPost, "/archives", token, strings.NewReader(`{"paths":["a.txt"],"destination":"b","format":"`+format+`"}`))
		if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `"/format"`) {
			t.Errorf("%q: %d %s, want 422 for /format", format, res.StatusCode, body)
		}
	}
}

// SPEC-0003 D58: a merge is accepted into an existing directory, the server's
// root included, and its answer says mode, phase and what it left out. A new
// extraction still refuses an existing name.
//
// AC: SPEC-0003 AC-53
// Task: TASK-0576 AC-02
func TestExtractMerge(t *testing.T) {
	h := newFilesHarness(t, withDenylist("*.jar"))
	h.write("in.zip", zipFiles(t, "a.yml", "new", "dir", "file", "x.jar", "jar", "sub/b.yml", "new"))
	h.write("clean.zip", zipFiles(t, "a.yml", "new"))
	h.write("plugins/a.yml", "old")
	h.write("plugins/dir/keep", "keep")
	h.reconcile()
	token := writeToken(h)
	for _, dest := range []string{"plugins", "."} {
		res, body := h.do(http.MethodPost, "/extractions", token, strings.NewReader(`{"path":"in.zip","destination":"`+dest+`","mode":"merge"}`))
		if queued := decodeJSON[daemonapi.FileOperation](t, body); res.StatusCode != http.StatusAccepted || queued.Mode == nil || *queued.Mode != daemonapi.ExtractionModeMerge {
			t.Fatalf("%s: %d %s", dest, res.StatusCode, body)
		}
		op, raw := h.finish(token, body)
		conflicts := int64(0)
		if dest == "plugins" {
			conflicts = 1
		}
		if op.State != "succeeded" || op.Mode == nil || *op.Mode != daemonapi.ExtractionModeMerge || op.Phase == nil || *op.Phase != daemonapi.ExtractionPhasePublishing ||
			op.Partial != nil || op.SkippedByReason == nil || *op.SkippedByReason != (daemonapi.SkippedByReason{Conflicts: conflicts, Denied: 1}) || op.SkippedEntries != conflicts+1 {
			t.Fatalf("%s: %s", dest, raw)
		}
	}
	for name, want := range map[string]string{"plugins/a.yml": "new", "plugins/dir/keep": "keep", "plugins/sub/b.yml": "new", "plugins/x.jar": "missing", "a.yml": "new", "dir": "file", "x.jar": "missing"} {
		if got := h.content(name); got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	for _, mode := range []string{"", `,"mode":"new"`} {
		res, body := h.do(http.MethodPost, "/extractions", token, strings.NewReader(`{"path":"in.zip","destination":"plugins"`+mode+`}`))
		if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "file_exists") {
			t.Errorf("a new extraction into an existing directory (%s): %d %s", mode, res.StatusCode, body)
		}
		if res, body = h.do(http.MethodPost, "/extractions", token, strings.NewReader(`{"path":"in.zip","destination":"."`+mode+`}`)); res.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("a new extraction into the root (%s): %d %s", mode, res.StatusCode, body)
		}
	}
	res, body := h.do(http.MethodPost, "/extractions", token, strings.NewReader(`{"path":"clean.zip","destination":"fresh"}`))
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("a new extraction: %d %s", res.StatusCode, body)
	}
	if op, raw := h.finish(token, body); op.State != "succeeded" || op.Mode == nil || *op.Mode != daemonapi.ExtractionModeNew || op.Phase == nil ||
		*op.Phase != daemonapi.ExtractionPhaseExtracting || op.SkippedByReason == nil || op.Partial != nil {
		t.Fatalf("a new extraction: %s", raw)
	}
}

// SPEC-0003 D59: a single compressed file follows the mode too: a new extraction
// refuses an existing name, a merge replaces the file.
//
// AC: SPEC-0003 AC-54
// Task: TASK-0755 AC-01
func TestExtractSingleFileOntoAnExistingName(t *testing.T) {
	h := newFilesHarness(t)
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte("new"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	h.write("dump.sql.gz", b.String())
	h.write("db/dump.sql", "old")
	h.reconcile()
	token := writeToken(h)
	for _, dest := range []string{"db", "db/dump.sql"} {
		res, body := h.do(http.MethodPost, "/extractions", token, strings.NewReader(`{"path":"dump.sql.gz","destination":"`+dest+`","mode":"new"}`))
		if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "file_exists") || h.content("db/dump.sql") != "old" {
			t.Errorf("new into %s: %d %s", dest, res.StatusCode, body)
		}
	}
	res, body := h.do(http.MethodPost, "/extractions", token, strings.NewReader(`{"path":"dump.sql.gz","destination":"db","mode":"merge"}`))
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("merge: %d %s", res.StatusCode, body)
	}
	if op, raw := h.finish(token, body); op.State != "succeeded" || h.content("db/dump.sql") != "new" {
		t.Fatalf("merge: %s, file %q", raw, h.content("db/dump.sql"))
	}
}

// SPEC-0003 D58: the destination of a merge must be a directory inside the
// server, reached without a link, and it is checked before anything runs.
//
// AC: SPEC-0003 AC-53
// Task: TASK-0576 AC-02
func TestAttackMergeDestination(t *testing.T) {
	outside := t.TempDir()
	h := newFilesHarness(t, withDenylist("secret"), beforeOpen(func(data string) {
		for name, target := range map[string]string{"link": outside, "inner": "plugins"} {
			if err := os.Symlink(target, filepath.Join(data, name)); err != nil {
				t.Fatal(err)
			}
		}
	}))
	h.write("in.zip", zipFiles(t, "a.yml", "new"))
	h.write("plugins/a.yml", "old")
	h.write("file", "x")
	if err := os.Mkdir(filepath.Join(h.data, "secret"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	for _, tc := range []struct {
		dest   string
		status int
		code   string
	}{
		{"missing", http.StatusNotFound, "not_found"},
		{"missing/deeper", http.StatusNotFound, "not_found"},
		{"file", http.StatusConflict, "file_type_unsupported"},
		{"link", http.StatusConflict, "file_type_unsupported"},
		{"inner", http.StatusConflict, "file_type_unsupported"},
		{"secret", http.StatusForbidden, "file_denied"},
		{"../plugins", http.StatusUnprocessableEntity, "validation_failed"},
		{"/plugins", http.StatusUnprocessableEntity, "validation_failed"},
		{"", http.StatusUnprocessableEntity, "validation_failed"},
	} {
		res, body := h.do(http.MethodPost, "/extractions", writeToken(h), strings.NewReader(`{"path":"in.zip","destination":"`+tc.dest+`","mode":"merge"}`))
		if res.StatusCode != tc.status || !strings.Contains(string(body), tc.code) {
			t.Errorf("%q: %d %s, want %d %s", tc.dest, res.StatusCode, body, tc.status, tc.code)
		}
		h.noHostPath(body)
	}
	if left, err := os.ReadDir(outside); err != nil || len(left) != 0 || h.content("plugins/a.yml") != "old" {
		t.Fatalf("a refused merge wrote: %v, %v, %s", left, err, h.content("plugins/a.yml"))
	}
}

// S-01: a merge replaces files, so it needs files.update besides the
// permissions of the route. Without it nothing changes, while an extraction
// into a new directory still works.
//
// Task: TASK-0576 AC-02
func TestAttackMergeNeedsFilesUpdate(t *testing.T) {
	h := newFilesHarness(t)
	h.write("in.zip", zipFiles(t, "a.yml", "new"))
	h.write("plugins/a.yml", "old")
	h.reconcile()
	token := h.token(tokens.ScopeFilesWrite, tokens.PermFilesCreate, tokens.PermFilesArchive)
	res, body := h.do(http.MethodPost, "/extractions", token, strings.NewReader(`{"path":"in.zip","destination":"plugins","mode":"merge"}`))
	if res.StatusCode != http.StatusForbidden || !strings.Contains(string(body), `"forbidden"`) || h.content("plugins/a.yml") != "old" {
		t.Fatalf("merge without files.update: %d %s", res.StatusCode, body)
	}
	if res, body = h.do(http.MethodPost, "/extractions", token, strings.NewReader(`{"path":"in.zip","destination":"fresh"}`)); res.StatusCode != http.StatusAccepted {
		t.Fatalf("a new extraction: %d %s", res.StatusCode, body)
	}
}

// The mode of an extraction is never ignored: a body that says it twice, in
// another case, as null or as something else is refused, because a reader that
// took it for absent would run another operation than the sender named.
//
// Task: TASK-0576 AC-02
func TestAttackExtractionModeIsNeverIgnored(t *testing.T) {
	h := newFilesHarness(t)
	h.write("in.zip", zipFiles(t, "a.yml", "new"))
	h.write("plugins/a.yml", "old")
	h.reconcile()
	for _, tc := range []struct{ members, pointer string }{
		{`"mode":"replace"`, "/mode"},
		{`"mode":""`, "/mode"},
		{`"mode":"Merge"`, "/mode"},
		{`"mode":"merge "`, "/mode"},
		{`"mode":null`, "/mode"},
		{`"mode":"merge","mode":"new"`, "/mode"},
		{`"mode":"new","mode":"merge"`, "/mode"},
		{`"mode":"merge","mode":null`, "/mode"},
		{`"mode":"merge","m\u006fde":"new"`, "/mode"},
		{`"MODE":"merge"`, ""},
		{`"mode":"merge","MODE":"new"`, ""},
		{`"mode":"merge","Mode":null`, ""},
		{`"modus":"merge"`, ""},
		{`"destination":"other","mode":"merge"`, "/destination"},
		// The strict reader stops at its first fault, so what follows it is
		// not checked and must not be decoded.
		{`"x":"\ud800","mode":"merge","mode":"new"`, ""},
		{`"mode":"\ud800","mode":"merge"`, "/mode"},
		{`"mode":"\udc00\ud800","mode":"new"`, "/mode"},
		{"\"mode\":\"\xff\",\"mode\":\"merge\"", "/mode"},
		{`"mode":[[[[[[[[[1]]]]]]]]],"mode":"merge"`, "/mode"},
		{`"mode":{"path":1,"path":2},"mode":"merge"`, "/mode"},
		{`"mode":1`, ""},
		{`"mode":["merge"]`, ""},
		{`"mode":{"merge":true}`, ""},
	} {
		for _, dest := range []string{"plugins", "fresh"} {
			res, body := h.do(http.MethodPost, "/extractions", writeToken(h), strings.NewReader(`{"path":"in.zip","destination":"`+dest+`",`+tc.members+`}`))
			if res.StatusCode != http.StatusUnprocessableEntity && (tc.pointer != "" || res.StatusCode != http.StatusBadRequest) {
				t.Errorf("%s into %s: %d %s", tc.members, dest, res.StatusCode, body)
			}
			if tc.pointer != "" && !strings.Contains(string(body), `"`+tc.pointer+`"`) {
				t.Errorf("%s: %s, want %s named", tc.members, body, tc.pointer)
			}
		}
	}
	for _, body := range []string{``, `null`, `[]`, `"merge"`, `{"path":"in.zip"`, `{"path":"in.zip","destination":"fresh"} {}`} {
		if res, got := h.do(http.MethodPost, "/extractions", writeToken(h), strings.NewReader(body)); res.StatusCode != http.StatusUnprocessableEntity && res.StatusCode != http.StatusBadRequest {
			t.Errorf("%q: %d %s", body, res.StatusCode, got)
		}
	}
	// What is no JSON keeps its answer, also with a duplicate in it and also
	// when only the end is wrong.
	for _, body := range []string{
		``, `{`, `{"path":"in.zip"`, `{"path":"in.zip","destination":"fresh","mode":"new","mode":"merge"`,
		`{"path":"in.zip","destination":"fresh"} {}`, `{"path":"in.zip","destination":"fresh"}}`, `{"path":"in.zip","destination":"fresh"}]`,
		`{"path":"in.zip","destination":"fresh","mode":"\ud800","mode":"merge"}}`,
	} {
		if res, got := h.do(http.MethodPost, "/extractions", writeToken(h), strings.NewReader(body)); res.StatusCode != http.StatusBadRequest {
			t.Errorf("%q: %d %s", body, res.StatusCode, got)
		}
	}
	if ops, err := h.db.FileOperations(context.Background(), h.serverID, time.Time{}, 10); err != nil || len(ops) != 0 || h.content("plugins/a.yml") != "old" || h.content("fresh/a.yml") != "missing" {
		t.Fatalf("a refused body ran %d operations (%v)", len(ops), err)
	}
}

// The answer for an operation that an older daemon journaled: an extraction
// without a mode was one into a new directory, and it has no counts by reason.
//
// Task: TASK-0576 AC-02
func TestOperationOfAnOlderDaemon(t *testing.T) {
	old := &store.FileOperation{ID: "fop_1", Kind: "extract", State: store.OpSucceeded, Inputs: []string{"in.zip"}, Destination: "out", Skipped: 2}
	out := toOperation(old)
	if out.Mode == nil || *out.Mode != daemonapi.ExtractionModeNew || out.Phase != nil || out.Partial != nil || out.SkippedByReason != nil || out.SkippedEntries != 2 {
		t.Fatalf("%+v", out)
	}
	old.Mode, old.Phase, old.Partial, old.State = store.ExtractMerge, store.PhasePublishing, true, store.OpFailed
	if out = toOperation(old); *out.Mode != daemonapi.ExtractionModeMerge || *out.Phase != daemonapi.ExtractionPhasePublishing || out.Partial == nil || !*out.Partial {
		t.Fatalf("%+v", out)
	}
	for _, kind := range []string{"compress", "pull"} {
		old.Kind = kind
		if out = toOperation(old); out.Mode != nil || out.Phase != nil || out.Partial != nil || out.SkippedByReason != nil {
			t.Fatalf("%s has fields of an extraction: %+v", kind, out)
		}
	}
}
