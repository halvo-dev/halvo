package icon

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/icon/icontest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

var red = icontest.Red

func decoded(t *testing.T, i Icon) *image.NRGBA {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(i.PNG))
	if err != nil {
		t.Fatalf("the icon is no PNG: %v", err)
	}
	if img.Bounds() != image.Rect(0, 0, i.Width, i.Height) || i.Width < 1 || i.Height < 1 || i.Width > MaxSide || i.Height > MaxSide {
		t.Fatalf("the icon is %v, reported as %d × %d", img.Bounds(), i.Width, i.Height)
	}
	out := image.NewNRGBA(img.Bounds())
	for y := range i.Height {
		for x := range i.Width {
			out.Set(x, y, img.At(x, y))
		}
	}
	return out
}

func near(a, b color.NRGBA) bool {
	d := func(x, y uint8) bool { return max(x, y)-min(x, y) <= 8 }
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B) && d(a.A, b.A)
}

// process runs Process in a bubble, whose clock stands still while a picture
// is worked on: on a busy machine no valid picture passes the deadline.
func process(t *testing.T, b []byte) (i Icon, err error) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { i, err = NewProcessor(slog.New(slog.DiscardHandler)).Process(t.Context(), b) })
	return i, err
}

// Task: TASK-0571
func TestFormatsBecomePNG(t *testing.T) {
	for name, c := range map[string]struct {
		in   []byte
		w, h int
	}{
		"png":              {icontest.PNG(t, icontest.Solid(300, 200, red)), 300, 200},
		"png over 512":     {icontest.PNG(t, icontest.Solid(1024, 512, red)), 512, 256},
		"png portrait":     {icontest.PNG(t, icontest.Solid(600, 900, red)), 341, 512},
		"png thin":         {icontest.PNG(t, icontest.Solid(4096, 16, red)), 512, 2},
		"png smallest":     {icontest.PNG(t, icontest.Solid(MinSourceSide, MinSourceSide, red)), 16, 16},
		"png most pixels":  {icontest.PNG(t, icontest.Solid(2048, 2048, red)), 512, 512},
		"jpeg":             {icontest.JPEG(t, icontest.Solid(800, 800, red)), 512, 512},
		"gif, first frame": {icontest.GIF(t, 64, 48, image.Rect(0, 0, 64, 48)), 64, 48},
	} {
		t.Run(name, func(t *testing.T) {
			i, err := process(t, c.in)
			if err != nil {
				t.Fatal(err)
			}
			if i.Width != c.w || i.Height != c.h {
				t.Errorf("%d × %d, want %d × %d", i.Width, i.Height, c.w, c.h)
			}
			img := decoded(t, i)
			for _, at := range []image.Point{{}, {X: i.Width / 2, Y: i.Height / 2}, {X: i.Width - 1, Y: i.Height - 1}} {
				if got := img.NRGBAAt(at.X, at.Y); !near(got, red) {
					t.Errorf("pixel %v is %v, want %v", at, got, red)
				}
			}
		})
	}
	t.Run("webp", func(t *testing.T) {
		i, err := process(t, icontest.WebP(700, 350))
		if err != nil {
			t.Fatal(err)
		}
		if decoded(t, i); i.Width != 512 || i.Height != 256 {
			t.Errorf("%d × %d, want 512 × 256", i.Width, i.Height)
		}
	})
	t.Run("gif with a partial frame", func(t *testing.T) {
		i, err := process(t, icontest.GIF(t, 64, 64, image.Rect(16, 16, 32, 32)))
		if err != nil {
			t.Fatal(err)
		}
		if img := decoded(t, i); i.Width != 64 || !near(img.NRGBAAt(20, 20), red) || img.NRGBAAt(2, 2).A != 0 {
			t.Errorf("%d × %d with %v inside and %v outside the frame", i.Width, i.Height, img.NRGBAAt(20, 20), img.NRGBAAt(2, 2))
		}
	})
	t.Run("transparency", func(t *testing.T) {
		i, err := process(t, icontest.PNG(t, icontest.Solid(1024, 1024, color.NRGBA{R: 200, A: 100})))
		if err != nil {
			t.Fatal(err)
		}
		if got := decoded(t, i).NRGBAAt(256, 256); !near(got, color.NRGBA{R: 200, A: 100}) {
			t.Errorf("pixel %v", got)
		}
	})
}

