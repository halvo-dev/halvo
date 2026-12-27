package webui

import (
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/halvo/halvo/internal/panel/i18n"
)

// SPEC-0013 D16 (TASK-0124): the served pages carry the language the
// panel resolved for the request; assets and a page without the
// attribute are unchanged.
func TestLocalizedHandler(t *testing.T) {
	build := fstest.MapFS{
		"index.html":       {Data: []byte(`<!doctype html><html lang="en"><head></head><body>app</body></html>`)},
		"assets/app.js":    {Data: []byte(`const s = '<html lang="en">';`)},
		"placeholder.html": {Data: []byte(`placeholder`)},
	}
	get := func(h http.Handler, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		return rec
	}
	for lang, want := range map[string]string{"de": `<html lang="de">`, "pt-BR": `<html lang="pt-BR">`, "zh-Hant-TW": `<html lang="zh-Hant-TW">`, "": `<html lang="en">`, "de-": `<html lang="en">`, "de-DE\n": `<html lang="en">`, `x" onload="`: `<html lang="en">`} {
		h := LocalizedHandler(build, func(*http.Request) string { return lang })
		for _, path := range []string{"/", "/servers/srv_1"} {
			rec := get(h, path)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) || rec.Header().Get("Vary") != "Accept-Language" {
				t.Errorf("%q %s: %d %v %s", lang, path, rec.Code, rec.Header(), rec.Body)
			}
		}
		if rec := get(h, "/assets/app.js"); rec.Body.String() != `const s = '<html lang="en">';` || rec.Header().Get("Vary") != "" {
			t.Errorf("%q: an asset was rewritten: %s", lang, rec.Body)
		}
	}
	if rec := get(Handler(build), "/"); !strings.Contains(rec.Body.String(), `<html lang="en">`) || rec.Header().Get("Vary") != "" {
		t.Errorf("Handler without a locale: %v %s", rec.Header(), rec.Body)
	}
	if rec := get(LocalizedHandler(fstest.MapFS{"placeholder.html": {Data: []byte("placeholder")}}, func(*http.Request) string { return "de" }), "/"); rec.Body.String() != "placeholder" {
		t.Errorf("placeholder: %s", rec.Body)
	}
}

