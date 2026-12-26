// Package icontest makes the pictures of the icon tests (TASK-0571).
package icontest

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"testing"
)

// Red is the color of the first frame of GIF.
var Red = color.NRGBA{R: 220, G: 20, B: 30, A: 255}

// Solid is w × h pixels of one color.
func Solid(w, h int, c color.Color) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	return img
}

// PNG encodes img.
func PNG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// JPEG encodes img.
func JPEG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// GIF is a GIF of two frames, red and then blue. The first covers only
// frame.
func GIF(t testing.TB, w, h int, frame image.Rectangle) []byte {
	t.Helper()
	p := color.Palette{Red, color.NRGBA{B: 255, A: 255}}
	first, second := image.NewPaletted(frame, p), image.NewPaletted(image.Rect(0, 0, w, h), p)
	for i := range second.Pix {
		second.Pix[i] = 1
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, &gif.GIF{Image: []*image.Paletted{first, second}, Delay: []int{0, 0}, Config: image.Config{ColorModel: p, Width: w, Height: h}}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// WebP is a lossless WebP of one color: every prefix code has a single
// symbol, so the pixels take no bits and only the header holds the size.
func WebP(w, h int) []byte {
	b := []byte("RIFF\x1a\x00\x00\x00WEBPVP8L\x0d\x00\x00\x00\x2f\x00\x00\x00\x10\x07\x10\x11\x11\x88\x88\xfe\x07\x00")
	binary.LittleEndian.PutUint32(b[21:], uint32(w-1)|uint32(h-1)<<14|1<<28) //nolint:gosec // 14 bits each
	return b
}

// Chunk is one PNG chunk with its checksum.
func Chunk(typ string, data []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(data))) //nolint:gosec // test data
	out = append(append(out, typ...), data...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[4:]))
}

// Bomb is a small PNG that declares w × h pixels.
func Bomb(w, h uint32) []byte {
	ihdr := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, w), h)
	out := append([]byte("\x89PNG\r\n\x1a\n"), Chunk("IHDR", append(ihdr, 8, 6, 0, 0, 0))...)
	out = append(out, Chunk("IDAT", []byte{0x78, 0x9c, 0x03, 0, 0, 0, 0, 1})...)
	return append(out, Chunk("IEND", nil)...)
}

// Noise has w × h random pixels, so its PNG is large.
func Noise(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	_, _ = rand.NewChaCha8([32]byte{}).Read(img.Pix) // the same picture every time
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	return img
}

// ManyScans returns a progressive 2048 × 2048 JPEG of at most size bytes
// that passes every limit on size and dimensions, but holds one scan over
// all 65536 blocks for every 18 bytes: decoding 1 MiB of it takes minutes.
func ManyScans(size int) []byte {
	b := []byte{0xff, 0xd8,
		0xff, 0xc2, 0, 11, 8, 2048 >> 8, 0, 2048 >> 8, 0, 1, 1, 0x11, 0, // SOF2, one component
		0xff, 0xc4, 0, 20, 0x10, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xe0} // DHT: "0" is EOB14
	// Four end-of-band runs of 16384 blocks (15 zero bits each), then padding.
	scan := []byte{0xff, 0xda, 0, 8, 1, 1, 0, 1, 5, 0, 0, 0, 0, 0, 0, 0, 0, 0x0f}
	for len(b)+len(scan)+2 <= size {
		b = append(b, scan...)
	}
	return append(b, 0xff, 0xd9)
}
