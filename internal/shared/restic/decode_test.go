package restic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

// AC: SPEC-0006 AC-42
func TestDecoderBoundaries(t *testing.T) {
	t.Run("line", func(t *testing.T) {
		for _, n := range []int{MaxLineBytes, MaxLineBytes + 1} {
			text := `{"x":"` + strings.Repeat("a", n-8) + `"}`
			var out interface{}
			e := NewNDJSONDecoder(strings.NewReader(text+"\n"), NDJSONLimits{}).Decode(&out)
			if (e != nil) != (n > MaxLineBytes) {
				t.Fatalf("size %d: %v", n, e)
			}
		}
	})
	t.Run("million lines", func(t *testing.T) {
		d := NewNDJSONDecoder(strings.NewReader(strings.Repeat("{}\n", MaxLines+1)), NDJSONLimits{})
		for i := 0; i < MaxLines; i++ {
			var out interface{}
			if e := d.Decode(&out); e != nil {
				t.Fatal(i, e)
			}
		}
		var out interface{}
		if !errors.Is(d.Decode(&out), ErrBounds) {
			t.Fatal("line count not bounded")
		}
	})
	t.Run("object", func(t *testing.T) {
		for _, n := range []int{MaxLineBytes, MaxLineBytes + 1} {
			text := `[{"x":"` + strings.Repeat("a", n-8) + `"}]`
			var out interface{}
			e := NewArrayDecoder(strings.NewReader(text), ArrayLimits{}).Decode(&out)
			if (e != nil) != (n > MaxLineBytes) {
				t.Fatalf("object size %d: %v", n, e)
			}
		}
	})
	t.Run("hundred thousand elements", func(t *testing.T) {
		for _, n := range []int{MaxElements, MaxElements + 1} {
			text := "[" + strings.TrimSuffix(strings.Repeat("{},", n), ",") + "]"
			_, e := decodeArray[map[string]interface{}](NewArrayDecoder(strings.NewReader(text), ArrayLimits{}))
			if (e != nil) != (n > MaxElements) {
				t.Fatal(n, e)
			}
		}
	})
	for _, tc := range []struct {
		name, text string
		lim        ArrayLimits
		fail       bool
	}{
		{"empty", "[]", ArrayLimits{}, false}, {"whitespace", "[ \n {} , {} ] \n", ArrayLimits{}, false},
		{"trailing comma", "[{},]", ArrayLimits{}, true}, {"missing comma", "[{}{}]", ArrayLimits{}, true}, {"trailing bytes", "[{}]x", ArrayLimits{}, true}, {"unterminated", "[{", ArrayLimits{}, true}, {"scalar", "[42]", ArrayLimits{}, true}, {"deep", "[{\"x\":" + strings.Repeat("[", 65) + "0" + strings.Repeat("]", 65) + "}]", ArrayLimits{}, true},
		{"total exact", "[{}]", ArrayLimits{TotalBytes: 4}, false}, {"total exceeded", "[{}]", ArrayLimits{TotalBytes: 3}, true}, {"count exceeded", "[{},{}]", ArrayLimits{Elements: 1}, true}, {"quoted delimiters", `[{"x":"\\\"}],[{"}]`, ArrayLimits{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, e := decodeArray[map[string]interface{}](NewArrayDecoder(strings.NewReader(tc.text), tc.lim))
			if (e != nil) != tc.fail {
				t.Fatal(e)
			}
		})
	}
	t.Run("NDJSON total", func(t *testing.T) {
		var v interface{}
		d := NewNDJSONDecoder(strings.NewReader("{}\n{}\n"), NDJSONLimits{TotalBytes: 3})
		if e := d.Decode(&v); e != nil {
			t.Fatal(e)
		}
		if !errors.Is(d.Decode(&v), ErrBounds) {
			t.Fatal("missing total limit")
		}
	})
	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var v interface{}
		if !errors.Is(NewNDJSONDecoder(strings.NewReader("{}"), NDJSONLimits{Context: ctx}).Decode(&v), context.Canceled) {
			t.Fatal("context ignored")
		}
	})
	t.Run("EOF", func(t *testing.T) {
		var v interface{}
		if !errors.Is(NewNDJSONDecoder(strings.NewReader(""), NDJSONLimits{}).Decode(&v), io.EOF) {
			t.Fatal("EOF ignored")
		}
	})
}

