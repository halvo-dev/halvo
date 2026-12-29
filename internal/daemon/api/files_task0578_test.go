package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// names lists the entries of the server's data directory, sorted.
func (h *filesHarness) names() []string {
	h.t.Helper()
	var out []string
	if err := filepath.WalkDir(h.data, func(p string, _ os.DirEntry, err error) error {
		if rel, _ := filepath.Rel(h.data, p); err == nil && rel != "." {
			out = append(out, rel)
		}
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// SPEC-0014 D77: a deletion removes what the denylist allows and answers the
// contract's partial result; a link goes as a link; dlb removes everything.
//
// Task: TASK-0578 AC-01
// AC: SPEC-0014 AC-13
func TestAttackDeletionKeepsDenied(t *testing.T) {
	h := newFilesHarness(t, withDenylist("*.key", "!open.key", "/world/private/", "secret.yml"))
	h.withActivity()
	for _, f := range []string{"world/a.txt", "world/a.key", "world/open.key", "world/deep/er/b.txt", "world/deep/er/b.key",
		"world/private/open.key", "world/private/c.txt", "world/plain/d.txt", "plain/e.txt", "secret.yml"} {
		h.write(f, "x")
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "target"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"world/link", "world/deep/link"} {
		if err := os.Symlink(outside, filepath.Join(h.data, l)); err != nil {
			t.Fatal(err)
		}
	}
	h.reconcile()
	const paths = `{"paths":["world","secret.yml","missing","plain","world/private/c.txt"]}`
	res, body := h.do(http.MethodPost, "/deletions", writeToken(h), strings.NewReader(paths))
	want := `{"results":[` +
		`{"deleted_entries":7,"error":"file_denied","kept_entries":3,"partial":true,"path":"world"},` +
		`{"deleted_entries":0,"error":"file_denied","kept_entries":0,"partial":false,"path":"secret.yml"},` +
		`{"deleted_entries":0,"error":"not_found","partial":false,"path":"missing"},` +
		`{"deleted_entries":2,"error":null,"partial":false,"path":"plain"},` +
		`{"deleted_entries":0,"error":"file_denied","kept_entries":0,"partial":false,"path":"world/private/c.txt"}]}`
	if res.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != want {
		t.Fatalf("%d %s\nwant %s", res.StatusCode, body, want)
	}
	left := []string{"secret.yml", "world", "world/a.key", "world/deep", "world/deep/er", "world/deep/er/b.key",
		"world/private", "world/private/c.txt", "world/private/open.key"}
	if got := h.names(); !slices.Equal(got, left) {
		t.Fatalf("left %q, want %q", got, left)
	}
	if _, err := os.Stat(filepath.Join(outside, "target")); err != nil {
		t.Fatal("the target of a link is gone:", err)
	}
	if e := h.events(gen.ServerFileDelete); len(e) != 1 {
		t.Fatalf("activity %v", e)
	}

	// Nothing deletable is left: kept entries alone are a partial result too.
	_, body = h.do(http.MethodPost, "/deletions", writeToken(h), strings.NewReader(`{"paths":["world"]}`))
	if r := decodeJSON[daemonapi.DeleteResults](t, body).Results[0]; !r.Partial || r.DeletedEntries != 0 || r.KeptEntries == nil || *r.KeptEntries != 3 || *r.Error != "file_denied" {
		t.Fatalf("second deletion: %s", body)
	}

	_, body = h.do(http.MethodPost, "/deletions", h.bypassToken(tokens.ScopeFilesWrite, 0, tokens.PermFilesDelete), strings.NewReader(`{"paths":["world","secret.yml"]}`))
	for _, r := range decodeJSON[daemonapi.DeleteResults](t, body).Results {
		if r.Error != nil || r.Partial || r.KeptEntries != nil {
			t.Fatalf("with dlb: %s", body)
		}
	}
	if got := h.names(); len(got) != 0 {
		t.Fatalf("left with dlb: %q", got)
	}
}

// A deadline during a deletion that also keeps something answers both counts.
//
// Task: TASK-0578 AC-01
// AC: SPEC-0014 AC-13
func TestDeletionDeadlineReportsKept(t *testing.T) {
	h := newFilesHarness(t, withDenylist("*.key"))
	// Two bounded steps with a denied entry in each directory: whatever the
	// order of the directory entries, one is kept before the first step ends.
	for i := range 11 {
		dir := "w/" + string(rune('a'+i)) + "/"
		h.write(dir+"0.key", "")
		for n := range 1000 {
			h.write(dir+strings.Repeat("x", n%50+1)+string(rune('a'+n/50)), "")
		}
	}
	h.reconcile()
	h.files.deleteStep = func(end context.CancelFunc) { end() }
	_, body := h.do(http.MethodPost, "/deletions", writeToken(h), strings.NewReader(`{"paths":["w"]}`))
	r := decodeJSON[daemonapi.DeleteResults](t, body).Results[0]
	if r.Error == nil || *r.Error != "file_limit_exceeded" || !r.Partial || r.DeletedEntries == 0 || r.KeptEntries == nil || *r.KeptEntries == 0 {
		t.Fatalf("deadline: %s", body)
	}
}

// The node's upload limit refuses a larger body by its Content-Length: no byte
// is read, no root acquired and the old file stays. A file of exactly the
// limit is written.
//
// Task: TASK-0578 AC-02 (S-06)
func TestAttackUploadLimit(t *testing.T) {
	h := newFilesHarness(t)
	h.write("old.txt", "old")
	h.reconcile()
	limit, fail := int64(8), error(nil)
	h.files.UploadLimit = func(context.Context) (int64, error) { return limit, fail }
	put := func(name, mode, content string) (int, string) {
		t.Helper()
		res, body := h.do(http.MethodPut, "/content?path="+name+"&mode="+mode, writeToken(h), strings.NewReader(content), header("Content-Type", "application/octet-stream"))
		return res.StatusCode, string(body)
	}
	refused := func(code int, problem string) {
		t.Helper()
		for _, u := range [][2]string{{"new.txt", "create"}, {"old.txt", "replace"}, {"new.txt", "replace"}} {
			read, acquired := h.bodyBytes.Load(), h.roots.acquisitions.Load()
			if status, body := put(u[0], u[1], "123456789"); status != code || !strings.Contains(body, problem) {
				t.Fatalf("%v: %d %s", u, status, body)
			}
			if h.bodyBytes.Load() != read || h.roots.acquisitions.Load() != acquired {
				t.Fatalf("%v: the body was read or the root acquired", u)
			}
		}
		if got := h.names(); !slices.Equal(got, []string{"old.txt"}) {
			t.Fatalf("files %q", got)
		}
		if b, err := os.ReadFile(filepath.Join(h.data, "old.txt")); err != nil || string(b) != "old" {
			t.Fatalf("old file: %q %v", b, err)
		}
	}
	refused(http.StatusRequestEntityTooLarge, "file_too_large")
	if status, body := put("old.txt", "replace", "12345678"); status != http.StatusOK {
		t.Fatal("exactly the limit", status, body)
	}
	limit = 0 // no limit
	if status, body := put("old.txt", "replace", "old"); status != http.StatusOK {
		t.Fatal(status, body)
	}
	if status, body := put("big.txt", "create", strings.Repeat("x", 100)); status != http.StatusCreated {
		t.Fatal("without a limit", status, body)
	}
	if err := os.Remove(filepath.Join(h.data, "big.txt")); err != nil {
		t.Fatal(err)
	}
	fail = errors.New("store closed")
	refused(http.StatusInternalServerError, "internal")
}
