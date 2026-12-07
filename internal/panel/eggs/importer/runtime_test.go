package importer_test

import (
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/defaults"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// SPEC-0004 AC-30: a halvo.egg/v1 source with runtime: jvm (the default
// eggs) imports without issues and round-trips unchanged.
// AC: SPEC-0004 AC-30
func TestNativeRuntimeRoundTrip(t *testing.T) {
	for _, name := range defaults.Names {
		src, err := defaults.Source(name)
		if err != nil {
			t.Fatal(err)
		}
		want, _ := defaults.Definition(name)
		res := run(t, src)
		if res.Format != importer.FormatHalvo || res.ErrorCount != 0 || len(res.Issues) != 0 {
			t.Fatalf("%s: issues:\n%s", name, dump(res))
		}
		got, _ := format.Canonical(def(t, res))
		canon, _ := format.Canonical(want)
		if string(got) != string(canon) || !def(t, res).JVM() {
			t.Fatalf("%s changed on import", name)
		}
	}
}

// SPEC-0004 D26: a java … -jar startup of an imported egg keeps running
// unchanged and gets the info issue runtime_suggested; another program does
// not.
func TestRuntimeSuggested(t *testing.T) {
	for startup, want := range map[string]bool{
		"java -Xms128M -Xmx{{SERVER_MEMORY}}M -jar {{SERVER_JARFILE}}": true,
		"/usr/bin/java -jar server.jar nogui":                          true,
		"java -version":                                                false,
		"./bedrock_server":                                             false,
	} {
		res := run(t, source(t, func(m map[string]any) { m["startup"] = startup }))
		found := false
		for _, is := range res.Issues {
			if is.Code == importer.CodeRuntimeSuggested {
				found = true
				if is.Severity != importer.SeverityInfo || is.TargetPointer == nil || *is.TargetPointer != "/startup/0/argv" {
					t.Fatalf("%s: %+v", startup, is)
				}
			}
		}
		if found != want {
			t.Fatalf("%s: runtime_suggested %v, want %v\n%s", startup, found, want, dump(res))
		}
		if d := def(t, res); d.Runtime != nil {
			t.Fatalf("%s: importer set runtime", startup)
		}
	}
}