// The stored bytes are the panel's own: neither metadata nor appended data
// of the upload survives.
//
// Task: TASK-0571
func TestNothingOfTheUploadSurvives(t *testing.T) {
	const marker = "<script>alert(1)</script>"
	in := icontest.PNG(t, icontest.Solid(32, 32, red))
	end := len(in) - len(icontest.Chunk("IEND", nil))
	in = append(append(append([]byte{}, in[:end]...), icontest.Chunk("tEXt", []byte("Comment\x00"+marker))...), icontest.Chunk("IEND", nil)...)
	in = append(in, marker...)
	i, err := process(t, in)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(i.PNG, []byte("script")) || bytes.Contains(i.PNG, []byte("tEXt")) {
		t.Error("the icon holds data of the upload")
	}
}

// S-07: everything that is no bounded picture is refused, the declared-size
// bombs before a pixel buffer exists.
//
// Task: TASK-0571
func TestAttackIconBounds(t *testing.T) {
	large := icontest.PNG(t, icontest.Noise(600, 600))
	if len(large) <= MaxSourceBytes {
		t.Fatalf("the fixture has only %d bytes", len(large))
	}
	for name, b := range map[string][]byte{
		"empty":             nil,
		"svg":               []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><script>alert(1)</script></svg>`),
		"svg with prolog":   []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"/>`),
		"html":              []byte("<!doctype html><title>x</title>"),
		"ico":               []byte("\x00\x00\x01\x00\x01\x00\x10\x10"),
		"bmp":               []byte("BM\x3a\x00\x00\x00\x00\x00\x00\x00"),
		"truncated png":     icontest.PNG(t, icontest.Solid(64, 64, red))[:60],
		"truncated jpeg":    icontest.JPEG(t, icontest.Noise(64, 64))[:900],
		"truncated gif":     icontest.GIF(t, 64, 64, image.Rect(0, 0, 64, 64))[:40],
		"truncated webp":    icontest.WebP(64, 64)[:27],
		"too narrow":        icontest.PNG(t, icontest.Solid(15, 64, red)),
		"too low":           icontest.PNG(t, icontest.Solid(64, 15, red)),
		"too wide":          icontest.PNG(t, icontest.Solid(4097, 16, red)),
		"too tall":          icontest.PNG(t, icontest.Solid(16, 4097, red)),
		"too many pixels":   icontest.Bomb(2049, 2048),
		"over 1 MiB":        large,
		"padded over 1 MiB": append(icontest.PNG(t, icontest.Solid(64, 64, red)), make([]byte, MaxSourceBytes)...),
	} {
		if _, err := process(t, b); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want icon_invalid", name, err)
		}
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for name, b := range map[string][]byte{"huge png": icontest.Bomb(100000, 100000), "overflowing png": icontest.Bomb(0xffffffff, 0xffffffff),
		"huge webp": icontest.WebP(16384, 16384), "huge gif": []byte("GIF89a\xff\xff\xff\xff\x00\x00\x00")} {
		if _, err := process(t, b); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want icon_invalid", name, err)
		}
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 8<<20 {
		t.Errorf("the bombs allocated %d bytes", n)
	}
}

