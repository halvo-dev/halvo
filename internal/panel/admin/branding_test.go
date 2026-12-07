package admin

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		img.Set(x, 0, color.RGBA{R: uint8(x), A: 255})
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// chunk is one PNG chunk with its CRC.
func chunk(typ string, data []byte) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, uint32(len(data))) //nolint:gosec // test data
	b.WriteString(typ)
	b.Write(data)
	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte(typ))
	_, _ = crc.Write(data)
	_ = binary.Write(&b, binary.BigEndian, crc.Sum32())
	return b.Bytes()
}

// bombPNG is a small PNG whose IHDR declares w × h pixels.
func bombPNG(w, h uint32, extra ...[]byte) []byte {
	return pngWith(w, h, []byte{0x78, 0x9c, 0x03, 0x00, 0x00, 0x00, 0x00, 0x01}, extra...)
}

// rawRGBA is the zlib stream of n zero bytes (the filtered scanlines of
// an RGBA image of that size, or far more for a stream bomb).
func rawRGBA(t *testing.T, n int) []byte {
	t.Helper()
	var b bytes.Buffer
	z, err := zlib.NewWriterLevel(&b, zlib.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	zeros := make([]byte, 1<<20)
	for n > 0 {
		k := min(n, len(zeros))
		if _, err := z.Write(zeros[:k]); err != nil {
			t.Fatal(err)
		}
		n -= k
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// pngWith is an 8-bit RGBA PNG of w × h pixels with the given IDAT data and
// the extra chunks between IHDR and IDAT.
func pngWith(w, h uint32, idat []byte, extra ...[]byte) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 6 // 8-bit RGBA
	out := append([]byte{}, pngMagic...)
	out = append(out, chunk("IHDR", ihdr)...)
	for _, e := range extra {
		out = append(out, e...)
	}
	out = append(out, chunk("IDAT", idat)...)
	return append(out, chunk("IEND", nil)...)
}

// SPEC-0010 AC-03, AC-16, D17, D32 (S-07): a PNG with appended script data
// is re-encoded (the payload is gone), SVG and unknown formats, oversize
// uploads, oversized declared dimensions and a WebP favicon are refused;
// a decompression bomb and a deep-chunk PNG are refused before decode
// under a 64 MiB memory budget.
// AC: SPEC-0010 AC-03
// AC: SPEC-0010 AC-16
func TestAttackBrandingDecoderBounds(t *testing.T) {
	ctx := context.Background()
	d := NewDecoder()
	payload := []byte("<script>alert(1)</script>")
	withPayload := append(pngOf(t, 32, 16), payload...)
	enc, err := d.Process(ctx, AssetLogo, withPayload)
	if err != nil {
		t.Fatalf("logo with payload: %v", err)
	}
	if bytes.Contains(enc.PNG, payload) || enc.Width != 32 || enc.Height != 16 {
		t.Fatalf("re-encoding kept the payload or lost the size: %dx%d", enc.Width, enc.Height)
	}
	if _, err := png.Decode(bytes.NewReader(enc.PNG)); err != nil {
		t.Fatalf("re-encoded logo is no PNG: %v", err)
	}
	// A lossless 1 × 1 WebP logo is decoded and stored as PNG.
	webpLogo, _ := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	if enc, err := d.Process(ctx, AssetLogo, webpLogo); err != nil || !bytes.HasPrefix(enc.PNG, pngMagic) || enc.Width != 1 {
		t.Fatalf("webp logo: %v", err)
	}
	if _, err := d.Process(ctx, AssetFavicon, pngOf(t, 256, 256)); err != nil {
		t.Fatalf("favicon at its bound: %v", err)
	}
	refused := map[string]struct {
		a Asset
		b []byte
	}{
		"svg":              {AssetLogo, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)},
		"empty":            {AssetLogo, nil},
		"gif":              {AssetLogo, []byte("GIF89a\x01\x00\x01\x00")},
		"webp favicon":     {AssetFavicon, []byte("RIFF\x10\x00\x00\x00WEBPVP8L\x00\x00\x00\x00")},
		"broken webp logo": {AssetLogo, []byte("RIFF\x10\x00\x00\x00WEBPVP8L\x00\x00\x00\x00")},
		"logo oversize":    {AssetLogo, append(pngOf(t, 8, 8), make([]byte, LogoMaxBytes)...)},
		"favicon oversize": {AssetFavicon, append(pngOf(t, 8, 8), make([]byte, FaviconMaxBytes)...)},
		"logo too wide":    {AssetLogo, pngOf(t, 1025, 1)},
		"favicon too tall": {AssetFavicon, pngOf(t, 1, 257)},
		"unknown asset":    {Asset("banner"), pngOf(t, 8, 8)},
		"truncated":        {AssetLogo, pngOf(t, 8, 8)[:40]},
	}
	for name, c := range refused {
		if _, err := d.Process(ctx, c.a, c.b); !errors.Is(err, ErrBrandingInvalid) {
			t.Errorf("%s: %v, want branding_invalid", name, err)
		}
	}

	// AC-16: the declared-size bombs are refused by DecodeConfig, before
	// any pixel buffer exists.
	bombs := map[string][]byte{
		"decompression bomb": bombPNG(100000, 100000),
		"overflowing size":   bombPNG(0xffffffff, 0xffffffff),
		"pixel product":      bombPNG(1024, 1025),
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for name, b := range bombs {
		if len(b) > LogoMaxBytes {
			t.Fatalf("%s: fixture too large (%d bytes)", name, len(b))
		}
		if _, err := d.Process(ctx, AssetLogo, b); !errors.Is(err, ErrBrandingInvalid) {
			t.Errorf("%s: %v, want branding_invalid", name, err)
		}
	}
	runtime.ReadMemStats(&after)
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 64<<20 {
		t.Fatalf("the bombs allocated %d bytes, over the 64 MiB budget", grew)
	}

	// AC-16 (review L3): inputs within the declared bounds that are
	// decoded. A deep-chunk PNG (16 × 16 with 4000 ancillary chunks before
	// a valid IDAT) is decoded and re-encoded without them; an IDAT zlib
	// stream bomb (1024 × 1024 declared, 256 MiB of zeros in under 512 KiB)
	// is decoded only up to its pixel data. Both stay within 64 MiB.
	deep := make([][]byte, 0, 4000)
	for range 4000 {
		deep = append(deep, chunk("tEXt", []byte("k\x00v")))
	}
	deepPNG := pngWith(16, 16, rawRGBA(t, 16*(1+16*4)), deep...)
	streamBomb := pngWith(1024, 1024, rawRGBA(t, 256<<20))
	for name, b := range map[string][]byte{"deep chunks": deepPNG, "IDAT stream bomb": streamBomb} {
		if len(b) > LogoMaxBytes {
			t.Fatalf("%s: fixture too large (%d bytes)", name, len(b))
		}
		runtime.GC()
		runtime.ReadMemStats(&before)
		enc, err := d.Process(ctx, AssetLogo, b)
		runtime.ReadMemStats(&after)
		if grew := after.TotalAlloc - before.TotalAlloc; grew > 64<<20 {
			t.Errorf("%s allocated %d bytes, over the 64 MiB budget", name, grew)
		}
		switch name {
		case "deep chunks":
			if err != nil || enc.Width != 16 || bytes.Contains(enc.PNG, []byte("tEXt")) {
				t.Errorf("deep chunks: %v (%d bytes): want a decoded 16 × 16 PNG without the chunks", err, len(enc.PNG))
			}
		default:
			if err != nil && !errors.Is(err, ErrBrandingInvalid) {
				t.Errorf("%s: %v, want a decode or branding_invalid", name, err)
			}
		}
	}
}

// SPEC-0010 AC-16, D32, D50: at most two decodes run at once; a decode
// past the 2 s deadline answers branding_invalid while its goroutine keeps
// the slot until it ends.
// AC: SPEC-0010 AC-16
func TestAttackBrandingDecoderConcurrencyAndDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		d := NewDecoder()
		release := make(chan struct{})
		var running, peak atomic.Int32
		d.decode = func(f format, b []byte) (image.Image, error) {
			n := running.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			<-release
			running.Add(-1)
			return decodeImage(f, b)
		}
		img := pngOf(t, 4, 4)
		var wg sync.WaitGroup
		errs := make([]error, 3)
		start := time.Now()
		for i := range 3 {
			wg.Go(func() { _, errs[i] = d.Process(ctx, AssetLogo, img) })
		}
		synctest.Wait()
		if running.Load() != 2 {
			t.Fatalf("%d decodes running, want 2 (the third waits for a slot)", running.Load())
		}
		// The two running decodes pass their deadline; the slots stay
		// taken until they end, so the third still waits.
		synctest.Sleep(DecodeDeadline + time.Millisecond)
		if running.Load() != 2 || len(d.sem) != 2 {
			t.Fatalf("after the deadline: %d running, %d slots taken; want 2 and 2", running.Load(), len(d.sem))
		}
		close(release)
		wg.Wait()
		// Process returns once its result is in done; the decode goroutine
		// frees its slot in a deferred receive after that send. Wait until
		// every goroutine of the bubble has exited before counting slots.
		synctest.Wait()
		var invalid, ok int
		for _, err := range errs {
			switch {
			case errors.Is(err, ErrBrandingInvalid):
				invalid++
			case err == nil:
				ok++
			default:
				t.Fatalf("unexpected error %v", err)
			}
		}
		if invalid != 2 || ok != 1 || peak.Load() != 2 {
			t.Fatalf("%d deadline refusals, %d successes, peak %d; want 2, 1, 2", invalid, ok, peak.Load())
		}
		if time.Since(start) < DecodeDeadline {
			t.Fatal("the deadline did not pass")
		}
		if len(d.sem) != 0 {
			t.Fatalf("%d slots still taken after every decode ended", len(d.sem))
		}
	})
}
