package activity

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

type fixture struct {
	Name           string          `json:"name"`
	Event          string          `json:"event"`
	Valid          bool            `json:"valid"`
	BudgetOnly     bool            `json:"budget_only"`
	CanonicalBytes int             `json:"canonical_bytes"`
	WireBytes      int             `json:"wire_bytes"`
	Properties     json.RawMessage `json:"properties"`
	NodeEvent      json.RawMessage `json:"node_event"`
}

// loadFixtures reads contracts/activity-fixtures.yaml (JSON, a YAML subset).
func loadFixtures(t *testing.T) map[string]fixture {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/activity-fixtures.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Fixtures []fixture `json:"fixtures"`
	}
	if err = json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	out := map[string]fixture{}
	for _, f := range c.Fixtures {
		out[f.Name] = f
	}
	for _, name := range []string{"twenty-ascii-paths", "properties-12288", "properties-12289", "worst-case-escaping-selected", "worst-case-escaping-untrimmed", "event-max-bounded", "nul-in-path"} {
		if _, ok := out[name]; !ok {
			t.Fatalf("fixture %s missing", name)
		}
	}
	return out
}

func wireEvent(t *testing.T, f fixture) *daemonv1.ActivityEvent {
	t.Helper()
	ev := new(daemonv1.ActivityEvent)
	if err := protojson.Unmarshal(f.NodeEvent, ev); err != nil {
		t.Fatal(f.Name, err)
	}
	return ev
}

// inputPaths are the candidate paths and the file count the fixture's
// node event was built from.
func inputPaths(t *testing.T, ev *daemonv1.ActivityEvent) ([]string, int64) {
	t.Helper()
	values, err := Values(ev)
	if err != nil {
		t.Fatal(err)
	}
	return values["paths"].([]string), values["file_count"].(int64)
}

func encode(t *testing.T, like *daemonv1.ActivityEvent, fileCount int64, paths []string) *daemonv1.ActivityEvent {
	t.Helper()
	ev, err := PathEvent(gen.Name(like.GetEvent()), Meta{ServerID: like.GetServerId(), UserID: like.GetUserId(), IP: like.GetIp(), OccurredAt: like.GetOccurredAt().AsTime()}, fileCount, paths)
	if err != nil {
		t.Fatal(err)
	}
	ev.Seq = like.GetSeq()
	return ev
}

