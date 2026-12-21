package profile

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"golang.org/x/image/font/gofont/gomono"
)

func TestConsoleFontFormats(t *testing.T) {
	woff2, err := os.ReadFile("../../../web/app/src/assets/fonts/overpass-mono-latin.woff2")
	if err != nil {
		t.Fatal(err)
	}
	largeDeclaration := bytes.Clone(woff2)
	binary.BigEndian.PutUint32(largeDeclaration[16:], maxDecodedFont+1)
	shortDeclaration := bytes.Clone(woff2)
	binary.BigEndian.PutUint32(shortDeclaration[16:], 64)
	for _, tt := range []struct {
		name string
		data []byte
		mime string
	}{
		{"ttf", gomono.TTF, "font/ttf"},
		{"woff2", woff2, "font/woff2"},
		{"ttf magic only", gomono.TTF[:4], ""},
		{"woff2 magic only", woff2[:4], ""},
		{"truncated woff2", woff2[:len(woff2)-10], ""},
		{"oversized upload", make([]byte, ConsoleFontLimit+1), ""},
		{"over hard decode limit", largeDeclaration, ""},
		{"over declared size", shortDeclaration, ""},
		{"svg", []byte(`<svg><font/></svg>`), ""},
		{"text", []byte("not a font"), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := ConsoleFontMIME(context.Background(), tt.data); got != tt.mime {
				t.Fatalf("MIME = %q, want %q", got, tt.mime)
			}
		})
	}
}

func TestConsoleFontDecodeDeadline(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Time{})
	defer cancel()
	if got := ConsoleFontMIME(ctx, gomono.TTF); got != "" {
		t.Fatalf("accepted a font with an expired context: %q", got)
	}
}

// Task: TASK-0546 AC-02
func TestWOFF2BrotliBombRejected(t *testing.T) {
	const declared = 64
	raw := make([]byte, 4096)
	var compressed bytes.Buffer
	writer := brotli.NewWriter(&compressed)
	if _, err := writer.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if compressed.Len() >= declared {
		t.Fatal("fixture must fit the declared limit before decompression")
	}
	ctx := context.Background()
	if !decodeWOFF2Block(ctx, compressed.Bytes(), make([]byte, len(raw)), int64(len(raw))) {
		t.Fatal("fixture must decode successfully with a sufficient limit")
	}
	if decodeWOFF2Block(ctx, compressed.Bytes(), make([]byte, declared), declared) {
		t.Fatal("accepted a Brotli stream that expands beyond the declared limit")
	}
	withTrailingByte := append(bytes.Clone(compressed.Bytes()), 0)
	if decodeWOFF2Block(ctx, withTrailingByte, make([]byte, len(raw)), int64(len(raw))) {
		t.Fatal("accepted a byte after the Brotli stream")
	}
}
