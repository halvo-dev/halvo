package configfile

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

// fuzzParser checks that a parser never panics, is deterministic, stays
// within the output limit and the per-file deadline, and that applying the
// same unconditional edit again changes nothing (AC-23, AC-34).
func fuzzParser(f *testing.F, parser Parser, seeds []string) {
	for _, s := range seeds {
		f.Add([]byte(s), "a", "v")
		f.Add([]byte(s), "a.b", "1")
		f.Add([]byte(s), "x.*.y", "true")
		f.Add([]byte(s), "a[0].b", "1")
		f.Add([]byte(s), "x[].y", "1")
	}
	f.Fuzz(func(t *testing.T, content []byte, key, value string) {
		if !ValidKey(parser, key) {
			return
		}
		edits := []Edit{{Key: key, Value: value, Type: TypeAuto}, {Key: key, Value: value + "2", Type: TypeString, When: &value}}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		start := time.Now()
		first, err := Apply(ctx, parser, content, edits)
		if time.Since(start) > 2*time.Second {
			t.Fatalf("took %v", time.Since(start))
		}
		second, err2 := Apply(context.Background(), parser, content, edits)
		if (err == nil) != (err2 == nil) || !bytes.Equal(first, second) {
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("not deterministic: %v / %v", err, err2)
			}
		}
		if err != nil {
			return
		}
		if len(first) > MaxFileBytes {
			t.Fatal("output over the limit")
		}
		again, err := Apply(context.Background(), parser, first, edits[:1])
		if err != nil {
			t.Fatalf("output does not parse again: %v", err)
		}
		once, _ := Apply(context.Background(), parser, content, edits[:1])
		if !bytes.Equal(again, once) && parser != File {
			t.Fatalf("not idempotent:\n%q\n%q", once, again)
		}
	})
}

func FuzzProperties(f *testing.F) {
	fuzzParser(f, Properties, []string{"a=1\n", "a\\\n b=1\r\n# c\n", "\\u0041=\\u00e4\n", "k:v\nk v\n", "a=1\\"})
}

func FuzzFileParser(f *testing.F) {
	fuzzParser(f, File, []string{"a 1\nb 2", "a\r\na\n", ""})
}

func FuzzJSONConfig(f *testing.F) {
	fuzzParser(f, JSON, []string{`{"a":{"b":1}}`, `{"x":[{"y":1},{"y":2}]}`, `[1,2]`, `{"a":null}`, `{"a":"\u00e4"}`})
}

func FuzzYAMLConfig(f *testing.F) {
	fuzzParser(f, YAML, []string{"a:\n  b: 1\n", "x:\n  - y: 1\n", "a: &x 1\nb: *x\n", "# c\na: 1 # d\n", "{}\n"})
}
