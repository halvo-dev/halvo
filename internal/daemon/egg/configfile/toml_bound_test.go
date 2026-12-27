package configfile

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// filled repeats line, which gets a counter, up to size bytes.
func filled(size int, prefix, line, suffix string) string {
	var b strings.Builder
	b.WriteString(prefix)
	for i := 0; ; i++ {
		s := fmt.Sprintf(line, i)
		if b.Len()+len(s)+len(suffix) > size {
			break
		}
		b.WriteString(s)
	}
	b.WriteString(suffix)
	return b.String()
}

// S-07: a short key makes a table for each of its names, so the names count
// like the values and the lines do. A file within the size limit cannot make
// the scan build more than the largest tree.
// Task: TASK-0563 AC-01
func TestTOMLScanIsBounded(t *testing.T) {
	deep, half := strings.Repeat(".a", MaxDepth-1), strings.Repeat(".a", 39)
	for name, in := range map[string]string{
		"dotted keys":                filled(MaxFileBytes, "", "k%d"+deep+" = 1\n", ""),
		"dotted keys of 40 names":    filled(MaxFileBytes, "", "k%d"+half+" = 1\n", ""),
		"tables":                     filled(MaxFileBytes, "", "[k%d"+deep+"]\n", ""),
		"table arrays":               filled(MaxFileBytes, "", "[[k%d"+deep+"]]\n", ""),
		"the same table":             filled(MaxFileBytes, "", "[k"+deep+"] #%d\n", ""),
		"keys of an inline table":    filled(MaxFileBytes, "x = { y = 1", ", k%d"+deep+" = 1", " }\n"),
		"inline tables of an array":  filled(MaxFileBytes, "x = [", "{ k%d"+deep+" = 1 },", "]\n"),
		"quoted names":               filled(MaxFileBytes, "", "k%d"+strings.ReplaceAll(deep, "a", `"a"`)+" = 1\n", ""),
		"values of an array":         "x = [" + strings.Repeat("1,", MaxFileBytes/2-4) + "]\n",
		"empty arrays in an array":   "x = [" + strings.Repeat("[],", MaxFileBytes/3-4) + "]\n",
		"elements of a table array":  strings.Repeat("[[a]]\n", MaxFileBytes/6),
		"short keys of short tables": filled(MaxFileBytes, "", "[a]\nk%d=1\n", ""),
	} {
		t.Run(name, func(t *testing.T) {
			if len(in) > MaxFileBytes || len(in) < MaxFileBytes-1024 {
				t.Fatalf("the input has %d bytes", len(in))
			}
			var err error
			n := allocated(func() { _, err = Apply(context.Background(), TOML, []byte(in), set1("x.y", "2")) })
			if !errors.Is(err, ErrPatch) {
				t.Fatalf("err = %v", err)
			}
			t.Logf("allocated %d MiB: %v", n>>20, err)
			if limit := uint64(12 * MaxFileBytes); n > limit {
				t.Errorf("allocated %d MiB, limit %d MiB", n>>20, limit>>20)
			}
		})
	}
}

// Each limit is exact: the largest file reads, one more name or value does not.
// Task: TASK-0563 AC-01
func TestTOMLScanLimits(t *testing.T) {
	names := func(n int) string { return strings.Repeat("[a.b]\n", n/2) + strings.Repeat("[a]\n", n%2) }
	values := func(n int) string { return "x = [" + strings.Repeat("1,", n-1) + "]\n" }
	for name, c := range map[string]struct {
		in     func(int) string
		reason string
	}{
		"names":  {names, "too many toml keys"},
		"values": {values, "too many toml nodes"},
	} {
		doc, err := scanTOML(context.Background(), []byte(c.in(MaxNodes)))
		if err != nil {
			t.Errorf("%s at the limit: %v", name, err)
			continue
		}
		runtime.KeepAlive(doc)
		if _, err = scanTOML(context.Background(), []byte(c.in(MaxNodes+1))); err == nil || !strings.Contains(err.Error(), c.reason) {
			t.Errorf("%s over the limit: %v, want %q", name, err, c.reason)
		}
	}
}

// D46: go-toml/v2 decides whether the result holds every written value, with
// its type and at its path. The scanner agrees with it in every case known, so
// this test hands over results that are wrong.
// Task: TASK-0563 AC-01
func TestTOMLReparseConfirmsEveryWrite(t *testing.T) {
	const out = "s = \"1\"\ni = 1\nb = true\nf = 1.0\nl = [\"x\", \"y\"]\n[[t]]\nk = 1\n[[t]]\nk = 2\n"
	for _, c := range []struct {
		key, kind, value string
		want             bool
	}{
		{"s", "string", "1", true}, {"i", "integer", "1", true}, {"b", "boolean", "true", true}, {"l[1]", "string", "y", true}, {"t[1].k", "integer", "2", true},
		{"s", "string", "2", false}, {"i", "integer", "2", false}, {"b", "boolean", "false", false},
		{"s", "integer", "1", false}, {"i", "string", "1", false}, {"f", "integer", "1", false}, {"b", "string", "true", false},
		{"x", "string", "", false}, {"l[2]", "string", "", false}, {"t[0].k", "integer", "2", false}, {"t[2].k", "integer", "2", false},
		{"t.k", "integer", "2", false}, {"s.k", "string", "1", false}, {"s[0]", "string", "1", false}, {"t", "string", "", false},
	} {
		path, err := tomlSegments(c.key)
		if err != nil {
			t.Fatal(err)
		}
		writes := []tomlWrite{{key: "i", path: []segment{{text: "i"}}, kind: "integer", value: "1"}, {key: c.key, path: path, kind: c.kind, value: c.value}}
		err = reparseTOML(context.Background(), nil, []byte(out), writes)
		var ke *KeyError
		if (err == nil) != c.want || err != nil && (!errors.Is(err, ErrPatch) || !errors.As(err, &ke) || ke.Key != c.key) {
			t.Errorf("%s %s = %s: err %v, want confirmed %v", c.kind, c.key, c.value, err, c.want)
		}
	}
}