func marshal(t *testing.T, ev *daemonv1.ActivityEvent) []byte {
	t.Helper()
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func canonicalProperties(t *testing.T, ev *daemonv1.ActivityEvent) []byte {
	t.Helper()
	values, err := Values(ev)
	if err != nil {
		t.Fatal(err)
	}
	b, err := gen.CanonicalJSON(values)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// AC-19 (daemon part): the daemon's encoding of the fixture events and its
// sample selection match contracts/activity-fixtures.yaml byte for byte.
// AC: SPEC-0008 AC-19
func TestFixturesEncodeByteForByte(t *testing.T) {
	fx := loadFixtures(t)
	for _, name := range []string{"twenty-ascii-paths", "properties-12288", "worst-case-escaping-selected"} {
		f := fx[name]
		want := wireEvent(t, f)
		paths, count := inputPaths(t, want)
		if name == "worst-case-escaping-selected" {
			// The selected vector is the selection of the untrimmed one.
			paths, count = inputPaths(t, wireEvent(t, fx["worst-case-escaping-untrimmed"]))
		}
		got := encode(t, want, count, paths)
		if !bytes.Equal(marshal(t, got), marshal(t, want)) {
			t.Errorf("%s: wire bytes differ from the fixture", name)
		}
		if proto.Size(got) != f.WireBytes {
			t.Errorf("%s: wire size %d, fixture %d", name, proto.Size(got), f.WireBytes)
		}
		props := canonicalProperties(t, got)
		if len(props) != f.CanonicalBytes {
			t.Errorf("%s: canonical properties %d bytes, fixture %d", name, len(props), f.CanonicalBytes)
		}
		var wantProps map[string]any
		if err := json.Unmarshal(f.Properties, &wantProps); err != nil {
			t.Fatal(err)
		}
		wantJSON, _ := gen.CanonicalJSON(wantProps)
		if !bytes.Equal(props, wantJSON) {
			t.Errorf("%s: canonical properties differ from the fixture", name)
		}
	}
}

// D53: 12 289 canonical bytes are trimmed by the daemon (the Recorder
// refuses them); the worst-case escaping is trimmed by encoded size.
func TestFixturesOverBudgetAreTrimmed(t *testing.T) {
	fx := loadFixtures(t)
	for _, name := range []string{"properties-12289", "worst-case-escaping-untrimmed"} {
		f := fx[name]
		if f.Valid {
			t.Fatalf("%s: expected an over-budget vector", name)
		}
		in := wireEvent(t, f)
		paths, count := inputPaths(t, in)
		got := encode(t, in, count, paths)
		props := canonicalProperties(t, got)
		if len(props) > gen.MaxPropertiesBytes || len(props) >= f.CanonicalBytes {
			t.Fatalf("%s: %d bytes not trimmed below %d", name, len(props), gen.MaxPropertiesBytes)
		}
		values, _ := Values(got)
		selected := values["paths"].([]string)
		if values["samples_truncated"] != true || values["file_count"].(int64) != count || len(selected) >= len(paths) {
			t.Fatalf("%s: trimmed samples not flagged: %v", name, values["samples_truncated"])
		}
		for i, p := range selected { // a prefix, in arrival order
			if p != paths[i] {
				t.Fatalf("%s: sample %d not in arrival order", name, i)
			}
		}
		// One more sample would exceed the budget (greedy by encoded size).
		trial := PathProperties{FileCount: count, Paths: append(append([]string{}, selected...), paths[len(selected)]), SamplesTruncated: len(selected)+1 < len(paths)}
		if canonicalSize(trial.values()) <= gen.MaxPropertiesBytes {
			t.Fatalf("%s: selection stopped early", name)
		}
	}
	if name := "properties-12289"; true {
		in := wireEvent(t, fx[name])
		paths, count := inputPaths(t, in)
		values, _ := Values(encode(t, in, count, paths))
		if len(values["paths"].([]string)) != 19 {
			t.Fatalf("%s: one sample over the bound is dropped, got %d", name, len(values["paths"].([]string)))
		}
	}
}

// D59: the daemon replaces U+0000 (and invalid UTF-8) with U+FFFD before
// encoding; the panel would refuse the raw vector.
func TestFixtureNULIsReplaced(t *testing.T) {
	f := loadFixtures(t)["nul-in-path"]
	in := wireEvent(t, f)
	paths, count := inputPaths(t, in)
	values, _ := Values(encode(t, in, count, paths))
	got := values["paths"].([]string)
	if len(got) != 1 || got[0] != "plugins/a�b.jar" {
		t.Fatalf("NUL not replaced: %q", got)
	}
	if err := gen.ValidateProperties(gen.ServerSftpWrite, map[string]any{"file_count": int64(1), "paths": got, "samples_truncated": false}); err != nil {
		t.Fatal(err)
	}
}

func TestSampleTruncatesAtRuneBoundaryAndCleans(t *testing.T) {
	long := strings.Repeat("a", 511) + "é" // 513 bytes, é straddles 512
	if s := Sample(long); len(s) != 511 || !utf8.ValidString(s) {
		t.Fatalf("not cut at a rune boundary: %d", len(s))
	}
	if s := Sample("a\xffb\x00c"); s != "a�b�c" {
		t.Fatalf("not cleaned: %q", s)
	}
	p := SelectSamples(25, make([]string, 25))
	if len(p.Paths) != MaxSamples || !p.SamplesTruncated || p.FileCount != 25 {
		t.Fatalf("more than %d samples: %+v", MaxSamples, p)
	}
	if p := SelectSamples(0, nil); p.Paths == nil || p.SamplesTruncated || p.FileCount != 0 {
		t.Fatalf("empty selection: %+v", p)
	}
	ev, err := PathEvent(gen.ServerSftpDelete, Meta{ServerID: testServer, UserID: testUser}, 3, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b := canonicalProperties(t, ev); string(b) != `{"file_count":3,"paths":[],"samples_truncated":true}` {
		t.Fatalf("empty list must encode as [] not null: %s", b)
	}
}
