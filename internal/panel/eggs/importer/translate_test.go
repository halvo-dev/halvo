package importer_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

func TestBaseSourceIsClean(t *testing.T) {
	res := run(t, source(t, nil))
	if res.ErrorCount != 0 || res.WarningCount != 0 {
		t.Fatalf("base source has issues:\n%s", dump(res))
	}
	d := def(t, res)
	if errs := format.Validate(d); len(errs) > 0 {
		t.Fatalf("invalid: %v", errs)
	}
	if res.Format != importer.FormatPTDLv2 || res.Encoding != importer.EncodingJSON || len(res.SHA256) != 64 {
		t.Fatalf("result metadata: %+v", res)
	}
}

// AC-07: format detection per D7.
// AC: SPEC-0002 AC-07
func TestFormatDetection(t *testing.T) {
	native, err := format.Canonical(format.TestServer())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, src, format, encoding string
		reject                      bool
	}{
		{"PTDL_v1", `{"meta":{"version":"PTDL_v1"},"name":"x"}`, importer.FormatPTDLv1, "json", false},
		{"PTDL_v2", string(source(t, nil)), importer.FormatPTDLv2, "json", false},
		{"PLCN_v3 JSON", `{"meta":{"version":"PLCN_v3"},"name":"x"}`, importer.FormatPLCNv3, "json", false},
		{"PLCN_v3 YAML", "meta:\n  version: PLCN_v3\nname: x\n", importer.FormatPLCNv3, "yaml", false},
		{"PTDL_v2 YAML", "\n  # comment\nmeta: {version: PTDL_v2}\nname: x\n", importer.FormatPTDLv2, "yaml", false},
		{"halvo.egg/v1", string(native), importer.FormatHalvo, "json", false},
		{"halvo.egg/v1 as YAML", "format: halvo.egg/v1\nname: x\n", "", "", true},
		{"PLCN_v1 JSON", `{"meta":{"version":"PLCN_v1"},"name":"x"}`, "PLCN_v1", "json", false},
		{"PLCN_v1 YAML", "meta:\n  version: PLCN_v1\nname: x\n", "PLCN_v1", "yaml", false},
		{"PLCN_v2 JSON", `{"meta":{"version":"PLCN_v2"},"name":"x"}`, "PLCN_v2", "json", false},
		{"PLCN_v2 YAML", "meta:\n  version: PLCN_v2\nname: x\n", "PLCN_v2", "yaml", false},
		{"no marker", `{"name":"x"}`, "", "", true},
		{"other value", `{"meta":{"version":"PTDL_v3"}}`, "", "", true},
		{"unknown marker", `{"meta":{"version":"PLCN_v99"}}`, "", "", true},
		{"marker not a string", `{"meta":{"version":2}}`, "", "", true},
		{"not an object", `["meta"]`, "", "", true},
		{"YAML scalar", "just text", "", "", true},
		{"empty", "", "", "", true},
	}
	for _, c := range cases {
		res, err := importer.Import([]byte(c.src), importer.Options{})
		var se *importer.SourceError
		if c.reject {
			if !errors.As(err, &se) {
				t.Errorf("%s: %v, want egg_source_invalid", c.name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: rejected: %v", c.name, err)
			continue
		}
		if res.Format != c.format || res.Encoding != c.encoding {
			t.Errorf("%s: %s/%s", c.name, res.Format, res.Encoding)
		}
	}
	// Embedded JSON strings in config.* are decoded (files, startup, logs).
	d := def(t, run(t, source(t, nil)))
	if len(d.ConfigFiles) != 1 || d.ConfigFiles[0].Path != "server.properties" || d.Started.Substrings[0] != "Done" {
		t.Fatalf("embedded config strings not decoded: %+v %+v", d.ConfigFiles, d.Started)
	}
	rejectWith(t, []byte(`{"meta":{"version":"PTDL_v3"}}`),
		"The source has no supported format marker (PTDL_v1, PTDL_v2, PLCN_v1, PLCN_v2, PLCN_v3, halvo.egg/v1 or halvo.egg-export/v1).")
}

// AC: SPEC-0002 AC-08
func TestLegacyPelicanTranslation(t *testing.T) {
	cases := []struct {
		name string
		mut  func(map[string]any)
	}{
		{"without optional metadata", func(m map[string]any) { delete(m, "uuid"); delete(m, "tags") }},
		{"metadata", func(map[string]any) {}},
		{"invalid metadata", func(m map[string]any) { m["uuid"] = "invalid"; m["tags"] = []any{"Minecraft", "bad tag", "minecraft"} }},
		{"inheritance", func(m map[string]any) { m["config_from"] = 1 }},
		{"missing startup", func(m map[string]any) { delete(m, "startup") }},
		{"shell construct", func(m map[string]any) { m["startup"] = "java -jar x.jar; id" }},
		{"sparse denylist", func(m map[string]any) { m["file_denylist"] = map[string]any{"1": "secret.txt"} }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			makeSource := func(marker string) []byte {
				return source(t, func(m map[string]any) {
					obj(m, "meta")["version"] = marker
					m["uuid"] = "5DA37EF6-58DA-4169-90A6-E683E1721247"
					m["tags"] = []any{"Minecraft", "java"}
					variable(m, 0)["rules"] = []any{"required", "string", "max:64"}
					c.mut(m)
					if marker == importer.FormatPLCNv3 {
						if startup, ok := m["startup"]; ok {
							m["startup_commands"] = map[string]any{"Default": startup}
							delete(m, "startup")
						}
					}
				})
			}
			want := run(t, makeSource(importer.FormatPLCNv3))
			if c.name == "sparse denylist" && !slices.Equal(def(t, want).FileDenylist, []string{"secret.txt"}) {
				t.Fatalf("sparse denylist was lost: %s", dump(want))
			}
			for _, marker := range []string{"PLCN_v1", "PLCN_v2"} {
				t.Run(marker, func(t *testing.T) {
					got := run(t, makeSource(marker))
					if !reflect.DeepEqual(got.Definition, want.Definition) || deref(got.SourceUUID) != deref(want.SourceUUID) ||
						deref(got.UpdateURL) != deref(want.UpdateURL) || got.ErrorCount != want.ErrorCount || got.WarningCount != want.WarningCount {
						t.Fatalf("translation differs from PLCN_v3: got %+v, want %+v", got, want)
					}
					gotIssues, err := json.Marshal(got.Issues)
					if err != nil {
						t.Fatal(err)
					}
					wantIssues, err := json.Marshal(want.Issues)
					if err != nil {
						t.Fatal(err)
					}
					if string(gotIssues) != strings.ReplaceAll(string(wantIssues), "/startup_commands/Default", "/startup") {
						t.Errorf("issues differ: got %s, want %s", gotIssues, wantIssues)
					}
				})
			}
		})
	}
	// Sources without Pelican metadata also match the PTDL_v2 definition and issues.
	want := run(t, source(t, nil))
	for _, marker := range []string{"PLCN_v1", "PLCN_v2"} {
		got := run(t, source(t, func(m map[string]any) { obj(m, "meta")["version"] = marker }))
		if !reflect.DeepEqual(got.Definition, want.Definition) || !reflect.DeepEqual(got.Issues, want.Issues) {
			t.Errorf("%s differs from equivalent PTDL_v2", marker)
		}
	}
}

