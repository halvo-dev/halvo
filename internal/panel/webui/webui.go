// Package webui serves the embedded SPA (01 §2, SPEC-0001 § Setup). Without
// a web build only the committed placeholder page exists, so `go build`
// works without one. All scripts are files; the security headers come from
// the panel middleware.
package webui

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/panel/i18n"
)

//go:embed all:dist
var embedded embed.FS

const (
	indexName       = "index.html"
	placeholderName = "placeholder.html"

	// Audit WEB-01 (TASK-0187): the build names everything below assets/
	// by content hash, so a browser may keep it for a year without asking;
	// every other file is revalidated by its ETag on each use.
	immutableCache = "public, max-age=31536000, immutable"
	revalidate     = "no-cache"

	// The message catalogs, which the build keeps as .br and .gz only
	// (web/app/scripts/precompress.mjs).
	catalogPrefix = "assets/messages-"
)

// maxPageLanguages bounds the cached page variants per HTML file (one per
// document language, SPEC-0013 D16): room for every language of Halvo. Further
// ones are served rewritten but uncompressed and uncached.
var maxPageLanguages = len(i18n.Locales)

// FS returns the embedded dist directory.
func FS() fs.FS {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		panic(err) // the embed pattern guarantees the directory
	}
	return sub
}

// Handler serves files from fsys. Paths without a file fall back to
// index.html (client-side routes), or to the placeholder page when no
// build is present. Only GET and HEAD are served.
func Handler(fsys fs.FS) http.Handler { return LocalizedHandler(fsys, nil) }

// LocalizedHandler is Handler with the document language of the HTML
// pages set per request (SPEC-0013 D16): locale returns the language for
// a page load ("" keeps the built one), which replaces the first
// <html lang="…"> of the page. The panel passes Accept-Language, then
// app.default_locale; a stored choice or the account language is the
// SPA's (TASK-0125), which reads this attribute as the signed-out
// fallback.
//
// Audit WEB-01 (TASK-0187): every file of fsys is read once, here, with
// its strong ETag. The build's precompressed copies (name.br, name.gz,
// written by web/app/scripts/precompress.mjs) are served in place of the
// file by Accept-Encoding and are not reachable by their own names. A
// page in another language than the built one is gzip-compressed once per
// language at its first request.
//
// TASK-0603: the build leaves out the uncompressed message catalogs, which
// weigh more than the rest of the panel's web files. A client that accepts
// neither copy gets the gzip copy unpacked while it is sent.
func LocalizedHandler(fsys fs.FS, locale func(*http.Request) string) http.Handler {
	files, err := load(fsys)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" || name == placeholderName {
			name = indexName
		}
		if f := files[name]; f != nil {
			f.serve(w, r, locale)
			return
		}
		if path.Ext(name) != "" && name != indexName {
			http.NotFound(w, r)
			return
		}
		for _, fallback := range []string{indexName, placeholderName} {
			if f := files[fallback]; f != nil {
				f.serve(w, r, locale)
				return
			}
		}
		http.NotFound(w, r)
	})
}

// representation is one encoding of a file's content.
type representation struct {
	data   []byte // with packed, the gzip copy of the content
	size   int64  // of the content
	etag   string // strong, quoted
	packed bool
}

func newRepresentation(data []byte) *representation {
	sum := sha256.Sum256(data)
	return &representation{data: data, size: int64(len(data)), etag: etag(sum[:])}
}

// newPackedRepresentation is the content of a gzip copy. Its ETag and size are
// those of the content, which is unpacked once here and not kept.
func newPackedRepresentation(gz []byte) (*representation, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	sum := sha256.New()
	size, err := io.Copy(sum, zr) //nolint:gosec // the build's own file, read as a stream
	if err != nil {
		return nil, err
	}
	return &representation{data: gz, size: size, etag: etag(sum.Sum(nil)), packed: true}, nil
}

func etag(sum []byte) string { return `"` + hex.EncodeToString(sum[:16]) + `"` }

func (r *representation) content() io.ReadSeeker {
	if r.packed {
		return &unpacker{gz: r.data, size: r.size}
	}
	return bytes.NewReader(r.data)
}

