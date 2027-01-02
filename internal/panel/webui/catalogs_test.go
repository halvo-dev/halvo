package webui

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

const catalogPath = "/assets/messages-signed-in-Ab_1.js"

// catalogText does not repeat, so its gzip copy is longer than one read.
func catalogText() string {
	var b strings.Builder
	for i := range 20_000 {
		b.WriteString(strconv.Itoa(i*7919%100_003) + ",")
	}
	return b.String()
}

// catalogHandlers serve the same catalog: with its uncompressed file, and
// with the copies alone, as the build leaves it.
func catalogHandlers(t *testing.T, text string) (whole, packed http.Handler, gz []byte) {
	t.Helper()
	name := strings.TrimPrefix(catalogPath, "/")
	gz = gzipped([]byte(text))
	build := fstest.MapFS{
		"index.html":  {Data: []byte(`<html lang="en"></html>`)},
		name + ".br":  {Data: []byte("BR")},
		name + ".gz":  {Data: gz},
		"assets/x.js": {Data: []byte("x")},
	}
	packed = Handler(build)
	with := fstest.MapFS{name: {Data: []byte(text)}}
	for k, v := range build {
		with[k] = v
	}
	return Handler(with), packed, gz
}

func ask(t *testing.T, h http.Handler, method string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, catalogPath, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// The build leaves out the uncompressed catalogs. Nobody can tell: every
// answer has the status, the headers and the body that it has with them.
//
// Task: TASK-0603
func TestPackedCatalogAnswersLikeTheFile(t *testing.T) {
	text := catalogText()
	whole, packed, gz := catalogHandlers(t, text)
	plain := ask(t, whole, http.MethodGet, nil).Header().Get("ETag")
	for name, header := range map[string]map[string]string{
		"no Accept-Encoding":       nil,
		"a browser":                {"Accept-Encoding": "gzip, deflate, br, zstd"},
		"gzip":                     {"Accept-Encoding": "gzip"},
		"gzip preferred":           {"Accept-Encoding": "br;q=0.5, gzip"},
		"br refused":               {"Accept-Encoding": "br;q=0, *"},
		"both refused":             {"Accept-Encoding": "br;q=0, gzip;q=0"},
		"all refused":              {"Accept-Encoding": "*;q=0"},
		"identity":                 {"Accept-Encoding": "identity"},
		"an unknown coding":        {"Accept-Encoding": "zstd"},
		"revalidated":              {"If-None-Match": plain},
		"revalidated, compressed":  {"If-None-Match": plain, "Accept-Encoding": "gzip"},
		"changed":                  {"If-None-Match": `"other"`},
		"failed precondition":      {"If-Match": `"other"`},
		"the first bytes":          {"Range": "bytes=0-9"},
		"bytes from the middle":    {"Range": "bytes=70000-70999"},
		"the last bytes":           {"Range": "bytes=-5"},
		"to the end":               {"Range": "bytes=" + strconv.Itoa(len(text)-3) + "-"},
		"past the end":             {"Range": "bytes=" + strconv.Itoa(len(text)) + "-"},
		"no range":                 {"Range": "lines=1-2"},
		"range of this version":    {"Range": "bytes=5-6", "If-Range": plain},
		"range of another version": {"Range": "bytes=5-6", "If-Range": `"other"`},
		"range of a copy":          {"Range": "bytes=5-6", "Accept-Encoding": "gzip"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			want, got := ask(t, whole, method, header), ask(t, packed, method, header)
			if got.Code != want.Code || got.Body.String() != want.Body.String() {
				t.Errorf("%s %s: %d with %d bytes, want %d with %d", method, name, got.Code, got.Body.Len(), want.Code, want.Body.Len())
			}
			for _, h := range []http.Header{want.Header(), got.Header()} {
				if len(h.Values("Vary")) != 1 || h.Get("Vary") != "Accept-Encoding" {
					t.Errorf("%s %s: Vary %v", method, name, h.Values("Vary"))
				}
			}
			for k := range want.Header() {
				if g, w := got.Header().Get(k), want.Header().Get(k); g != w {
					t.Errorf("%s %s: %s %q, want %q", method, name, k, g, w)
				}
			}
			if len(got.Header()) != len(want.Header()) {
				t.Errorf("%s %s: headers %v, want %v", method, name, got.Header(), want.Header())
			}
		}
	}

	rec := ask(t, packed, http.MethodGet, nil)
	h := rec.Header()
	if rec.Body.String() != text || h.Get("Content-Length") != strconv.Itoa(len(text)) || h.Get("Content-Encoding") != "" ||
		h.Get("Cache-Control") != immutableCache || !strings.HasPrefix(h.Get("Content-Type"), "text/javascript") || h.Get("ETag") == "" {
		t.Errorf("unpacked: %d %v, %d bytes", rec.Code, h, rec.Body.Len())
	}
	if rec := ask(t, packed, http.MethodGet, map[string]string{"Accept-Encoding": "gzip"}); !bytes.Equal(rec.Body.Bytes(), gz) {
		t.Error("gzip is not the copy of the build")
	}
}

// Several ranges in one request would unpack the file once for each, so the
// answer is the whole file.
//
// Task: TASK-0603
func TestPackedCatalogRefusesSeveralRanges(t *testing.T) {
	text := catalogText()
	_, packed, _ := catalogHandlers(t, text)
	rec := ask(t, packed, http.MethodGet, map[string]string{"Range": "bytes=0-1,70000-70001"})
	if rec.Code != http.StatusOK || rec.Body.String() != text || rec.Header().Get("Content-Range") != "" {
		t.Errorf("%d %v, %d bytes", rec.Code, rec.Header(), rec.Body.Len())
	}
}

// Only the catalogs come without their file; the copies have no address.
//
// Task: TASK-0603
func TestPackedCatalogFiles(t *testing.T) {
	gz := gzipped([]byte(strings.Repeat("halvo ", 100)))
	h := Handler(fstest.MapFS{
		"index.html":              {Data: []byte(`<html lang="en"></html>`)},
		"assets/messages-a.js.gz": {Data: gz},
		"assets/messages-b.js":    {Data: []byte("uncompressed")},
		"assets/app.js.gz":        {Data: gz},
	})
	for path, want := range map[string]int{
		"/assets/messages-a.js": http.StatusOK, "/assets/messages-a.js.gz": http.StatusNotFound,
		// A development build has no copies.
		"/assets/messages-b.js": http.StatusOK,
		"/assets/app.js":        http.StatusNotFound,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
	if _, err := load(fstest.MapFS{"assets/messages-a.js.gz": {Data: gz[:len(gz)/2]}}); err == nil {
		t.Error("a damaged catalog was accepted")
	}
}

// The content is unpacked as it is read and never held as a whole.
//
// Task: TASK-0603
func TestUnpackerStreams(t *testing.T) {
	text := bytes.Repeat([]byte("0123456789abcdef"), 1<<20) // 16 MiB
	rep, err := newPackedRepresentation(gzipped(text))
	if err != nil {
		t.Fatal(err)
	}
	if rep.size != int64(len(text)) || len(rep.data) > len(text)/100 {
		t.Fatalf("size %d, %d bytes kept", rep.size, len(rep.data))
	}
	buf := make([]byte, 32<<10)
	got := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if n, err := io.CopyBuffer(struct{ io.Writer }{io.Discard}, rep.content(), buf); err != nil || n != rep.size {
				b.Fatal(n, err)
			}
		}
	}).AllocedBytesPerOp()
	if got > 1<<20 {
		t.Errorf("%d bytes allocated to send %d", got, rep.size)
	}

	c := rep.content()
	at := func(offset int64, whence int) string {
		t.Helper()
		if _, err := c.Seek(offset, whence); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 4)
		n, err := io.ReadFull(c, b)
		if err != nil && n != 0 {
			t.Fatal(err)
		}
		return string(b[:n])
	}
	for _, c := range []struct {
		offset int64
		whence int
		want   string
	}{{3, io.SeekStart, "3456"}, {2, io.SeekCurrent, "9abc"}, {-4, io.SeekEnd, "cdef"}, {0, io.SeekEnd, ""}, {0, io.SeekStart, "0123"}} {
		if got := at(c.offset, c.whence); got != c.want {
			t.Errorf("Seek(%d, %d): %q, want %q", c.offset, c.whence, got, c.want)
		}
	}
	if _, err := c.Seek(-1, io.SeekStart); err == nil {
		t.Error("a negative position was accepted")
	}
}