// AC: SPEC-0006 AC-42
func TestAttackDecoderHardCeilings(t *testing.T) {
	var v interface{}
	d := NewNDJSONDecoder(strings.NewReader(strings.Repeat("x", MaxLineBytes+1)), NDJSONLimits{LineBytes: MaxLineBytes * 2})
	if !errors.Is(d.Decode(&v), ErrBounds) {
		t.Fatal("caller raised hard ceiling")
	}
	_, e := decodeArray[map[string]interface{}](NewArrayDecoder(strings.NewReader(`[{"x":"`+strings.Repeat("x", MaxLineBytes)+`"}]`), ArrayLimits{ObjectBytes: MaxLineBytes * 2}))
	if !errors.Is(e, ErrBounds) {
		t.Fatal(e)
	}
}

// AC: SPEC-0006 AC-42
func TestSnapshotArrayThousandKnownAndUnknown(t *testing.T) {
	snapshots := make([]Snapshot, 2000)
	known := make(map[string]bool)
	for i := range snapshots {
		id := fmt.Sprintf("%064x", i+1)
		snapshots[i] = Snapshot{ID: id, Tree: fixtureTree}
		if i < 1000 {
			known[id] = true
		}
	}
	data, e := json.Marshal(snapshots)
	if e != nil {
		t.Fatal(e)
	}
	if len(data) <= MaxLineBytes {
		t.Fatal("fixture must exceed NDJSON's line ceiling")
	}
	decoded, e := decodeArray[Snapshot](NewArrayDecoder(strings.NewReader(string(data)), ArrayLimits{}))
	if e != nil {
		t.Fatal(e)
	}
	unknown := 0
	for _, s := range decoded {
		if !known[s.ID] {
			unknown++
		}
	}
	if len(decoded) != 2000 || unknown != 1000 {
		t.Fatal(len(decoded), unknown)
	}
}

// AC: SPEC-0006 AC-07
func FuzzResticJSON(f *testing.F) {
	for _, s := range []string{"[]", "[{}]", "{}\n", `[{"x":"\\\""}]`, "[{},]", "{\"nodes\":[]}", "{\"no\ndes\":[]}", `{"nodes":[{"name":"file","type":"file","content":[]}]}`, strings.Repeat("a", 64) + "\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 1<<20 {
			return
		}
		var v json.RawMessage
		const bytes = 4096
		const object = 128
		nd := NewNDJSONDecoder(strings.NewReader(s), NDJSONLimits{LineBytes: object, Lines: 100, TotalBytes: bytes})
		for i := 0; i <= 100; i++ {
			if nd.Decode(&v) != nil {
				break
			}
			if len(v) > object || !json.Valid(v) || nd.r.left < 0 || nd.count > 100 || int64(bytes)-nd.r.left > bytes {
				t.Fatal("NDJSON acceptance violated bounds")
			}
		}
		ar := NewArrayDecoder(strings.NewReader(s), ArrayLimits{ObjectBytes: object, Elements: 100, TotalBytes: bytes})
		for i := 0; i <= 100; i++ {
			if ar.Decode(&v) != nil {
				break
			}
			if ar.frameBytes > object || len(v) > object || !json.Valid(v) || ar.r.left < 0 || ar.count > 100 || int64(bytes)-ar.r.left > bytes {
				t.Fatal("array acceptance violated bounds")
			}
		}
		digest, e := decodeTreeNodes(context.Background(), strings.NewReader(s), false, func(n Node) error {
			b, e := json.Marshal(n)
			if e != nil || !json.Valid(b) {
				t.Fatal("invalid accepted tree node")
			}
			return nil
		})
		if e == nil {
			hash := sha256.Sum256([]byte(s))
			if !json.Valid([]byte(s)) || digest != hex.EncodeToString(hash[:]) {
				t.Fatal("invalid accepted tree framing/hash")
			}
		}
		count := 0
		e = parseSnapshotIDs(context.Background(), strings.NewReader(s), 0, func(id string) error {
			count++
			if len(id) != 64 || !validID(id) || count > MaxLines {
				t.Fatal("invalid accepted snapshot ID")
			}
			return nil
		})
		if e == nil {
			lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
			if s == "" {
				lines = nil
			}
			if count != len(lines) {
				t.Fatal("snapshot enumeration lost IDs")
			}
		}
	})
}
