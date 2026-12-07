package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// drainActivity takes and acknowledges every buffered event, in seq order.
func drainActivity(t testing.TB, db *store.Store) []*daemonv1.ActivityEvent {
	t.Helper()
	var out []*daemonv1.ActivityEvent
	for {
		b, _, err := db.ActivityBatch(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if b == nil {
			return out
		}
		out = append(out, b.GetEvents()...)
		if err = db.AckActivity(context.Background(), b.GetEpoch(), b.GetEvents()[len(b.GetEvents())-1].GetSeq(), b.GetDropped()); err != nil {
			t.Fatal(err)
		}
	}
}

type recorded struct {
	name  string
	paths []string
}

func summarize(t testing.TB, h *filesHarness, events []*daemonv1.ActivityEvent) []recorded {
	t.Helper()
	out := make([]recorded, 0, len(events))
	for _, ev := range events {
		v, err := activity.Values(ev)
		if err != nil {
			t.Fatal(err)
		}
		if ev.GetServerId() != h.serverID || ev.GetUserId() != h.userID || ev.GetIp() == "" {
			t.Fatalf("envelope %v", ev)
		}
		paths := v["paths"].([]string)
		if v["file_count"] != int64(len(paths)) {
			t.Fatalf("file_count %v for %v", v["file_count"], paths)
		}
		out = append(out, recorded{ev.GetEvent(), paths})
	}
	return out
}

// SPEC-0008 D10, D60, review F10: every File API write operation records
// one event per request with only the items that succeeded (a request where
// nothing succeeded records nothing); compress and decompress are recorded
// when accepted, a download once its first byte is sent; readContent and
// failed requests record nothing.
func TestFileAPIRecordsActivity(t *testing.T) {
	h := newFilesHarness(t)
	h.files.Activity = &activity.Recorder{Sink: h.db}
	h.write("cfg.yml", "a: 1\n")
	h.write("m/a", "x")
	h.reconcile()
	token := writeToken(h)
	steps := []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPut, "/content?path=cfg.yml&mode=replace", "a: 2\n", http.StatusOK},
		{http.MethodPut, "/content?path=cfg.yml&mode=create", "exists", http.StatusConflict},
		{http.MethodPost, "/directories", `{"path":"d"}`, http.StatusCreated},
		{http.MethodPost, "/modes", `{"path":"cfg.yml","mode":"0640"}`, http.StatusOK},
		{http.MethodPost, "/moves", `{"items":[{"from":"m/a","to":"m/b"},{"from":"nope","to":"x"}]}`, http.StatusOK},
		{http.MethodPost, "/moves", `{"items":[{"from":"nope","to":"x"}]}`, http.StatusOK},
		{http.MethodPost, "/deletions", `{"paths":["m/b","nope"]}`, http.StatusOK},
		{http.MethodPost, "/deletions", `{"paths":["nope"]}`, http.StatusOK},
		{http.MethodPost, "/archives", `{"paths":["cfg.yml"],"destination":"a.zip","format":"zip"}`, http.StatusAccepted},
		{http.MethodGet, "/content?path=cfg.yml", "", http.StatusOK},
	}
	for _, s := range steps {
		var body io.Reader
		var opts []reqOpt
		if s.body != "" {
			body = strings.NewReader(s.body)
		}
		if strings.HasPrefix(s.path, "/content") && s.method == http.MethodPut {
			opts = append(opts, header("Content-Type", "application/octet-stream"))
		}
		tok := token
		if s.method == http.MethodGet {
			tok = readToken(h)
		}
		if res, b := h.do(s.method, s.path, tok, body, opts...); res.StatusCode != s.status {
			t.Fatalf("%s %s: %d %s", s.method, s.path, res.StatusCode, b)
		}
	}
	download := strings.NewReader("token=" + readToken(h) + "&path=cfg.yml")
	if res, b := h.do(http.MethodPost, "/download", "", download, header("Content-Type", "application/x-www-form-urlencoded")); res.StatusCode != http.StatusOK || string(b) != "a: 2\n" {
		t.Fatalf("download %d %q", res.StatusCode, b)
	}
	got := summarize(t, h, drainActivity(t, h.db))
	want := []recorded{
		{string(gen.ServerFileWrite), []string{"cfg.yml"}},
		{string(gen.ServerFileCreateDirectory), []string{"d"}},
		{string(gen.ServerFileChmod), []string{"cfg.yml"}},
		{string(gen.ServerFileRename), []string{"m/a"}},
		{string(gen.ServerFileDelete), []string{"m/b"}},
		{string(gen.ServerFileCompress), []string{"cfg.yml"}},
		{string(gen.ServerFileDownload), []string{"cfg.yml"}},
	}
	if !slices.EqualFunc(got, want, func(a, b recorded) bool { return a.name == b.name && slices.Equal(a.paths, b.paths) }) {
		t.Fatalf("activity:\n got %v\nwant %v", got, want)
	}
}

