package page_test

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/page"
)

func raw(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func TestKeysetRoundTrip(t *testing.T) {
	for _, k := range []page.Keyset{
		{At: time.UnixMicro(1_790_000_000_123_456).UTC(), ID: "whd_01"},
		{At: time.UnixMicro(-5).UTC(), ID: "x:y"}, // the ID may contain the separator
		{At: time.Unix(0, 0).UTC(), ID: "ä"},
	} {
		got, ok := page.DecodeKeyset(*k.Encode())
		if !ok || !got.At.Equal(k.At) || got.ID != k.ID || got.At.Location() != time.UTC {
			t.Fatal(k, got, ok)
		}
	}
}

func TestKeysetRejects(t *testing.T) {
	for name, c := range map[string]string{
		"empty":          "",
		"too long":       raw("k1:1:" + strings.Repeat("a", page.MaxCursorBytes)),
		"padded":         raw("k1:1:a") + "==",
		"std alphabet":   base64.StdEncoding.EncodeToString([]byte("k1:1:a??>")),
		"no version":     raw("1:a"),
		"other version":  raw("k2:1:a"),
		"activity codec": raw("a1:1:1"),
		"empty id":       raw("k1:1:"),
		"control id":     raw("k1:1:a\nb"),
		"plus sign":      raw("k1:+1:a"),
		"leading zero":   raw("k1:01:a"),
		"overflow":       raw("k1:99999999999999999999:a"),
		"invalid utf8":   raw("k1:1:\xff"),
	} {
		if k, ok := page.DecodeKeyset(c); ok {
			t.Errorf("%s: accepted %q as %v", name, c, k)
		}
	}
}

func FuzzDecodeKeyset(f *testing.F) {
	f.Add(*page.Keyset{At: time.UnixMicro(1), ID: "a"}.Encode())
	f.Add("")
	f.Fuzz(func(t *testing.T, c string) {
		k, ok := page.DecodeKeyset(c)
		if !ok {
			return
		}
		// Every accepted cursor is canonical: re-encoding gives the input.
		if *k.Encode() != c {
			t.Fatalf("non-canonical %q", c)
		}
	})
}