// AC-07: a halvo.egg/v1 source is decoded strictly, without translation.
// AC: SPEC-0002 AC-07
func TestNativeSource(t *testing.T) {
	native, _ := format.Canonical(format.TestServer())
	res := run(t, native)
	if res.ErrorCount != 0 || len(res.Issues) != 0 {
		t.Fatalf("native import has issues:\n%s", dump(res))
	}
	if got, _ := format.Canonical(def(t, res)); string(got) != string(native) {
		t.Fatal("native import changed the definition")
	}
	bad := strings.Replace(string(native), `"tags":[]`, `"tags":[],"privileged":true`, 1)
	res = run(t, []byte(bad))
	if res.Definition != nil {
		t.Fatal("a native source with an unknown member produced a definition")
	}
	expectIssue(t, res, "error", "field_invalid", "/privileged", "/privileged")
	invalid := strings.Replace(string(native), `"/halvo-test-server"`, `"/bin/sh","-c","x"`, 1)
	res = run(t, []byte(invalid))
	expectIssue(t, res, "error", "startup_shell_interpreter", "/startup/0/argv/0", "/startup/0/argv/0")
}

// AC-01: a native source reports defaults the same way as a translated one,
// and imports.
// Task: TASK-0565 AC-01
func TestNativeSourceDefaults(t *testing.T) {
	d := format.TestServer()
	d.Variables[0].Rules.Required, d.Variables[0].Default = true, ""
	native, err := format.Canonical(d)
	if err != nil {
		t.Fatal(err)
	}
	res := run(t, native)
	expectIssue(t, res, "warning", "default_invalid", "/variables/0/default", "/variables/0/default")
	if res.ErrorCount != 0 || res.WarningCount != 1 {
		t.Errorf("issues:\n%s", dump(res))
	}
	d.Variables[0].Default = "a\nb"
	if native, err = format.Canonical(d); err != nil {
		t.Fatal(err)
	}
	res = run(t, native)
	expectIssue(t, res, "error", "default_invalid", "/variables/0/default", "/variables/0/default")
	if res.ErrorCount != 1 {
		t.Errorf("one error expected:\n%s", dump(res))
	}
	// The default is not checked against more or longer patterns than an egg
	// may have (S-07): only the rules are reported.
	for name, patterns := range map[string][]string{
		"too many": slices.Repeat([]string{"^x$"}, format.MaxPatterns+1),
		"too long": {"^x{1}" + strings.Repeat("y", format.MaxPatternBytes) + "$"},
	} {
		d := format.TestServer()
		d.Variables[0].Rules = format.Rules{Type: "string", Patterns: patterns, Values: []string{}}
		d.Variables[0].Default = "not x"
		if native, err = json.Marshal(d); err != nil {
			t.Fatal(err)
		}
		res := run(t, native)
		if res.ErrorCount != 1 || res.WarningCount != 0 || !strings.HasPrefix(deref(res.Issues[0].TargetPointer), "/variables/0/rules/patterns") {
			t.Errorf("%s patterns: only an error on the rules expected:\n%s", name, dump(res))
		}
	}
}

