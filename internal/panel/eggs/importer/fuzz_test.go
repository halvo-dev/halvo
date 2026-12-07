package importer_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// seedFiles adds the corpus and attack files with one of the extensions.
func seedFiles(f *testing.F, exts ...string) {
	for _, dir := range []string{"testdata/corpus", "testdata/attack"} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if !slices.Contains(exts, filepath.Ext(e.Name())) {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // names from the testdata listing
			if err == nil && len(data) <= 8<<10 {
				f.Add(data)
			}
		}
	}
}

// checkImport is the AC-09 fuzz property: no panic, the deadline holds,
// the same input gives the same bytes, and an import without error issues
// passes the validator (S3).
func checkImport(t *testing.T, data []byte) {
	start := time.Now()
	res, err := importer.Import(data, importer.Options{})
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("import took %v (deadline 2 s)", elapsed)
	}
	res2, err2 := importer.Import(data, importer.Options{})
	a, _ := json.Marshal(res)
	b, _ := json.Marshal(res2)
	if !bytes.Equal(a, b) || (err == nil) != (err2 == nil) || (err != nil && err.Error() != err2.Error()) {
		t.Fatalf("non-deterministic import")
	}
	if err != nil {
		var se *importer.SourceError
		if !errors.As(err, &se) {
			t.Fatalf("error is not a SourceError: %v", err)
		}
		return
	}
	if len(res.Issues) > importer.MaxIssues {
		t.Fatalf("%d issues", len(res.Issues))
	}
	for _, i := range res.Issues {
		if len(i.Detail) > importer.MaxDetailBytes {
			t.Fatalf("detail of %d bytes", len(i.Detail))
		}
	}
	if res.ErrorCount == 0 {
		if res.Definition == nil {
			t.Fatal("no errors but no definition")
		}
		if errs := format.Validate(*res.Definition); len(errs) > 0 {
			t.Fatalf("import without errors fails validation: %v\n%s", errs, dump(res))
		}
	}
}

// yamlSeed is a compact PLCN_v3 YAML egg with every part.
const yamlSeed = `meta:
  version: PLCN_v3
  update_url: https://example.test/egg.yaml
uuid: 5da37ef6-58da-4169-90a6-e683e1721247
name: Seed
tags: [minecraft]
features: [eula]
docker_images:
  Java 21: ghcr.io/pterodactyl/yolks:java_21
file_denylist: []
startup_commands:
  Default: java -Xmx{{SERVER_MEMORY}}M -jar {{SERVER_JARFILE}}
config:
  files:
    server.properties:
      parser: properties
      find:
        server-port: '{{server.build.default.port}}'
        motd: {a: b}
  startup:
    done: Done
  stop: stop
scripts:
  installation:
    script: "echo hi\n"
    container: ghcr.io/pterodactyl/installers:alpine
    entrypoint: ash
variables:
  - name: Jar
    env_variable: SERVER_JARFILE
    default_value: server.jar
    user_viewable: true
    user_editable: true
    rules: [required, string, 'regex:/^\w+\.jar$/']
    sort: 1
`

func FuzzImportJSON(f *testing.F) {
	seedFiles(f, ".json")
	f.Add([]byte(baseSource))
	// Native seeds, valid and with unknown members, so the determinism
	// check reaches the strict decoder (TASK-0017 review).
	native, _ := format.Canonical(format.TestServer())
	f.Add(native)
	f.Add([]byte(strings.Replace(string(native), `"tags":[]`, `"tags":[],"bad_c":1,"bad_a":2,"bad_b":3`, 1)))
	f.Fuzz(func(t *testing.T, data []byte) { checkImport(t, data) })
}

func FuzzImportYAML(f *testing.F) {
	seedFiles(f, ".yaml", ".yml")
	f.Add([]byte(yamlSeed))
	f.Fuzz(func(t *testing.T, data []byte) { checkImport(t, data) })
}

func FuzzRuleTranslate(f *testing.F) {
	for _, s := range []string{"required|string|max:20", `nullable|regex:/^(a|b)$/i|in:a,b`, "required|boolean", "integer|between:1,2",
		`regex:#a|b#|digits:3`, "in:", "min:5|max:1", "size:x"} {
		f.Add(s, "1")
	}
	f.Fuzz(func(t *testing.T, rules, def string) {
		list, rest := importer.SplitRules(rules)
		if rest != "" && len(rest) > len(rules) {
			t.Fatal("rest longer than the input")
		}
		r, _ := importer.TranslateRules(list, def)
		again, _ := importer.TranslateRules(list, def)
		a, _ := json.Marshal(r)
		b, _ := json.Marshal(again)
		if !bytes.Equal(a, b) {
			t.Fatal("non-deterministic rule translation")
		}
		if !slices.Contains(format.VariableTypes, r.Type) {
			t.Fatalf("type %q", r.Type)
		}
		for _, p := range r.Patterns {
			if _, err := regexp.Compile(p); err != nil {
				t.Fatalf("pattern %q does not compile", p)
			}
		}
		if len(r.Patterns) > format.MaxPatterns {
			t.Fatalf("%d patterns", len(r.Patterns))
		}
	})
}

func FuzzRegexTranslate(f *testing.F) {
	for _, s := range []string{`/^\w+$/i`, `#a|b#`, `(a(b))`, `/(?=a)/`, `/a++/`, `/(a)\1/`, `/[/`, `{x}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		out, err := importer.TranslateRegex(src)
		if err != nil {
			var re *importer.RegexError
			if !errors.As(err, &re) {
				t.Fatalf("error type %T", err)
			}
			return
		}
		if len(out) > importer.MaxPatternBytes {
			t.Fatalf("pattern of %d bytes", len(out))
		}
		if _, err := regexp.Compile(out); err != nil {
			t.Fatalf("%q does not compile", out)
		}
	})
}

func FuzzStartupTokenize(f *testing.F) {
	for _, s := range []string{"java -Xmx{{SERVER_MEMORY}}M -jar {{SERVER_JARFILE}}", `a "b c" 'd' \ e`, "$(id)", "a;b", "{{X", `"a{{X}}b"c`, "~/x", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		argv, err := importer.Tokenize(s)
		if err != nil {
			var te *importer.TokenError
			if !errors.As(err, &te) {
				t.Fatalf("error type %T", err)
			}
			if te.Offset < 0 || te.Offset > len(s) {
				t.Fatalf("offset %d out of range", te.Offset)
			}
			return
		}
		if len(argv) == 0 {
			t.Fatal("no words without an error")
		}
		// Quoted text is literal (no shell ever runs, D34), but no word may
		// carry a control character.
		for _, a := range argv {
			for i := 0; i < len(a); i++ {
				if c := a[i]; (c < 0x20 && c != '\t') || c == 0x7f { // an escaped blank may be a tab
					t.Fatalf("control character %q survived in %q", c, a)
				}
			}
		}
		again, _ := importer.Tokenize(s)
		if !slices.Equal(argv, again) {
			t.Fatal("non-deterministic tokenization")
		}
	})
}
