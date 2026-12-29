//go:build linux || darwin

package archive

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// fakeHelper answers every archive with the same stream and end.
type fakeHelper struct {
	stream []byte
	end    error // after the stream; io.EOF if nil
	start  error
	closed int
}

func (h *fakeHelper) Decode(context.Context, *fs.Reader) (io.ReadCloser, error) {
	if h.start != nil {
		return nil, h.start
	}
	return &fakeStream{h: h, r: bytes.NewReader(h.stream)}, nil
}

type fakeStream struct {
	h *fakeHelper
	r *bytes.Reader
}

func (s *fakeStream) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if errors.Is(err, io.EOF) && s.h.end != nil {
		err = s.h.end
	}
	return n, err
}

func (s *fakeStream) Close() error { s.h.closed++; return nil }

var helperArchives = map[Format][]byte{
	Format7z:  append(bytes.Clone(Magic7z), make([]byte, 1<<10)...),
	FormatRar: append(bytes.Clone(MagicRar), make([]byte, 1<<10)...),
}

// TestDetectHelperFormats: the magic bytes name the two formats that need the
// helper, and nothing creates them.
// Task: TASK-0577
func TestDetectHelperFormats(t *testing.T) {
	e := newEnv(t, 0)
	for f, b := range helperArchives {
		e.put(t, "in."+string(f), b)
		got, err := Detect(context.Background(), e.root, "in."+string(f))
		if err != nil || got != f || !NeedsHelper(got) {
			t.Fatal(f, got, err)
		}
		if _, err = Compress(context.Background(), e.root, []string{"in." + string(f)}, "out", f, Limits{}, nil); !errors.Is(err, ErrInvalid) && !errors.Is(err, fs.ErrInvalidArgument) {
			t.Fatal(f, "was created:", err)
		}
	}
	for _, f := range []Format{FormatZip, FormatTar, FormatTarGzip, FormatTarBzip2, FormatTarXz, FormatTarZstd} {
		if NeedsHelper(f) {
			t.Fatal(f, "needs the helper")
		}
	}
}

// TestAttackHelperStream: the stream of the helper is as untrusted as any tar
// archive. An escaping name, a collision, an entry above the limits and a
// refusal, even one behind a whole stream, end the extraction, and links and
// devices are never created.
// AC: SPEC-0003 AC-55
func TestAttackHelperStream(t *testing.T) {
	file := func(name, data string) tarEntry { return tarEntry{hdr: tar.Header{Name: name}, data: data} }
	many := make([]tarEntry, 9)
	for i := range many {
		many[i] = file(strings.Repeat("f", i+1), "x")
	}
	whole := makeTar(t, file("a", "x"))
	for name, c := range map[string]struct {
		stream []byte
		end    error
		want   error
	}{
		"parent":           {stream: makeTar(t, file("../a", "x")), want: ErrUnsafeEntry},
		"absolute":         {stream: rawTar("/etc/passwd", '0', "x"), want: ErrUnsafeEntry},
		"inner parent":     {stream: makeTar(t, file("a/../../b", "x")), want: ErrUnsafeEntry},
		"collision":        {stream: makeTar(t, file("a", "x"), file("a", "y")), want: ErrInvalid},
		"below a file":     {stream: makeTar(t, file("a", "x"), file("a/b", "y")), want: ErrInvalid},
		"file size":        {stream: makeTar(t, file("a", strings.Repeat("x", 2049))), want: ErrLimit},
		"total size":       {stream: makeTar(t, file("a", strings.Repeat("x", 1000)), file("b", strings.Repeat("x", 1000)), file("c", strings.Repeat("x", 1000))), want: ErrLimit},
		"entries":          {stream: makeTar(t, many...), want: ErrLimit},
		"short entry":      {stream: whole[:512], want: ErrInvalid},
		"no tar":           {stream: bytes.Repeat([]byte("x"), 2048), want: ErrInvalid},
		"refused archive":  {stream: whole[:1024], end: HelperError(HelperEncrypted), want: ErrInvalid},
		"late refusal":     {stream: whole, end: HelperError(HelperInvalid), want: ErrInvalid},
		"helper out of it": {stream: whole[:512], end: errorf(ErrLimit, "memory"), want: ErrLimit},
		"late memory":      {stream: whole, end: errorf(ErrLimit, "memory"), want: ErrLimit},
		"unavailable":      {stream: nil, end: ErrUnavailable, want: ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, 0)
			for f, b := range helperArchives {
				h := &fakeHelper{stream: c.stream, end: c.end}
				_, _, err := e.extract(t, b, Limits{MaxEntries: 8, MaxTotalBytes: 2048, Helper: h})
				if !errors.Is(err, c.want) {
					t.Errorf("%s: got %v, want %v", f, err, c.want)
				}
				if c.end != nil && !strings.Contains(err.Error(), c.end.Error()) {
					t.Errorf("%s: the reason is lost: %v", f, err)
				}
				if h.closed != 1 {
					t.Errorf("%s: closed %d times", f, h.closed)
				}
			}
		})
	}
	t.Run("links and devices", func(t *testing.T) {
		e := newEnv(t, 0)
		h := &fakeHelper{stream: makeTar(t, file("a", "x"),
			tarEntry{hdr: tar.Header{Name: "sym", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}},
			tarEntry{hdr: tar.Header{Name: "hard", Typeflag: tar.TypeLink, Linkname: "a"}},
			tarEntry{hdr: tar.Header{Name: "dev", Typeflag: tar.TypeChar}}, tarEntry{hdr: tar.Header{Name: "fifo", Typeflag: tar.TypeFifo}})}
		dest, res, err := e.extract(t, helperArchives[Format7z], Limits{Helper: h})
		must(t, err)
		if got := keys(e.tree(t, dest)); got != "a" || res.SkippedBy != (Skips{Links: 2, Specials: 2}) {
			t.Fatalf("%q, %+v", got, res.SkippedBy)
		}
	})
}

// TestAttackHelperRatio: the ratio rule compares the stream with the size of
// the archive, because nobody sees how far the helper has read.
// AC: SPEC-0003 AC-55
func TestAttackHelperRatio(t *testing.T) {
	e := newEnv(t, 0)
	bomb := makeTar(t, tarEntry{hdr: tar.Header{Name: "zeros"}, data: strings.Repeat("\x00", 8<<20)})
	h := &fakeHelper{stream: bomb}
	archive := helperArchives[Format7z] // about 1 KiB
	if _, _, err := e.extract(t, archive, Limits{Helper: h, RatioGraceBytes: 1 << 20}); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	larger := append(bytes.Clone(archive), make([]byte, 1<<20)...)
	_, _, err := e.extract(t, larger, Limits{Helper: h, RatioGraceBytes: 1 << 20})
	must(t, err)
}

// TestNoHelper: without a helper the two formats are refused and nothing is
// decoded, and a node that cannot run it says so.
// Task: TASK-0577
func TestNoHelper(t *testing.T) {
	e := newEnv(t, 0)
	for f, b := range helperArchives {
		if _, _, err := e.extract(t, b, Limits{}); !errors.Is(err, ErrInvalid) {
			t.Fatal(f, err)
		}
		if _, _, err := e.extract(t, b, Limits{Helper: &fakeHelper{start: ErrUnavailable}}); !errors.Is(err, ErrUnavailable) {
			t.Fatal(f, err)
		}
	}
	// The other formats never ask it.
	h := &fakeHelper{start: ErrUnavailable}
	_, _, err := e.extract(t, makeTar(t, tarEntry{hdr: tar.Header{Name: "a"}, data: "x"}), Limits{Helper: h})
	must(t, err)
}