// AC-08: every row of § Import translation.
// AC: SPEC-0002 AC-08
// Task: TASK-0565 AC-01
func TestTranslationRows(t *testing.T) {
	type check func(t *testing.T, res importer.Result, d format.Definition)
	issue := func(sev, code, src, tgt string) check {
		return func(t *testing.T, res importer.Result, _ format.Definition) {
			t.Helper()
			expectIssue(t, res, sev, code, src, tgt)
		}
	}
	all := func(cs ...check) check {
		return func(t *testing.T, res importer.Result, d format.Definition) {
			t.Helper()
			for _, c := range cs {
				c(t, res, d)
			}
		}
	}
	that := func(what string, ok func(d format.Definition) bool) check {
		return func(t *testing.T, res importer.Result, d format.Definition) {
			t.Helper()
			if !ok(d) {
				t.Errorf("%s does not hold; issues:\n%s", what, dump(res))
			}
		}
	}
	noIssue := func(code string) check {
		return func(t *testing.T, res importer.Result, _ format.Definition) {
			t.Helper()
			for _, i := range res.Issues {
				if i.Code == code {
					t.Errorf("unexpected %s issue: %s", code, i.Detail)
				}
			}
		}
	}
	detail := func(code, text string) check {
		return func(t *testing.T, res importer.Result, _ format.Definition) {
			t.Helper()
			if !slices.ContainsFunc(res.Issues, func(i importer.Issue) bool { return i.Code == code && strings.Contains(i.Detail, text) }) {
				t.Errorf("no %s issue says %q:\n%s", code, text, dump(res))
			}
		}
	}
	setStartup := func(s string) func(m map[string]any) { return func(m map[string]any) { m["startup"] = s } }
	setStop := func(s any) func(m map[string]any) { return func(m map[string]any) { obj(m, "config")["stop"] = s } }
	setFiles := func(s string) func(m map[string]any) { return func(m map[string]any) { obj(m, "config")["files"] = s } }
	setDone := func(done ...string) func(m map[string]any) {
		return func(m map[string]any) {
			b, _ := json.Marshal(map[string]any{"done": done})
			obj(m, "config")["startup"] = string(b)
		}
	}
	argv := func(d format.Definition) []string { return d.Startup[0].Argv }
	signal := func(name string) check {
		return that(name, func(d format.Definition) bool {
			return d.Stop.Kind == "signal" && deref(d.Stop.Signal) == name && d.Stop.Command == nil
		})
	}
	nativeStop := that("native", func(d format.Definition) bool { return d.Stop == format.Stop{Kind: "native"} })
	regexes := func(substrings []string, patterns ...string) check {
		return that("substrings and regexes", func(d format.Definition) bool {
			return slices.Equal(d.Started.Substrings, substrings) && slices.Equal(d.Started.Regexes, patterns)
		})
	}
	cases := []struct {
		name string
		mut  func(m map[string]any)
		want check
	}{
		{"update_url kept", func(m map[string]any) { obj(m, "meta")["update_url"] = "https://example.test/egg.json" },
			func(t *testing.T, res importer.Result, _ format.Definition) {
				if deref(res.UpdateURL) != "https://example.test/egg.json" {
					t.Errorf("update_url %q", deref(res.UpdateURL))
				}
			}},
		{"update_url http dropped", func(m map[string]any) { obj(m, "meta")["update_url"] = "http://example.test/egg.json" },
			issue("warning", "field_invalid", "/meta/update_url", "")},
		{"update_url too long dropped", func(m map[string]any) {
			obj(m, "meta")["update_url"] = "https://example.test/" + strings.Repeat("a", 2048)
		}, issue("warning", "field_invalid", "/meta/update_url", "")},
		{"name truncated", func(m map[string]any) { m["name"] = strings.Repeat("ä", 70) },
			all(issue("warning", "limit_exceeded", "/name", "/name"), that("64 characters", func(d format.Definition) bool { return d.Name == strings.Repeat("ä", 64) }))},
		{"name missing", func(m map[string]any) { delete(m, "name") }, issue("error", "field_missing", "/name", "/name")},
		{"author truncated at a UTF-8 boundary", func(m map[string]any) { m["author"] = "a" + strings.Repeat("é", 200) },
			all(issue("warning", "limit_exceeded", "/author", "/author"), that("≤ 254 bytes", func(d format.Definition) bool { return len(d.Author) == 253 }))},
		{"description truncated", func(m map[string]any) { m["description"] = strings.Repeat("d", 5000) },
			all(issue("warning", "limit_exceeded", "/description", "/description"), that("4096 bytes", func(d format.Definition) bool { return len(d.Description) == 4096 }))},
		{"features", func(m map[string]any) { m["features"] = []any{"eula", "hytale_oauth"} },
			all(noIssue("feature_unknown"), that("kept", func(d format.Definition) bool { return slices.Equal(d.Features, []string{"eula", "hytale_oauth"}) }))},
		{"features unknown", func(m map[string]any) { m["features"] = []any{"eula", "fly"} },
			all(issue("warning", "feature_unknown", "/features/1", ""), that("eula kept", func(d format.Definition) bool { return slices.Equal(d.Features, []string{"eula"}) }))},
		{"docker_images invalid", func(m map[string]any) { m["docker_images"] = map[string]any{"bad": "Not An Image"} },
			issue("error", "image_invalid", "/docker_images/bad", "/images/0/ref")},
		{"no images", func(m map[string]any) { delete(m, "docker_images") }, issue("error", "field_missing", "", "/images")},
		{"file_denylist drops", func(m map[string]any) {
			m["file_denylist"] = []any{"ok.txt", "", strings.Repeat("x", 256), "a\x01b", 5}
		},
			all(issue("warning", "field_invalid", "/file_denylist/1", ""), issue("warning", "field_invalid", "/file_denylist/2", ""),
				issue("warning", "field_invalid", "/file_denylist/3", ""), issue("warning", "field_invalid", "/file_denylist/4", ""),
				that("one entry kept", func(d format.Definition) bool { return slices.Equal(d.FileDenylist, []string{"ok.txt"}) }))},
		{"file_denylist over 128", func(m map[string]any) {
			var l []any
			for range 130 {
				l = append(l, "f")
			}
			m["file_denylist"] = l
		}, all(issue("warning", "limit_exceeded", "/file_denylist/128", "/file_denylist"), that("128 kept", func(d format.Definition) bool { return len(d.FileDenylist) == 128 }))},
		{"startup tokenized", setStartup(`java -Dname="a b" -jar 'x y.jar'`),
			that("argv", func(d format.Definition) bool {
				return slices.Equal(argv(d), []string{"java", "-Dname=a b", "-jar", "x y.jar"})
			})},
		{"startup shell construct", setStartup("java -jar x.jar; rm -rf /"),
			all(issue("warning", "startup_shell_construct", "/startup", "/startup/0/argv"), noIssue("runtime_suggested"),
				that("shell mode with the source line", func(d format.Definition) bool {
					return d.Shell() && slices.Equal(argv(d), []string{"java -jar x.jar; rm -rf /"})
				}))},
		{"startup shell interpreter", setStartup("bash -c 'java -jar x'"),
			all(issue("warning", "startup_shell_interpreter", "/startup", "/startup/0/argv/0"),
				that("shell mode with the source line", func(d format.Definition) bool {
					return d.Shell() && slices.Equal(argv(d), []string{"bash -c 'java -jar x'"})
				}))},
		{"startup empty", setStartup("   "), issue("error", "field_missing", "/startup", "/startup/0/argv")},
		{"SERVER_MEMORY forms", setStartup("java {{SERVER_MEMORY}} {{server.build.memory}} {{server.build.memory_limit}} {{env.SERVER_MEMORY}}"),
			all(issue("info", "placeholder_rewritten", "/startup", "/startup/0/argv/1"),
				that("server.heap_mib (SPEC-0004 D18)", func(d format.Definition) bool {
					return slices.Equal(argv(d)[1:], slices.Repeat([]string{"{{server.heap_mib}}"}, 4))
				}))},
		{"SERVER_PORT forms", setStartup("java {{SERVER_PORT}} {{server.build.default.port}} {{server.allocations.default.port}} {{server.build.env.SERVER_PORT}} {{env.SERVER_PORT}}"),
			that("server.container_port", func(d format.Definition) bool {
				return slices.Equal(argv(d)[1:], slices.Repeat([]string{"{{server.container_port}}"}, 5))
			})},
		{"panel variables in every form", setStartup("java {{server.environment.SERVER_PORT}} {{server.build.environment.SERVER_MEMORY}} {{server.environment.SERVER_IP}}"),
			all(noIssue("placeholder_unknown"), that("rewritten", func(d format.Definition) bool {
				return slices.Equal(argv(d)[1:], []string{"{{server.container_port}}", "{{server.heap_mib}}", "{{server.ip}}"})
			}))},
		{"SERVER_IP forms", setStartup("java {{SERVER_IP}} {{server.build.default.ip}} {{server.allocations.default.ip}} {{env.SERVER_IP}}"),
			that("server.ip", func(d format.Definition) bool {
				return slices.Equal(argv(d)[1:], slices.Repeat([]string{"{{server.ip}}"}, 4))
			})},
		{"cpu, disk, uuid", setStartup("java {{server.build.cpu}} {{server.build.disk}} {{server.uuid}}"),
			that("rewritten", func(d format.Definition) bool {
				return slices.Equal(argv(d)[1:], []string{"{{server.cpu_percent}}", "{{server.disk_mib}}", "{{server.id}}"})
			})},
		{"variable forms", setStartup("java {{SERVER_JARFILE}} {{env.SERVER_JARFILE}} {{server.build.env.SERVER_JARFILE}} {{server.build.environment.SERVER_JARFILE}} {{server.environment.SERVER_JARFILE}}"),
			that("var.SERVER_JARFILE", func(d format.Definition) bool {
				return slices.Equal(argv(d)[1:], slices.Repeat([]string{"{{var.SERVER_JARFILE}}"}, 5))
			})},
		{"docker interface", setStartup("java {{config.docker.interface}} {{config.docker.network.interface}}"),
			that("node.gateway_ipv4", func(d format.Definition) bool {
				return slices.Equal(argv(d)[1:], slices.Repeat([]string{"{{node.gateway_ipv4}}"}, 2))
			})},
		{"unknown placeholder", setStartup("java {{server.secret}}"), issue("error", "placeholder_unknown", "/startup", "/startup/0/argv/1")},
		{"undeclared variable placeholder", setStartup("java {{NOPE}}"), issue("error", "placeholder_unknown", "/startup", "/startup/0/argv/1")},
		{"undeclared variable in other forms", setStartup("java {{server.environment.NOPE}} {{server.environment.SERVER_KEY}}"),
			all(issue("error", "placeholder_unknown", "/startup", "/startup/0/argv/1"), issue("error", "placeholder_unknown", "/startup", "/startup/0/argv/2"))},
		{"stop ^C", setStop("^C"), that("SIGINT", func(d format.Definition) bool { return d.Stop.Kind == "signal" && *d.Stop.Signal == "SIGINT" })},
		{"stop ^SIGINT", setStop("^SIGINT"), that("SIGINT", func(d format.Definition) bool { return *d.Stop.Signal == "SIGINT" })},
		{"stop ^SIGTERM", setStop("^SIGTERM"), that("SIGTERM", func(d format.Definition) bool { return *d.Stop.Signal == "SIGTERM" })},
		{"stop ^SIGKILL", setStop("^SIGKILL"), all(signal("SIGKILL"), noIssue("stop_unsupported"))},
		{"stop ^SIGABRT", setStop("^SIGABRT"), all(signal("SIGABRT"), noIssue("stop_unsupported"))},
		{"stop in lower case", setStop("^sigterm"), all(signal("SIGTERM"), noIssue("stop_unsupported"))},
		{"stop ^c", setStop("^c"), all(signal("SIGINT"), noIssue("stop_unsupported"))},
		{"stop ^^C", setStop("^^C"), all(signal("SIGINT"), issue("warning", "stop_unsupported", "/config/stop", "/stop"))},
		{"stop ^X", setStop("^X"), all(signal("SIGKILL"), issue("warning", "stop_unsupported", "/config/stop", "/stop"))},
		{"stop ^", setStop("^"), all(signal("SIGKILL"), issue("warning", "stop_unsupported", "/config/stop", "/stop"))},
		{"stop empty", setStop(""), all(nativeStop, issue("warning", "stop_unsupported", "/config/stop", "/stop"))},
		{"stop missing", func(m map[string]any) { delete(obj(m, "config"), "stop") },
			all(nativeStop, issue("warning", "stop_unsupported", "/config/stop", "/stop"))},
		{"stop null", setStop(nil), all(nativeStop, detail("stop_unsupported", "has no stop command"))},
		{"stop not a string", setStop(5), all(nativeStop, issue("warning", "stop_unsupported", "/config/stop", "/stop"), detail("stop_unsupported", "is not a string"))},
		{"stop text", setStop("end"), that("command", func(d format.Definition) bool { return d.Stop.Kind == "command" && *d.Stop.Command == "end" })},
		{"stop text invalid", setStop("stop\nnow"), issue("error", "field_invalid", "/config/stop", "/stop/command")},
		{"done array", func(m map[string]any) { obj(m, "config")["startup"] = `{"done":["A","B"],"strip_ansi":true}` },
			that("substrings, strip_ansi", func(d format.Definition) bool {
				return slices.Equal(d.Started.Substrings, []string{"A", "B"}) && d.Started.StripAnsi
			})},
		{"done empty", func(m map[string]any) { obj(m, "config")["startup"] = `{"done":""}` },
			issue("error", "field_missing", "/config/startup/done", "/started")},
		{"done regex", setDone("Done", `regex:^Done \(\d+s\)`), all(regexes([]string{"Done"}, `^Done \(\d+s\)`), noIssue("field_invalid"))},
		{"done regex only", setDone("regex:ready$"), regexes(nil, "ready$")},
		{"done regex invalid", setDone("Done", "regex:a(?=b)", "regex:"),
			all(regexes([]string{"Done"}), issue("warning", "field_invalid", "/config/startup/done", "/started/regexes"))},
		{"done regex too long", setDone("Done", "regex:"+strings.Repeat("a", 1025), "regex:"+strings.Repeat("b", 1024)),
			all(regexes([]string{"Done"}, strings.Repeat("b", 1024)), issue("warning", "limit_exceeded", "/config/startup/done", "/started/regexes"))},
		{"done over 8 regexes", setDone(slices.Repeat([]string{"regex:a"}, 9)...),
			all(regexes(nil, slices.Repeat([]string{"a"}, 8)...), issue("warning", "limit_exceeded", "/config/startup/done", "/started/regexes"))},
		{"done over 8 of each kind", setDone(slices.Concat(slices.Repeat([]string{"regex:a"}, 11), slices.Repeat([]string{"A"}, 11), []string{"regex:b"})...),
			all(regexes(slices.Repeat([]string{"A"}, 8), slices.Repeat([]string{"a"}, 8)...),
				func(t *testing.T, res importer.Result, _ format.Definition) {
					var targets []string
					for _, i := range res.Issues {
						if i.Code == "limit_exceeded" {
							targets = append(targets, deref(i.TargetPointer))
						}
					}
					if !slices.Equal(targets, []string{"/started/regexes", "/started/substrings"}) {
						t.Errorf("limit warnings for %v, want one of each kind", targets)
					}
				})},
		{"done without a usable entry", setDone("regex:("), issue("error", "field_missing", "/config/startup/done", "/started")},
		{"userInteraction ignored", func(m map[string]any) { obj(m, "config")["startup"] = `{"done":"x","userInteraction":[]}` },
			issue("info", "field_ignored", "/config/startup/userInteraction", "")},
		{"logs ignored", func(m map[string]any) { obj(m, "config")["logs"] = `{"custom":true}` }, issue("info", "field_ignored", "/config/logs", "")},
		{"icon, image data URI, force_outgoing_ip, exported_at, _comment ignored", func(m map[string]any) {
			m["icon"], m["image"], m["force_outgoing_ip"], m["exported_at"], m["_comment"] = "x", "data:image/png;base64,AA", true, "2024", "c"
		}, all(issue("info", "field_ignored", "/icon", ""), issue("info", "field_ignored", "/image", ""),
			issue("info", "field_ignored", "/force_outgoing_ip", ""), issue("info", "field_ignored", "/exported_at", ""), issue("info", "field_ignored", "/_comment", ""))},
		{"privileged ignored", func(m map[string]any) {
			obj(m, "scripts", "installation")["privileged"] = true
			m["script_is_privileged"] = true
		}, all(issue("info", "field_ignored", "/scripts/installation/privileged", ""), issue("info", "field_ignored", "/script_is_privileged", ""))},
		{"field_type ignored", func(m map[string]any) { variable(m, 0)["field_type"] = "text" }, issue("info", "field_ignored", "/variables/0/field_type", "")},
		{"config_from with own values", func(m map[string]any) { m["config_from"] = 3 }, issue("warning", "inheritance_dropped", "/config_from", "")},
		{"config_from without own values", func(m map[string]any) { m["config_from"] = 3; delete(obj(m, "config"), "stop") },
			issue("error", "inheritance_unresolved", "/config_from", "")},
		{"config.extends with own values", func(m map[string]any) { obj(m, "config")["extends"] = "x" }, issue("warning", "inheritance_dropped", "/config/extends", "")},
		{"config.extends without startup detection", func(m map[string]any) {
			obj(m, "config")["extends"] = "x"
			obj(m, "config")["startup"] = "{}"
		}, issue("error", "inheritance_unresolved", "/config/extends", "")},
		{"copy_script_from with own script", func(m map[string]any) { m["copy_script_from"] = 1 }, issue("warning", "inheritance_dropped", "/copy_script_from", "")},
		{"copy_script_from without own script", func(m map[string]any) {
			m["copy_script_from"] = 1
			obj(m, "scripts", "installation")["script"] = ""
		}, issue("error", "inheritance_unresolved", "/copy_script_from", "/install")},
		{"parsers", setFiles(`{"a.properties":{"parser":"properties","find":{"k":"v"}},"b.txt":{"parser":"file","find":{"p":"v"}},
			"c.json":{"parser":"json","find":{"a.b":"v"}},"d.yml":{"parser":"yaml","find":{"a":"v"}},"e.yml":{"parser":"yml","find":{"a":"v"}}}`),
			that("five files, create", func(d format.Definition) bool {
				var parsers []string
				for _, f := range d.ConfigFiles {
					if !f.Create {
						return false
					}
					parsers = append(parsers, f.Parser)
				}
				return slices.Equal(parsers, []string{"properties", "file", "json", "yaml", "yaml"})
			})},
		// SPEC-0014 D35 (TASK-0136): ini, xml and toml are mapped; an
		// unknown parser is still dropped with parser_unsupported.
		{"ini, xml, toml and an unsupported parser", setFiles(`{"a.ini":{"parser":"ini","find":{"k":"v"}},"b.xml":{"parser":"xml","find":{"server.port":"v"}},"c.toml":{"parser":"toml","find":{"k":"v"}},"d":{"parser":"weird","find":{"k":"v"}}}`),
			all(issue("warning", "parser_unsupported", "/config/files/d/parser", ""),
				that("mapped", func(d format.Definition) bool {
					var parsers []string
					for _, f := range d.ConfigFiles {
						parsers = append(parsers, f.Parser)
					}
					return slices.Equal(parsers, []string{"ini", "xml", "toml"})
				}))},
		{"invalid paths", setFiles(`{"{{NOT_DECLARED}}.yml":{"parser":"yaml","find":{"a":"v"}},"${HOME}/x":{"parser":"file","find":{"a":"v"}},"../x":{"parser":"file","find":{"a":"v"}},"/etc/x":{"parser":"file","find":{"a":"v"}},"a\\b":{"parser":"file","find":{"a":"v"}}}`),
			all(issue("warning", "path_invalid", "/config/files/{{NOT_DECLARED}}.yml", ""), issue("warning", "path_invalid", "/config/files/${HOME}~1x", ""),
				issue("warning", "path_invalid", "/config/files/..~1x", ""), issue("warning", "path_invalid", "/config/files/~1etc~1x", ""),
				that("all dropped", func(d format.Definition) bool { return len(d.ConfigFiles) == 0 }))},
		{"create_file", setFiles(`{"a":{"parser":"file","find":{"k":"v"},"create_file":false},"b":{"parser":"file","find":{"k":"v"},"create_file":true},
			"c":{"parser":"file","find":{"k":"v"},"create_file":"false"},"d":{"parser":"file","find":{"k":"v"}}}`),
			that("only false keeps the file from being created", func(d format.Definition) bool {
				return len(d.ConfigFiles) == 4 && !d.ConfigFiles[0].Create && d.ConfigFiles[1].Create && d.ConfigFiles[2].Create && d.ConfigFiles[3].Create
			})},
		{"find value types", setFiles(`{"a.json":{"parser":"json","find":{"s":"text","i":25565,"f":1.5,"b":true}}}`),
			that("auto, integer, auto, boolean", func(d format.Definition) bool {
				e := d.ConfigFiles[0].Edits
				return len(e) == 4 && e[0].Type == "auto" && e[1].Type == "integer" && e[1].Value == "25565" &&
					e[2].Type == "auto" && e[2].Value == "1.5" && e[3].Type == "boolean" && e[3].Value == "true"
			})},
		{"find object as mapping", setFiles(`{"a.properties":{"parser":"properties","find":{"mode":{"a":"b","b":"c"}}}}`),
			that("two conditional edits in order", func(d format.Definition) bool {
				e := d.ConfigFiles[0].Edits
				return len(e) == 2 && *e[0].WhenCurrentEquals == "a" && e[0].Value == "b" && *e[1].WhenCurrentEquals == "b" && e[1].Value == "c"
			})},
		{"find unsupported", setFiles(`{"a.yml":{"parser":"yaml","find":{"regex:^a":"x","b":"regex:^c","c":["x"],"d..e":"x","f[10000].g":"x","ok":"v","n":null}}}`),
			all(issue("warning", "edit_unsupported", "/config/files/a.yml/find/regex:^a", ""), issue("warning", "edit_unsupported", "/config/files/a.yml/find/b", ""),
				issue("warning", "edit_unsupported", "/config/files/a.yml/find/c", ""), issue("warning", "edit_unsupported", "/config/files/a.yml/find/d..e", ""),
				issue("warning", "edit_unsupported", "/config/files/a.yml/find/f[10000].g", ""), issue("warning", "edit_unsupported", "/config/files/a.yml/find/n", ""),
				that("only ok kept", func(d format.Definition) bool {
					return len(d.ConfigFiles[0].Edits) == 1 && d.ConfigFiles[0].Edits[0].Key == "ok"
				}))},
		{"edit value placeholders rewritten", setFiles(`{"a.properties":{"parser":"properties","find":{"port":"{{server.build.default.port}}","ip":"{{config.docker.interface}}"}}}`),
			that("rewritten", func(d format.Definition) bool {
				e := d.ConfigFiles[0].Edits
				return e[0].Value == "{{server.container_port}}" && e[1].Value == "{{node.gateway_ipv4}}"
			})},
		{"script CRLF", func(m map[string]any) { obj(m, "scripts", "installation")["script"] = "echo a\r\necho b\r\n" },
			all(issue("info", "script_normalized", "/scripts/installation/script", "/install/script"),
				that("LF", func(d format.Definition) bool { return d.Install.Script == "echo a\necho b\n" }))},
		{"script LF unchanged", nil, noIssue("script_normalized")},
		{"install image invalid", func(m map[string]any) { obj(m, "scripts", "installation")["container"] = "alpine" },
			issue("error", "image_invalid", "/scripts/installation/container", "/install/image")},
		{"entrypoint /bin/bash", func(m map[string]any) { obj(m, "scripts", "installation")["entrypoint"] = "/bin/bash" },
			that("bash", func(d format.Definition) bool { return d.Install.Shell == "bash" })},
		{"entrypoint sh", func(m map[string]any) { obj(m, "scripts", "installation")["entrypoint"] = "sh" },
			that("sh", func(d format.Definition) bool { return d.Install.Shell == "sh" })},
		{"entrypoint other", func(m map[string]any) { obj(m, "scripts", "installation")["entrypoint"] = "python3" },
			issue("error", "field_invalid", "/scripts/installation/entrypoint", "/install/shell")},
		{"no script", func(m map[string]any) { obj(m, "scripts", "installation")["script"] = "" },
			that("install null", func(d format.Definition) bool { return d.Install == nil })},
		{"defaults", nil, that("1800/600/300/25565", func(d format.Definition) bool {
			return d.Install.TimeoutSeconds == 1800 && d.StopTimeoutSeconds == 600 && d.StartupTimeoutSeconds == 300 && d.DefaultPort == 25565
		})},
		{"env lowercase renamed", func(m map[string]any) {
			variable(m, 0)["env_variable"] = "server-jarfile"
			m["startup"] = "java -jar {{server-jarfile}}"
		}, all(issue("warning", "variable_renamed", "/variables/0/env_variable", "/variables/0/env_name"),
			that("renamed and rewritten", func(d format.Definition) bool {
				return d.Variables[0].EnvName == "SERVER_JARFILE" && argv(d)[2] == "{{var.SERVER_JARFILE}}"
			}))},
		{"env reserved", func(m map[string]any) {
			variable(m, 0)["env_variable"] = "SERVER_PORT"
			obj(m, "scripts", "installation")["script"] = "echo ${SERVER_PORT}\n"
		}, all(issue("warning", "variable_renamed", "/variables/0/env_variable", "/variables/0/env_name"),
			issue("warning", "script_references_renamed", "/scripts/installation/script", "/install/script"),
			that("EGG_ and the script unchanged", func(d format.Definition) bool {
				return d.Variables[0].EnvName == "EGG_SERVER_PORT" && d.Install.Script == "echo ${SERVER_PORT}\n"
			}))},
		{"env invalid", func(m map[string]any) { variable(m, 0)["env_variable"] = "1BAD" },
			all(issue("error", "field_invalid", "/variables/0/env_variable", ""), issue("error", "placeholder_unknown", "/startup", ""))},
		{"env duplicate after renaming", func(m map[string]any) {
			v := map[string]any{"name": "B", "env_variable": "server_jarfile", "default_value": "", "user_viewable": true, "user_editable": true, "rules": "nullable"}
			m["variables"] = append(m["variables"].([]any), v)
		}, issue("error", "duplicate", "/variables/1/env_variable", "")},
		{"access false/false", func(m map[string]any) {
			variable(m, 0)["user_viewable"], variable(m, 0)["user_editable"] = false, false
		},
			that("hidden", func(d format.Definition) bool { return d.Variables[0].UserAccess == "hidden" })},
		{"access true/false", func(m map[string]any) { variable(m, 0)["user_editable"] = false },
			that("read", func(d format.Definition) bool { return d.Variables[0].UserAccess == "read" })},
		{"access true/true", nil, that("write", func(d format.Definition) bool { return d.Variables[0].UserAccess == "write" })},
		{"access false/true", func(m map[string]any) { variable(m, 0)["user_viewable"] = false },
			all(issue("warning", "variable_access_adjusted", "/variables/0", "/variables/0/user_access"),
				that("hidden", func(d format.Definition) bool { return d.Variables[0].UserAccess == "hidden" }))},
		{"default invalid kept", func(m map[string]any) { variable(m, 0)["default_value"] = strings.Repeat("x", 65) },
			all(issue("warning", "default_invalid", "/variables/0/default_value", "/variables/0/default"),
				that("kept", func(d format.Definition) bool { return d.Variables[0].Default == strings.Repeat("x", 65) }))},
		{"default missing kept", func(m map[string]any) { variable(m, 0)["default_value"] = "" },
			all(issue("warning", "default_invalid", "/variables/0/default_value", "/variables/0/default"),
				that("kept", func(d format.Definition) bool { return d.Variables[0].Default == "" && d.Variables[0].Rules.Required }))},
		{"default with a control character", func(m map[string]any) { variable(m, 0)["default_value"] = "a\nb" },
			issue("error", "default_invalid", "/variables/0/default_value", "/variables/0/default")},
		{"default too long", func(m map[string]any) { variable(m, 0)["default_value"] = strings.Repeat("x", 4097) },
			issue("error", "default_invalid", "/variables/0/default_value", "/variables/0/default")},
		{"default not a scalar", func(m map[string]any) { variable(m, 0)["default_value"] = []any{"x"} },
			issue("error", "default_invalid", "/variables/0/default_value", "/variables/0/default")},
		{"default valid", nil, noIssue("default_invalid")},
		{"sort", func(m map[string]any) {
			a := map[string]any{"name": "A", "env_variable": "A", "default_value": "", "user_viewable": true, "user_editable": true, "rules": "nullable", "sort": 2}
			b := map[string]any{"name": "B", "env_variable": "B", "default_value": "", "user_viewable": true, "user_editable": true, "rules": "nullable", "sort": 1}
			variable(m, 0)["sort"] = 3
			m["variables"] = append(m["variables"].([]any), a, b)
		}, that("B, A, SERVER_JARFILE", func(d format.Definition) bool {
			return d.Variables[0].EnvName == "B" && d.Variables[1].EnvName == "A" && d.Variables[2].EnvName == "SERVER_JARFILE"
		})},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := run(t, source(t, c.mut))
			c.want(t, res, def(t, res))
		})
	}
}