// unpacker reads the content of a gzip copy as a stream. Seek only notes the
// place; the next Read unpacks up to it.
type unpacker struct {
	gz     []byte
	size   int64
	offset int64        // where the next Read starts
	zr     *gzip.Reader // nil before the first Read and after a Seek
}

func (u *unpacker) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += u.offset
	case io.SeekEnd:
		offset += u.size
	}
	if offset < 0 {
		return 0, errors.New("webui: negative position")
	}
	u.offset, u.zr = offset, nil
	return offset, nil
}

func (u *unpacker) Read(p []byte) (int, error) {
	if u.zr == nil {
		if u.offset >= u.size {
			return 0, io.EOF
		}
		zr, err := gzip.NewReader(bytes.NewReader(u.gz))
		if err != nil {
			return 0, err
		}
		if _, err := io.CopyN(io.Discard, zr, u.offset); err != nil {
			return 0, err
		}
		u.zr = zr
	}
	n, err := u.zr.Read(p)
	u.offset += int64(n)
	return n, err
}

// variants are the representations of one content: identity, and the
// encoded ones that are smaller (nil otherwise).
type variants struct {
	identity *representation
	br, gz   *representation
}

func (v *variants) encoded() bool { return v.br != nil || v.gz != nil }

// file is a servable file of the build, read at startup.
type file struct {
	name        string
	contentType string
	cache       string
	base        *variants
	page        bool // HTML: the document language is set per request

	mu    sync.Mutex
	langs map[string]*variants // page variants by document language
}

// load reads every regular file of fsys and pairs it with its
// precompressed copies.
func load(fsys fs.FS) (map[string]*file, error) {
	data := map[string][]byte{}
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		data[name] = b
		return nil
	})
	if err != nil {
		return nil, err
	}
	files := make(map[string]*file, len(data))
	for name, b := range data {
		var identity *representation
		if base, ok := sidecarOf(name); ok && data[base] != nil {
			continue // served as an encoding of base
		} else if ok && strings.HasPrefix(base, catalogPrefix) && data[base+".gz"] != nil {
			if name == base+".br" {
				continue // the .gz stands for both
			}
			name = base
			if identity, err = newPackedRepresentation(b); err != nil {
				return nil, fmt.Errorf("webui: unpack %s.gz: %w", base, err)
			}
		} else {
			identity = newRepresentation(b)
		}
		v := &variants{identity: identity}
		if br := data[name+".br"]; br != nil && int64(len(br)) < identity.size {
			v.br = newRepresentation(br)
		}
		if gz := data[name+".gz"]; gz != nil && int64(len(gz)) < identity.size {
			v.gz = newRepresentation(gz)
		}
		f := &file{name: name, contentType: contentType(name, b), cache: revalidate, base: v, page: path.Ext(name) == ".html"}
		if strings.HasPrefix(name, "assets/") {
			f.cache = immutableCache
		}
		files[name] = f
	}
	return files, nil
}

// sidecarOf returns the file a precompressed copy belongs to.
func sidecarOf(name string) (string, bool) {
	for _, ext := range []string{".br", ".gz"} {
		if base, ok := strings.CutSuffix(name, ext); ok {
			return base, true
		}
	}
	return "", false
}

func contentType(name string, data []byte) string {
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return http.DetectContentType(data)
}

func (f *file) serve(w http.ResponseWriter, r *http.Request, locale func(*http.Request) string) {
	v := f.base
	h := w.Header()
	if f.page && locale != nil {
		h.Add("Vary", "Accept-Language")
		v = f.forLang(locale(r))
	}
	rep := v.identity
	if v.encoded() {
		h.Add("Vary", "Accept-Encoding")
		switch negotiate(r.Header.Values("Accept-Encoding"), v.br != nil, v.gz != nil) {
		case "br":
			rep = v.br
			h.Set("Content-Encoding", "br")
		case "gzip":
			rep = v.gz
			h.Set("Content-Encoding", "gzip")
		}
	}
	h.Set("Content-Type", f.contentType)
	h.Set("Cache-Control", f.cache)
	h.Set("ETag", rep.etag)
	if rep != v.identity {
		// ServeContent sends no Content-Length with a Content-Encoding, and
		// a byte range of compressed bytes is of no use to a browser: an
		// encoded response is always the whole representation (RFC 9110
		// §14.2 lets a server ignore Range).
		r = r.Clone(r.Context())
		r.Header.Del("Range")
		w = lengthWriter{ResponseWriter: w, length: len(rep.data)}
	} else if rep.packed && strings.Contains(r.Header.Get("Range"), ",") {
		// Each of several ranges would unpack the file from its start again.
		r = r.Clone(r.Context())
		r.Header.Del("Range")
	}
	http.ServeContent(w, r, f.name, time.Time{}, rep.content())
}

