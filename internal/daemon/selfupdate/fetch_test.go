package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
)

// pipeDoer answers with a body the test writes through feed; the body
// fails once the request context ends (as net/http's does).
type pipeDoer struct {
	feed func(ctx context.Context, w *io.PipeWriter)
	// block makes Do itself wait for the context.
	block bool
}

func (d pipeDoer) Do(req *http.Request) (*http.Response, error) {
	if d.block {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	pr, pw := io.Pipe()
	go func() {
		<-req.Context().Done()
		pw.CloseWithError(req.Context().Err())
	}()
	go d.feed(req.Context(), pw)
	return &http.Response{StatusCode: http.StatusOK, Body: pr, ContentLength: -1, Request: req}, nil
}

// D15: a download without progress for 60 s fails as stalled.
// AC: SPEC-0012 AC-05
func TestDownloadStallTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &Fetcher{Base: base, Stream: pipeDoer{feed: func(_ context.Context, w *io.PipeWriter) {
			_, _ = w.Write([]byte("abc")) // then nothing
		}}}
		start := time.Now()
		err := f.Download(t.Context(), base+"/x.deb", 100, io.Discard, nil)
		synctest.Wait()
		if !errors.Is(err, ErrStalled) {
			t.Fatalf("err = %v", err)
		}
		if got := time.Since(start); got != StallTimeout {
			t.Fatalf("stalled after %s, want %s", got, StallTimeout)
		}
	})
}

// D15: a slow download that keeps making progress still ends after 10 min.
// AC: SPEC-0012 AC-05
func TestDownloadTotalTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &Fetcher{Base: base, Stream: pipeDoer{feed: func(ctx context.Context, w *io.PipeWriter) {
			for {
				select {
				case <-ctx.Done():
					return
				case <-time.After(59 * time.Second):
				}
				if _, err := w.Write([]byte("x")); err != nil {
					return
				}
			}
		}}}
		start := time.Now()
		err := f.Download(t.Context(), base+"/x.deb", 1<<20, io.Discard, nil)
		synctest.Wait()
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrStalled) {
			t.Fatalf("err = %v", err)
		}
		if got := time.Since(start); got != ArtifactTimeout {
			t.Fatalf("ended after %s, want %s", got, ArtifactTimeout)
		}
	})
}

// D15: index and manifest requests end after 30 s.
// AC: SPEC-0012 AC-05
func TestMetaTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &Fetcher{Base: base, Unary: pipeDoer{block: true}}
		start := time.Now()
		_, _, err := f.Pair(t.Context(), IndexURL(base, "stable"), release.MaxIndexBytes)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != MetaTimeout {
			t.Fatalf("err = %v after %s", err, time.Since(start))
		}
	})
}

// D3, D15: sizes are bounded by the manifest and the document limits.
// AC: SPEC-0012 AC-05
func TestFetchSizeBounds(t *testing.T) {
	big := &releaseServer{files: map[string][]byte{
		"/halvo/channels/stable.json":      bytes.Repeat([]byte("x"), release.MaxIndexBytes+1),
		"/halvo/channels/stable.json.sigs": []byte("sigs"),
		"/halvo/a.deb":                     []byte("0123456789"),
	}, fail: map[string]error{}}
	f := &Fetcher{Base: base, Unary: big, Stream: big}
	if _, _, err := f.Pair(t.Context(), IndexURL(base, "stable"), release.MaxIndexBytes); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized index: %v", err)
	}
	var buf bytes.Buffer
	if err := f.Download(t.Context(), base+"/a.deb", 9, &buf, nil); !errors.Is(err, release.ErrArtifactSize) {
		t.Fatalf("oversized artifact: %v", err)
	}
	if err := f.Download(t.Context(), base+"/a.deb", 11, &buf, nil); !errors.Is(err, release.ErrArtifactSize) {
		t.Fatalf("short artifact: %v", err)
	}
	if err := f.Download(t.Context(), base+"/missing.deb", 11, &buf, nil); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("missing artifact: %v", err)
	}
}

func TestValidReleaseURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://releases.example":           true,
		"https://releases.example/halvo/":    true,
		"http://releases.example":            false,
		"https://user:pw@releases.example":   false,
		"https://releases.example/?channel=": false,
		"https://releases.example/#x":        false,
		"releases.example":                   false,
		"file:///etc/passwd":                 false,
	} {
		if err := ValidReleaseURL(raw, false); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
	if err := ValidReleaseURL("http://127.0.0.1:8080", true); err != nil {
		t.Errorf("test build http: %v", err)
	}
}

// D29, D39: the update directory and its files are never followed through a
// symlink and must be private.
func TestAttackUpdateDirSymlinks(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "elsewhere")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tmp, "halvod")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if d, err := OpenDir(link); err == nil {
		d.Close()
		t.Fatal("OpenDir followed a symlinked update directory")
	}
	if _, err := OpenDir("relative/dir"); err == nil {
		t.Fatal("OpenDir accepted a relative path")
	}
	// A symlinked staging directory is refused.
	real := filepath.Join(tmp, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(real, stagingName)); err != nil {
		t.Fatal(err)
	}
	if d, err := OpenDir(real); err == nil {
		d.Close()
		t.Fatal("OpenDir followed a symlinked staging directory")
	}
	// Wider permissions on an own directory are narrowed.
	wide := filepath.Join(tmp, "wide")
	if err := os.Mkdir(wide, 0o755); err != nil { //nolint:gosec // deliberately too wide: OpenDir narrows it
		t.Fatal(err)
	}
	d, err := OpenDir(wide)
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(wide); fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	// A symlinked state file is refused, never followed.
	secret := filepath.Join(tmp, "secret.json")
	if err = os.WriteFile(secret, []byte(`{"schema":1,"run_id":"x","command_id":"y"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(secret, filepath.Join(wide, StateName)); err != nil {
		t.Fatal(err)
	}
	if _, err = d.Load(); err == nil {
		t.Fatal("Load followed a symlinked state file")
	}
	// Save replaces the symlink instead of writing through it.
	if err = d.Save(&RunState{RunID: "a", CommandID: "b"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(secret) //nolint:gosec // the test's own file
	if !strings.Contains(string(data), `"run_id":"x"`) {
		t.Fatalf("the symlink target was written: %s", data)
	}
	d.Close()
}