// AC-08: PTDL_v1 images and image († row); PLCN_v3 uuid, tags and
// startup_commands; docker_images order; YAML defaults.
// AC: SPEC-0002 AC-08
func TestTranslationFormatRows(t *testing.T) {
	v1 := func(extra string) []byte {
		return []byte(`{"meta":{"version":"PTDL_v1"},"name":"x",` + extra + `"startup":"java -jar a.jar",
			"config":{"startup":"{\"done\":\"d\"}","stop":"stop"}}`)
	}
	res := run(t, v1(`"images":["ghcr.io/pterodactyl/yolks:java_17","ghcr.io/pterodactyl/yolks:java_21"],"image":"quay.io/pterodactyl/core:java",`))
	d := def(t, res)
	if len(d.Images) != 2 || d.Images[0].Ref != "ghcr.io/pterodactyl/yolks:java_17" || d.Images[0].Label != "ghcr.io/pterodactyl/yolks:java_17" {
		t.Errorf("images: %+v", d.Images)
	}
	expectIssue(t, res, "info", "field_ignored", "/image", "")
	res = run(t, v1(`"images":["ghcr.io/pterodactyl/yolks:java_17"],"image":"ghcr.io/pterodactyl/yolks:java_17",`))
	if hasIssue(res, "info", "field_ignored", "/image", "") {
		t.Error("equal image and images reported as differing")
	}
	res = run(t, v1(`"image":"quay.io/pterodactyl/core:java",`))
	if d := def(t, res); len(d.Images) != 1 || d.Images[0].Ref != "quay.io/pterodactyl/core:java" {
		t.Errorf("image: %+v", d.Images)
	}
	res = run(t, v1(`"images":[],"image":"quay.io/pterodactyl/core:java",`))
	if d := def(t, res); len(d.Images) != 1 {
		t.Errorf("empty images do not win: %+v", d.Images)
	}
	expectIssue(t, run(t, v1(`"image":"Bad Image",`)), "error", "image_invalid", "/image", "/images/0/ref")
	expectIssue(t, run(t, v1(``)), "error", "field_missing", "", "/images")

	plcn := []byte(`{"meta":{"version":"PLCN_v3"},"uuid":"5DA37EF6-58DA-4169-90A6-E683E1721247","name":"x","tags":["Minecraft","bad tag","minecraft","java"],
		"docker_images":{"Z":"ghcr.io/a/z:1","A":"ghcr.io/a/a:1"},
		"startup_commands":{"Default":"java -jar a.jar","Debug":"java -Ddebug=true -jar a.jar"},
		"config":{"files":{},"startup":{"done":"d"},"stop":"stop"},"variables":[]}`)
	res = run(t, plcn)
	d = def(t, res)
	if deref(res.SourceUUID) != "5da37ef6-58da-4169-90a6-e683e1721247" {
		t.Errorf("uuid %q", deref(res.SourceUUID))
	}
	if !slices.Equal(d.Tags, []string{"minecraft", "java"}) {
		t.Errorf("tags %v", d.Tags)
	}
	expectIssue(t, res, "warning", "field_invalid", "/tags/1", "")
	if d.Images[0].Label != "Z" || d.Images[1].Label != "A" {
		t.Errorf("docker_images order not kept: %+v", d.Images)
	}
	if len(d.Startup) != 2 || d.Startup[0].Label != "Default" || d.Startup[1].Label != "Debug" || d.Startup[1].Argv[1] != "-Ddebug=true" {
		t.Errorf("startup_commands: %+v", d.Startup)
	}
	res = run(t, []byte(strings.Replace(string(plcn), `"5DA37EF6-58DA-4169-90A6-E683E1721247"`, `"not-a-uuid"`, 1)))
	expectIssue(t, res, "warning", "field_invalid", "/uuid", "")
	if res.SourceUUID != nil {
		t.Error("invalid uuid kept")
	}
	// A uuid counts in PTDL_v2 too: Halvo's own exports have one, so that a
	// second import updates the egg, and so do some community files
	// (TASK-0569).
	if res := run(t, source(t, func(m map[string]any) { m["uuid"] = "5da37ef6-58da-4169-90a6-e683e1721247" })); deref(res.SourceUUID) != "5da37ef6-58da-4169-90a6-e683e1721247" {
		t.Errorf("PTDL uuid: %v", res.SourceUUID)
	}
	if res := run(t, source(t, nil)); res.SourceUUID != nil {
		t.Error("a PTDL file without uuid has a source UUID")
	}

	yamlSrc := `meta:
  version: PLCN_v3
name: Y
docker_images:
  Java: ghcr.io/pterodactyl/yolks:java_21
startup_commands:
  Default: java -jar {{SERVER_JARFILE}}
config:
  files: {}
  startup:
    done: Done
  stop: stop
variables:
  - name: Jar
    env_variable: SERVER_JARFILE
    default_value: server.jar
    user_viewable: true
    user_editable: true
    rules: [required, string]
  - name: Flag
    env_variable: FLAG
    default_value: true
    user_viewable: true
    user_editable: true
    rules: [required, boolean]
  - name: Count
    env_variable: COUNT
    default_value: 25
    user_viewable: true
    user_editable: true
    rules: [required, integer]
`
	res = run(t, []byte(yamlSrc))
	d = def(t, res)
	if res.ErrorCount != 0 || d.Variables[1].Default != "true" || *d.Variables[1].Rules.TrueValue != "true" || d.Variables[2].Default != "25" {
		t.Errorf("YAML scalar defaults: %+v\n%s", d.Variables, dump(res))
	}
}