// S-07: at most two pictures are decoded at a time. One that passes the
// deadline is refused, but keeps its slot until it ends.
//
// Task: TASK-0571
func TestAttackIconConcurrencyAndDeadline(t *testing.T) {
	in := icontest.PNG(t, icontest.Solid(32, 32, red))
	synctest.Test(t, func(t *testing.T) {
		p := NewProcessor(slog.New(slog.DiscardHandler))
		release, started := make(chan struct{}), 0
		p.decode = func(c codec, r io.Reader, cfg image.Config) (image.Image, error) {
			started++ // the slots and synctest.Wait order the accesses
			<-release
			return c.decode(r, cfg)
		}
		errs := make(chan error, 3)
		run := func(ctx context.Context) {
			_, err := p.Process(ctx, in)
			errs <- err
		}
		begin := time.Now()
		go run(t.Context())
		synctest.Wait()
		go run(t.Context())
		synctest.Wait()
		if a, b := <-errs, <-errs; !errors.Is(a, ErrInvalid) || !errors.Is(b, ErrInvalid) {
			t.Fatalf("over the deadline: %v, %v", a, b)
		}
		if d := time.Since(begin); d != DecodeDeadline {
			t.Errorf("refused after %v, want %v", d, DecodeDeadline)
		}
		ctx, cancel := context.WithCancel(t.Context())
		go run(ctx)
		synctest.Wait()
		if started != MaxConcurrentDecodes {
			t.Errorf("%d pictures are being decoded", started)
		}
		cancel()
		if err := <-errs; !errors.Is(err, context.Canceled) {
			t.Errorf("canceled while waiting: %v", err)
		}
		begin = time.Now()
		if _, err := p.Process(t.Context(), in); problem.CodeOf(err) != apierrors.RateLimited {
			t.Errorf("no free slot: %v", err)
		}
		if d := time.Since(begin); d != SlotWait {
			t.Errorf("waited %v for a slot, want %v", d, SlotWait)
		}
		close(release)
		synctest.Wait()
		if _, err := p.Process(t.Context(), in); err != nil {
			t.Errorf("after the slots are free again: %v", err)
		}
	})
}

// S-07: pictures that pass every limit but take minutes to decode end soon
// after the deadline, also when their caller is gone, and leave the slots to
// others.
//
// Task: TASK-0571
func TestAttackIconManyScans(t *testing.T) {
	t.Parallel()
	slow := icontest.ManyScans(MaxSourceBytes)
	p := NewProcessor(slog.New(slog.DiscardHandler))
	p.deadline = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	errs := make(chan error, MaxConcurrentDecodes)
	go func() { _, err := p.Process(t.Context(), slow); errs <- err }()
	go func() { _, err := p.Process(ctx, slow); errs <- err }()
	time.AfterFunc(50*time.Millisecond, cancel)
	for range MaxConcurrentDecodes {
		if err := <-errs; !errors.Is(err, ErrInvalid) && !errors.Is(err, context.Canceled) {
			t.Fatalf("many scans: %v", err)
		}
	}
	p.deadline = DecodeDeadline
	if _, err := p.Process(t.Context(), icontest.PNG(t, icontest.Solid(32, 32, red))); err != nil {
		t.Errorf("a picture after them: %v", err)
	}
	for range MaxConcurrentDecodes { // both decodes have ended
		select {
		case p.sem <- struct{}{}:
		case <-time.After(SlotWait):
			t.Fatal("a decode still holds its slot")
		}
	}
}

// S-07: a decoder that panics refuses its picture and nothing else. More
// panics than slots leave every slot free, and the log holds no picture data.
//
// Task: TASK-0571
func TestAttackIconDecoderPanic(t *testing.T) {
	in := icontest.PNG(t, icontest.Solid(32, 32, red))
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		p := NewProcessor(slog.New(slog.NewTextHandler(&logs, nil)))
		decode := p.decode
		p.decode = func(codec, io.Reader, image.Config) (image.Image, error) { panic("PICTURE-CANARY") }
		for range MaxConcurrentDecodes + 1 {
			if _, err := p.Process(t.Context(), in); !errors.Is(err, ErrInvalid) {
				t.Fatalf("%v, want icon_invalid", err)
			}
		}
		synctest.Wait()
		if len(p.sem) != 0 {
			t.Errorf("%d slots are still taken", len(p.sem))
		}
		if got := logs.String(); strings.Count(got, "icon decoder panicked") != MaxConcurrentDecodes+1 || strings.Contains(got, "CANARY") {
			t.Errorf("log: %s", got)
		}
		p.decode = decode
		if i, err := p.Process(t.Context(), in); err != nil || i.Width != 32 {
			t.Errorf("the next picture: %d wide, %v", i.Width, err)
		}
	})
}

