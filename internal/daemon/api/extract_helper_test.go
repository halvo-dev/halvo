//go:build linux || darwin

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/internal/daemon/archive/archivetest"
	"github.com/halvo/halvo/internal/daemon/archive/decoder/decodertest"
)

// SPEC-0003 D60: 7z and rar go through the same endpoint, modes and rules as
// the other formats, and wait for a helper of the node.
//
// AC: SPEC-0003 AC-55
// Task: TASK-0577 AC-01
func TestExtractSevenZipAndRar(t *testing.T) {
	h := newFilesHarness(t, withDenylist("*.jar"))
	h.ops.Limits.Helper = decodertest.InProcess{}
	aes := archivetest.Folder{Coder: archivetest.Coder("\x06\xf1\x07\x01", 0), Files: []archivetest.Entry{{Name: "a.yml", Data: "new"}}}
	h.write("encrypted.7z", string(archivetest.SevenZipFolders(aes)))
	entries := []archivetest.Entry{{Name: "a.yml", Data: "new"}, {Name: "sub/b.yml", Data: "b"}, {Name: "link", Data: "/etc", Mode: archivetest.Symlink | 0o777}}
	h.write("in.7z", string(archivetest.SevenZip(entries...)))
	h.write("in.rar", string(archivetest.Rar5(entries...)))
	h.write("old.rar", string(archivetest.Rar4(entries...)))
	h.write("denied.rar", string(archivetest.Rar5(archivetest.Entry{Name: "x.jar", Data: "x"})))
	h.write("in.zip", zipFiles(t, "a.yml", "zip"))
	h.write("plugins/a.yml", "old")
	h.write("plugins/keep", "keep")
	h.reconcile()
	token := writeToken(h)
	extract := func(body string) (daemonapi.FileOperation, string, bool) {
		t.Helper()
		res, b := h.do(http.MethodPost, "/extractions", token, strings.NewReader(body))
		if res.StatusCode != http.StatusAccepted {
			t.Fatalf("%s: %d %s", body, res.StatusCode, b)
		}
		id := decodeJSON[daemonapi.FileOperation](t, b).Id
		op, raw := h.finish(token, b)
		journaled, err := h.db.FileOperation(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		return op, raw, journaled.Slow
	}
	for _, name := range []string{"in.7z", "in.rar", "old.rar"} {
		op, raw, slow := extract(`{"path":"` + name + `","destination":"out-` + name + `"}`)
		if op.State != "succeeded" || op.SkippedByReason == nil || *op.SkippedByReason != (daemonapi.SkippedByReason{Links: 1}) || !slow {
			t.Fatalf("%s: %s, slow %v", name, raw, slow)
		}
		if h.content("out-"+name+"/a.yml") != "new" || h.content("out-"+name+"/sub/b.yml") != "b" || h.content("out-"+name+"/link") != "missing" {
			t.Errorf("%s: wrong content", name)
		}
	}
	if op, raw, _ := extract(`{"path":"in.7z","destination":"plugins","mode":"merge"}`); op.State != "succeeded" || h.content("plugins/a.yml") != "new" || h.content("plugins/keep") != "keep" {
		t.Errorf("merge: %s", raw)
	}
	for name, want := range map[string]string{"encrypted.7z": "archive_invalid", "denied.rar": "file_denied"} {
		if op, raw, _ := extract(`{"path":"` + name + `","destination":"refused"}`); op.State != "failed" || !strings.Contains(raw, want) || h.content("refused") != "missing" {
			t.Errorf("%s: %s, want %s", name, raw, want)
		}
	}
	if op, raw, slow := extract(`{"path":"in.zip","destination":"zip"}`); op.State != "succeeded" || slow {
		t.Errorf("zip: %s, slow %v", raw, slow)
	}
}
