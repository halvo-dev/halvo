package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"
	"time"

	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/internal/daemon/fileops"
)

// renameOpen waits until a write has its temporary file and renames the folder
// of its target to the denied name.
func (h *filesHarness) renameOpen(t *testing.T) error {
	t.Helper()
	limit, tick := time.After(10*time.Second), time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		if e, _ := os.ReadDir(filepath.Join(h.dir, "recovery")); len(e) > 0 {
			return h.root.Rename(context.Background(), "x", "cfg")
		}
		select {
		case <-limit:
			return errors.New("no write is open")
		case <-tick.C:
		}
	}
}

func (h *filesHarness) wantNoDeniedFile(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(h.data, "cfg")); err != nil {
		t.Error("the folder was not renamed", err)
	}
	if _, err := os.Lstat(filepath.Join(h.data, "cfg", "secret.yml")); !os.IsNotExist(err) {
		t.Errorf("denied file: %v", err)
	}
	if e, _ := os.ReadDir(filepath.Join(h.dir, "recovery")); len(e) != 0 {
		t.Errorf("left over: %v", e)
	}
}

// TestAttackWriteWhileItsFolderIsRenamed: an upload and a pull whose folder gets
// a denied name while they run leave no file there.
// Task: TASK-0694 AC-02 (T-R02)
func TestAttackWriteWhileItsFolderIsRenamed(t *testing.T) {
	deny := withDenylist("/cfg/secret.yml")
	for _, mode := range []string{"create", "replace"} {
		t.Run("upload "+mode, func(t *testing.T) {
			h := newFilesHarness(t, deny)
			h.write("x/other.yml", "")
			pr, pw := io.Pipe()
			go func() {
				_, _ = io.WriteString(pw, "mi")
				err := h.renameOpen(t)
				if err == nil {
					_, err = io.WriteString(pw, "ne")
				}
				_ = pw.CloseWithError(err)
			}()
			res, body := h.do(http.MethodPut, "/content?path=x/secret.yml&mode="+mode, writeToken(h), iotest.OneByteReader(pr),
				header("Content-Type", "application/octet-stream"), func(r *http.Request) { r.ContentLength = 4 })
			if res.StatusCode != http.StatusNotFound {
				t.Errorf("answer %d %s", res.StatusCode, body)
			}
			h.wantNoDeniedFile(t)
		})
	}
	t.Run("pull", func(t *testing.T) {
		p := newPullHarness(t, fileops.PullConfig{}, deny)
		p.write("x/other.yml", "")
		p.source.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "4")
			_, _ = io.WriteString(w, "mi")
			w.(http.Flusher).Flush()
			if err := p.renameOpen(t); err != nil {
				t.Error(err)
			}
			_, _ = io.WriteString(w, "ne")
		})
		res, body := p.pull(t, fmt.Sprintf(`{"url":"%s/f","directory":"x","filename":"secret.yml","use_header_name":false,"foreground":true}`, p.source.URL))
		if op := decodeJSON[daemonapi.FileOperation](t, body); res.StatusCode != http.StatusAccepted || op.State != "failed" {
			t.Errorf("answer %d %s", res.StatusCode, body)
		}
		p.wantNoDeniedFile(t)
	})
}