// The decompress event is recorded when the extraction is accepted (its own
// harness: one open file operation per server).
func TestFileAPIRecordsDecompress(t *testing.T) {
	h := newFilesHarness(t)
	h.files.Activity = &activity.Recorder{Sink: h.db}
	h.write("z.zip", string(zipBytes(t)))
	h.reconcile()
	if res, b := h.do(http.MethodPost, "/extractions", writeToken(h), strings.NewReader(`{"path":"z.zip","destination":"out"}`)); res.StatusCode != http.StatusAccepted {
		t.Fatal(res.StatusCode, string(b))
	}
	got := summarize(t, h, drainActivity(t, h.db))
	if len(got) != 1 || got[0].name != string(gen.ServerFileDecompress) || !slices.Equal(got[0].paths, []string{"z.zip"}) {
		t.Fatalf("decompress: %v", got)
	}
}

// SPEC-0008 D60, review F1, F2: a download aborted by a revocation after
// its first byte is still recorded, with the frozen properties unchanged.
func TestRevokedDownloadIsRecorded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFilesHarness(t)
		h.files.Activity = &activity.Recorder{Sink: h.db}
		p := h.pipe()
		defer drainBubble()
		h.write("big.bin", strings.Repeat("x", 8<<20))
		h.reconcile()
		res, err := p.client().Do(downloadRequest(t, h, readToken(h), "big.bin"))
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatal(err, res.StatusCode)
		}
		first := make([]byte, 1)
		if _, err = io.ReadFull(res.Body, first); err != nil {
			t.Fatal(err)
		}
		if err = h.authority.Apply(context.Background(), []store.RevocationEntry{{Seq: 1, UserID: h.userID, AuthVersion: 2}}, 0, nil); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if _, err = io.Copy(io.Discard, res.Body); err == nil {
			t.Fatal("download completed after the revocation")
		}
		_ = res.Body.Close()
		synctest.Wait()
		got := summarize(t, h, drainActivity(t, h.db))
		if len(got) != 1 || got[0].name != string(gen.ServerFileDownload) || !slices.Equal(got[0].paths, []string{"big.bin"}) {
			t.Fatalf("aborted download: %v", got)
		}
	})
}

// SPEC-0008 D60, review F1: the event of an operation that took effect is
// journaled although the request context ended (client gone, revocation).
func TestRecordAfterCancelledRequest(t *testing.T) {
	h := newFilesHarness(t)
	h.files.Activity = &activity.Recorder{Sink: h.db}
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errors.New("client closed the connection"))
	req := &request{ctx: ctx, r: httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil), serverID: h.serverID, claims: tokens.DataPathClaims{UserID: h.userID}}
	h.files.record(req, gen.ServerFileDelete, "world")
	got := summarize(t, h, drainActivity(t, h.db))
	if len(got) != 1 || got[0].name != string(gen.ServerFileDelete) {
		t.Fatalf("event lost with the request context: %v", got)
	}
}