// SPEC-0014 D35 (TASK-0136, S-07): an ini, xml or toml file entry keeps at
// most 100 edits (limit_exceeded for the rest) and an entry over 64 KiB of
// keys and values is dropped (limit_exceeded); other parsers keep their
// SPEC-0002 limits.
func TestPatchEntryLimits(t *testing.T) {
	find := func(n, valueBytes int) string {
		var b strings.Builder
		b.WriteString("{")
		for i := range n {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(`"k` + strconv.Itoa(i) + `":"` + strings.Repeat("v", valueBytes) + `"`)
		}
		b.WriteString("}")
		return b.String()
	}
	files := func(s string) func(m map[string]any) {
		return func(m map[string]any) { obj(m, "config")["files"] = s }
	}
	res := run(t, source(t, files(`{"a.ini":{"parser":"ini","find":`+find(101, 1)+`},"b.yml":{"parser":"yaml","find":`+find(101, 1)+`}}`)))
	d := def(t, res)
	if len(d.ConfigFiles) != 2 || len(d.ConfigFiles[0].Edits) != 100 || len(d.ConfigFiles[1].Edits) != 101 {
		t.Fatalf("edits: %d files; issues:\n%s", len(d.ConfigFiles), dump(res))
	}
	expectIssue(t, res, "warning", "limit_exceeded", "", "/config_files/0/edits")
	res = run(t, source(t, files(`{"big.toml":{"parser":"toml","find":`+find(20, 4000)+`},"c.xml":{"parser":"xml","find":{"a.b":"v"}}}`)))
	d = def(t, res)
	if len(d.ConfigFiles) != 1 || d.ConfigFiles[0].Path != "c.xml" {
		t.Fatalf("files: %+v; issues:\n%s", d.ConfigFiles, dump(res))
	}
	expectIssue(t, res, "warning", "limit_exceeded", "/config/files/big.toml/find", "")
}
