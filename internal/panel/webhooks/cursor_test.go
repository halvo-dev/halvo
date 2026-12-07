package webhooks

import (
	"strings"
	"testing"
	"time"
)

// GA-13: webhook list cursors use the shared strict, versioned keyset codec
// like every other keyset list; non-canonical or foreign cursors fail.
func TestCursorStrict(t *testing.T) {
	at := time.UnixMicro(1_790_000_000_123_456).UTC()
	c := encodeCursor(at, "whk_01")
	gotAt, gotID, ok := decodeCursor(*c)
	if !ok || !gotAt.Equal(at) || gotID != "whk_01" {
		t.Fatal("round trip", gotAt, gotID, ok)
	}
	if len(*c)%4 == 0 {
		t.Fatal("fixture needs a cursor whose last character has unused bits")
	}
	// Flip the unused low bits of the last character: same bytes under a
	// lenient decoder, a different (non-canonical) string.
	last := (*c)[len(*c)-1]
	alphabet := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	alt := alphabet[strings.IndexByte(alphabet, last)^1]
	for _, bad := range []string{
		(*c)[:len(*c)-1] + string(alt),
		"",
		strings.Repeat("A", 600),
		"AAAAAAAAAAAA", // nine raw bytes without the version
	} {
		if _, _, ok := decodeCursor(bad); ok {
			t.Fatalf("accepted %q", bad)
		}
	}
}
