package importer_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// baseSource is a minimal PTDL_v2 egg that imports without any warning.
const baseSource = `{
 "meta": {"version": "PTDL_v2", "update_url": null},
 "name": "Test", "author": "a@example.test", "description": "d",
 "features": null,
 "docker_images": {"Java 21": "ghcr.io/pterodactyl/yolks:java_21"},
 "file_denylist": [],
 "startup": "java -Xmx{{SERVER_MEMORY}}M -jar {{SERVER_JARFILE}}",
 "config": {
  "files": "{\"server.properties\":{\"parser\":\"properties\",\"find\":{\"server-port\":\"{{server.build.default.port}}\"}}}",
  "startup": "{\"done\":\"Done\"}",
  "stop": "stop"
 },
 "scripts": {"installation": {"script": "#!/bin/ash\necho hi\n", "container": "ghcr.io/pterodactyl/installers:alpine", "entrypoint": "ash"}},
 "variables": [{"name": "Jar", "description": "", "env_variable": "SERVER_JARFILE", "default_value": "server.jar",
   "user_viewable": true, "user_editable": true, "rules": "required|string|max:64"}]
}`

// source returns baseSource as a map, changed by mut, as JSON.
func source(t *testing.T, mut func(m map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(baseSource), &m); err != nil {
		t.Fatal(err)
	}
	if mut != nil {
		mut(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func obj(m map[string]any, path ...string) map[string]any {
	cur := m
	for _, p := range path {
		cur = cur[p].(map[string]any) //nolint:forcetypeassert // test fixture
	}
	return cur
}

func variable(m map[string]any, i int) map[string]any {
	return m["variables"].([]any)[i].(map[string]any) //nolint:forcetypeassert // test fixture
}

func run(t *testing.T, data []byte) importer.Result {
	t.Helper()
	res, err := importer.Import(data, importer.Options{})
	if err != nil {
		t.Fatalf("import rejected: %v\n%s", err, data)
	}
	return res
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// hasIssue reports whether res has an issue with severity, code and (if
// non-empty) the source and target pointers.
func hasIssue(res importer.Result, sev, code, src, tgt string) bool {
	for _, i := range res.Issues {
		if i.Severity == sev && i.Code == code && (src == "" || deref(i.SourcePointer) == src) && (tgt == "" || deref(i.TargetPointer) == tgt) {
			return true
		}
	}
	return false
}

func expectIssue(t *testing.T, res importer.Result, sev, code, src, tgt string) {
	t.Helper()
	if !hasIssue(res, sev, code, src, tgt) {
		t.Errorf("missing issue %s %s src=%q tgt=%q; issues:\n%s", sev, code, src, tgt, dump(res))
	}
}

func dump(res importer.Result) string {
	var b strings.Builder
	for _, i := range res.Issues {
		b.WriteString("  " + i.Severity + " " + i.Code + " " + deref(i.SourcePointer) + " -> " + deref(i.TargetPointer) + ": " + i.Detail + "\n")
	}
	return b.String()
}

func def(t *testing.T, res importer.Result) format.Definition {
	t.Helper()
	if res.Definition == nil {
		t.Fatalf("no definition; issues:\n%s", dump(res))
	}
	return *res.Definition
}