// A picture whose address changes with it stays in the browser for the given
// time; everything else is as in Serve.
//
// Task: TASK-0548 AC-02
func TestServeVersioned(t *testing.T) {
	i, err := process(t, icontest.PNG(t, icontest.Solid(32, 32, red)))
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/avatar?v=1", nil)
	versioned, plain := httptest.NewRecorder(), httptest.NewRecorder()
	ServeVersioned(versioned, r, i, time.Hour)
	Serve(plain, r, i)
	if got := versioned.Header().Get("Cache-Control"); got != "private, max-age=3600" {
		t.Errorf("Cache-Control %q", got)
	}
	versioned.Header().Set("Cache-Control", plain.Header().Get("Cache-Control"))
	if !reflect.DeepEqual(versioned.Header(), plain.Header()) || !bytes.Equal(versioned.Body.Bytes(), plain.Body.Bytes()) {
		t.Errorf("%v, want %v", versioned.Header(), plain.Header())
	}
}

// Task: TASK-0571
func TestServe(t *testing.T) {
	i, err := process(t, icontest.PNG(t, icontest.Solid(32, 32, red)))
	if err != nil {
		t.Fatal(err)
	}
	get := func(etag string) *httptest.ResponseRecorder {
		r, w := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/icon?v=1", nil), httptest.NewRecorder()
		if etag != "" {
			r.Header.Set("If-None-Match", etag)
		}
		Serve(w, r, i)
		return w
	}
	first := get("")
	for name, want := range map[string]string{"Content-Type": "image/png", "X-Content-Type-Options": "nosniff",
		"Content-Security-Policy": "default-src 'none'", "Cache-Control": "private, no-cache"} {
		if got := first.Header().Get(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	etag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || !bytes.Equal(first.Body.Bytes(), i.PNG) || len(etag) != 66 {
		t.Errorf("%d with %d bytes and ETag %q", first.Code, first.Body.Len(), etag)
	}
	if again := get(etag); again.Code != http.StatusNotModified || again.Body.Len() != 0 || again.Header().Get("ETag") != etag {
		t.Errorf("with the ETag: %d with %d bytes", again.Code, again.Body.Len())
	}
	if other := get(`"other"`); other.Code != http.StatusOK {
		t.Errorf("with another ETag: %d", other.Code)
	}
}

// Task: TASK-0571
func TestReadURL(t *testing.T) {
	read := func(body string) error {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		_, err := ReadURL(r)
		return err
	}
	if err := read(`{"url":"https://example.com/a.png?x=1"}`); err != nil {
		t.Error(err)
	}
	for name, body := range map[string]string{
		"http": `{"url":"http://example.com/a.png"}`, "no text": `{"url":1}`, "missing": `{}`, "null": `{"url":null}`,
		"another member": `{"url":"https://example.com/","x":1}`, "space": `{"url":"https://example.com/a b"}`,
		"line break": `{"url":"https://example.com/\n"}`, "too short": `{"url":"https://"}`,
		"too long": `{"url":"https://` + strings.Repeat("a", MaxURLBytes) + `"}`, "data": `{"url":"data:image/png;base64,AAAA"}`,
	} {
		if err := read(body); problem.CodeOf(err) != apierrors.ValidationFailed {
			t.Errorf("%s: %v, want validation_failed", name, err)
		}
	}
}