// Audit WEB-01 (TASK-0187): assets are served precompressed by
// Accept-Encoding with long-lived caching; their copies are not reachable
// by name.
func TestPrecompressedAssets(t *testing.T) {
	js := strings.Repeat("console.log('halvo');\n", 64)
	build := fstest.MapFS{
		"index.html":           {Data: []byte(`<html lang="en"></html>`)},
		"assets/app.js":        {Data: []byte(js)},
		"assets/app.js.br":     {Data: []byte("BR")},
		"assets/app.js.gz":     {Data: []byte("GZ")},
		"assets/font.woff2":    {Data: []byte("woff2")},
		"assets/big.css":       {Data: []byte("a{}")},
		"assets/big.css.gz":    {Data: []byte("a compressed copy that is larger")},
		"assets/orphan.txt.gz": {Data: []byte("only a gzip file")},
	}
	h := Handler(build)
	etags := map[string]string{}
	for _, tc := range []struct{ accept, encoding, body string }{
		{"gzip, deflate, br, zstd", "br", "BR"},
		{"gzip", "gzip", "GZ"},
		{"x-gzip", "gzip", "GZ"},
		{"br;q=0.5, gzip", "gzip", "GZ"},
		{"BR;Q=1.0, gzip;q=0.9", "br", "BR"},
		{"br;q=0, *", "gzip", "GZ"},
		{"*", "br", "BR"},
		{"*;q=0", "", js},
		{"identity", "", js},
		{"", "", js},
		{"br;q=x", "", js},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/app.js", nil)
		if tc.accept != "" {
			req.Header.Set("Accept-Encoding", tc.accept)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		hd := rec.Header()
		if rec.Code != http.StatusOK || rec.Body.String() != tc.body || hd.Get("Content-Encoding") != tc.encoding ||
			hd.Get("Vary") != "Accept-Encoding" || hd.Get("Cache-Control") != immutableCache ||
			!strings.HasPrefix(hd.Get("Content-Type"), "text/javascript") || hd.Get("Content-Length") != strconv.Itoa(len(tc.body)) {
			t.Errorf("Accept-Encoding %q: %d %v %.20q", tc.accept, rec.Code, hd, rec.Body)
		}
		etag := hd.Get("ETag")
		if !strings.HasPrefix(etag, `"`) || len(etag) < 10 {
			t.Errorf("Accept-Encoding %q: ETag %q is not strong", tc.accept, etag)
		}
		if prev, ok := etags[tc.encoding]; ok && prev != etag {
			t.Errorf("encoding %q: ETag changed between requests: %q, %q", tc.encoding, prev, etag)
		}
		etags[tc.encoding] = etag
	}
	if etags["br"] == etags["gzip"] || etags["br"] == etags[""] || etags["gzip"] == etags[""] {
		t.Errorf("each encoding needs its own ETag: %v", etags)
	}

	// Revalidation and HEAD use the negotiated representation.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/app.js", nil)
	req.Header.Set("Accept-Encoding", "br")
	req.Header.Set("If-None-Match", etags["br"])
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") != "" || rec.Header().Get("Content-Encoding") != "" {
		t.Errorf("If-None-Match: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	// A range of compressed bytes is not served: the whole representation is.
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Range", "bytes=0-0")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "GZ" || rec.Header().Get("Content-Length") != "2" {
		t.Errorf("Range on an encoded response: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	req = httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/assets/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("ETag") != etags["gzip"] {
		t.Errorf("HEAD: %d %v", rec.Code, rec.Header())
	}

	get := func(path, accept string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Header.Set("Accept-Encoding", accept)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for _, path := range []string{"/assets/app.js.br", "/assets/app.js.gz"} {
		if rec := get(path, "br, gzip"); rec.Code != http.StatusNotFound {
			t.Errorf("%s is served by its own name: %d", path, rec.Code)
		}
	}
	// Without copies, or with copies that are not smaller, the file goes out as is.
	for path, body := range map[string]string{"/assets/font.woff2": "woff2", "/assets/big.css": "a{}"} {
		rec := get(path, "br, gzip")
		if rec.Body.String() != body || rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("Vary") != "" || rec.Header().Get("Cache-Control") != immutableCache {
			t.Errorf("%s: %v %q", path, rec.Header(), rec.Body)
		}
	}
	// A .gz without its file is an ordinary file.
	if rec := get("/assets/orphan.txt.gz", "gzip"); rec.Code != http.StatusOK || rec.Body.String() != "only a gzip file" || rec.Header().Get("Content-Encoding") != "" {
		t.Errorf("orphan .gz: %d %v", rec.Code, rec.Header())
	}
}

// Audit WEB-01 (TASK-0187): pages and other unhashed files are
// revalidated on every use against a strong ETag; a page in another
// language has its own ETag and is compressed once.
func TestPageCaching(t *testing.T) {
	page := `<!doctype html><html lang="en"><head>` + strings.Repeat(`<link rel="modulepreload" href="/assets/x.js">`, 40) + `</head></html>`
	build := fstest.MapFS{
		"index.html":    {Data: []byte(page)},
		"index.html.br": {Data: []byte("BR-en")},
		"favicon.svg":   {Data: []byte("<svg/>")},
	}
	lang := "en"
	h := LocalizedHandler(build, func(*http.Request) string { return lang })
	get := func(path, accept, inm string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Header.Set("Accept-Encoding", accept)
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// The built language: the build's copy, revalidated by ETag.
	en := get("/servers/srv_1", "br, gzip", "")
	if en.Code != http.StatusOK || en.Body.String() != "BR-en" || en.Header().Get("Cache-Control") != "no-cache" ||
		en.Header().Get("Content-Encoding") != "br" || !strings.HasPrefix(en.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("en page: %d %v %q", en.Code, en.Header(), en.Body)
	}
	if vary := en.Header().Values("Vary"); strings.Join(vary, ",") != "Accept-Language,Accept-Encoding" {
		t.Errorf("Vary %v", vary)
	}
	if rec := get("/", "br, gzip", en.Header().Get("ETag")); rec.Code != http.StatusNotModified {
		t.Errorf("revalidating the page: %d", rec.Code)
	}

	// Another language: rewritten, gzip-compressed once, its own ETag.
	lang = "de"
	de := get("/", "br, gzip", "")
	if de.Code != http.StatusOK || de.Header().Get("Content-Encoding") != "gzip" || de.Header().Get("ETag") == en.Header().Get("ETag") {
		t.Fatalf("de page: %d %v", de.Code, de.Header())
	}
	zr, err := gzip.NewReader(de.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(zr)
	if err != nil || string(body) != strings.Replace(page, `lang="en"`, `lang="de"`, 1) {
		t.Errorf("de page body: %v %.60q", err, body)
	}
	if rec := get("/", "br, gzip", de.Header().Get("ETag")); rec.Code != http.StatusNotModified {
		t.Errorf("revalidating the de page: %d", rec.Code)
	}
	if rec := get("/", "br, gzip", en.Header().Get("ETag")); rec.Code != http.StatusOK {
		t.Errorf("the en ETag matched the de page: %d", rec.Code)
	}
	plain := get("/", "", "")
	if plain.Header().Get("Content-Encoding") != "" || !strings.Contains(plain.Body.String(), `<html lang="de">`) || plain.Header().Get("ETag") == de.Header().Get("ETag") {
		t.Errorf("uncompressed de page: %v", plain.Header())
	}

	// Unhashed files outside assets/ are revalidated too.
	if rec := get("/favicon.svg", "", ""); rec.Header().Get("Cache-Control") != "no-cache" || rec.Header().Get("ETag") == "" || rec.Header().Get("Vary") != "" {
		t.Errorf("favicon: %v", rec.Header())
	}

	// Beyond the cached languages, pages are still rewritten correctly.
	for i := range 3 * maxPageLanguages {
		lang = "x" + strings.Repeat("a", i%7) + string(rune('a'+i%26))
		if rec := get("/", "gzip", ""); !strings.Contains(decoded(t, rec), `<html lang="`+lang+`">`) {
			t.Fatalf("lang %q: %v", lang, rec.Header())
		}
	}
	lang = `x" onload="`
	if rec := get("/", "", ""); !strings.Contains(rec.Body.String(), `<html lang="en">`) {
		t.Errorf("invalid lang rewrote the page")
	}
}

// TASK-0187: the cache of page variants per language stays bounded, and
// languages withLang ignores are never stored.
func TestPageLanguagesBounded(t *testing.T) {
	files, err := load(fstest.MapFS{"index.html": {Data: []byte(`<html lang="en">` + strings.Repeat("x", 512) + `</html>`)}})
	if err != nil {
		t.Fatal(err)
	}
	f := files["index.html"]
	for i := range 4 * maxPageLanguages {
		lang := "x" + string(rune('a'+i%26)) + "-" + strconv.Itoa(100+i)
		_ = f.forLang(lang)
		_ = f.forLang(`"` + strconv.Itoa(i))
	}
	if n := len(f.langs); n > maxPageLanguages {
		t.Errorf("%d page variants cached, want at most %d", n, maxPageLanguages)
	}
	if v := f.forLang("en"); v != f.base {
		t.Error("the built language does not use the build's variants")
	}
}

// Every language of Halvo reaches <html lang> and has a cached, compressed page.
//
// Task: TASK-0602 AC-03
func TestPageInEveryLanguage(t *testing.T) {
	files, err := load(fstest.MapFS{"index.html": {Data: []byte(`<html lang="en">` + strings.Repeat("x", 512) + `</html>`)}})
	if err != nil {
		t.Fatal(err)
	}
	f := files["index.html"]
	for _, lang := range i18n.Locales {
		v := f.forLang(lang)
		if !strings.HasPrefix(string(v.identity.data), `<html lang="`+lang+`">`) {
			t.Errorf("%s: %.24s", lang, v.identity.data)
		}
		if lang != "en" && (v.gz == nil || f.forLang(lang) != v) {
			t.Errorf("%s: not compressed or not cached", lang)
		}
	}
}

// TASK-0187: files are read when the handler is created, not per request.
func TestReadsOnceAtStartup(t *testing.T) {
	counting := &countingFS{FS: fstest.MapFS{
		"index.html":    {Data: []byte(`<html lang="en"></html>`)},
		"assets/app.js": {Data: []byte("x")},
	}}
	h := LocalizedHandler(counting, func(*http.Request) string { return "de" })
	opened := counting.opens.Load()
	if opened == 0 {
		t.Fatal("nothing read at startup")
	}
	for _, path := range []string{"/", "/assets/app.js", "/servers", "/assets/missing.js", "/"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	}
	if n := counting.opens.Load(); n != opened {
		t.Errorf("%d opens while serving", n-opened)
	}
}

type countingFS struct {
	fs.FS
	opens atomic.Int64
}

func (c *countingFS) Open(name string) (fs.File, error) {
	c.opens.Add(1)
	return c.FS.Open(name)
}

func decoded(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if rec.Header().Get("Content-Encoding") != "gzip" {
		return rec.Body.String()
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