// lengthWriter adds the Content-Length of a whole encoded representation
// to a 200 response (not to a 304 or 412, which have no body).
type lengthWriter struct {
	http.ResponseWriter
	length int
}

func (w lengthWriter) WriteHeader(code int) {
	if code == http.StatusOK {
		w.Header().Set("Content-Length", strconv.Itoa(w.length))
	}
	w.ResponseWriter.WriteHeader(code)
}

// forLang returns the page variants with the document language lang,
// built once per language.
func (f *file) forLang(lang string) *variants {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v, ok := f.langs[lang]; ok {
		return v
	}
	page := withLang(f.base.identity.data, lang)
	if bytes.Equal(page, f.base.identity.data) {
		return f.base // the built language, or one withLang does not apply
	}
	v := &variants{identity: newRepresentation(page)}
	if len(f.langs) >= maxPageLanguages {
		return v
	}
	if gz := gzipped(page); len(gz) < len(page) {
		v.gz = newRepresentation(gz)
	}
	if f.langs == nil {
		f.langs = map[string]*variants{}
	}
	f.langs[lang] = v
	return v
}

func gzipped(data []byte) []byte {
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression) // a valid level never fails
	_, _ = zw.Write(data)                                    // writes to a bytes.Buffer do not fail
	_ = zw.Close()
	return buf.Bytes()
}

// negotiate picks the content coding from Accept-Encoding (RFC 9110
// §12.5.3): the available one with the highest weight, Brotli on a tie;
// "" is identity. A coding the header does not name, directly or by "*",
// is not acceptable.
func negotiate(header []string, br, gz bool) string {
	weights := map[string]float64{}
	for _, line := range header {
		for item := range strings.SplitSeq(line, ",") {
			coding, params, _ := strings.Cut(item, ";")
			coding = strings.ToLower(strings.TrimSpace(coding))
			if coding == "" {
				continue
			}
			weights[coding] = weight(params)
		}
	}
	q := func(coding string, aliases ...string) float64 {
		for _, c := range append([]string{coding}, aliases...) {
			if w, ok := weights[c]; ok {
				return w
			}
		}
		return weights["*"]
	}
	qbr, qgz := 0.0, 0.0
	if br {
		qbr = q("br")
	}
	if gz {
		qgz = q("gzip", "x-gzip")
	}
	switch {
	case qbr > 0 && qbr >= qgz:
		return "br"
	case qgz > 0:
		return "gzip"
	}
	return ""
}

// weight is the q parameter of an Accept-Encoding item (1 without one, 0
// when invalid).
func weight(params string) float64 {
	for p := range strings.SplitSeq(params, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
			continue
		}
		w, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || w < 0 || w > 1 {
			return 0
		}
		return w
	}
	return 1
}

// langAttr is the document language of a page as the build writes it.
var langAttr = []byte(`<html lang="`)

// languageTag is a language with at most two more subtags (region, script):
// "de", "pt-BR", "zh-Hant-TW". Nothing in it can end an attribute.
var languageTag = regexp.MustCompile(`^[A-Za-z]{2,8}(-[A-Za-z0-9]{2,8}){0,2}$`)

// withLang replaces the value of the first <html lang="…"> with lang, a
// language tag; anything else leaves the page unchanged.
func withLang(page []byte, lang string) []byte {
	if !languageTag.MatchString(lang) {
		return page
	}
	i := bytes.Index(page, langAttr)
	if i < 0 {
		return page
	}
	start := i + len(langAttr)
	end := bytes.IndexByte(page[start:], '"')
	if end < 0 {
		return page
	}
	out := make([]byte, 0, len(page)+len(lang))
	out = append(out, page[:start]...)
	out = append(out, lang...)
	return append(out, page[start+end:]...)
}
