package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Task: TASK-0337 AC-01
// sign runs no build code of the tag: with a PATH whose go, pnpm and node
// only record that they ran and fail, sign still signs and none of them
// ran (the rebuild happened before, in its own context).
func TestSignRunsNoBuildCode(t *testing.T) {
	key := newFixtureKey(t)
	c := newRebuiltSignCase(t, "1.4.0", fixtureOptions{KeyIDs: []string{key.KeyIDString()}, Scripts: true}, key)
	stubs := t.TempDir()
	marker := filepath.Join(t.TempDir(), "build-code-ran")
	for _, n := range []string{"go", "pnpm", "node", "npm", "npx", "corepack", "docker"} {
		writeFile(t, filepath.Join(stubs, n), "#!/bin/sh\necho "+n+" >>'"+marker+"'\nexit 1\n")
		if err := os.Chmod(filepath.Join(stubs, n), 0o700); err != nil { //nolint:gosec // test stub
			t.Fatal(err)
		}
	}
	// Serial: sign must look programs up in this PATH.
	t.Setenv("PATH", stubs)
	if err := sign(t.Context(), c.opts); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(marker); err == nil { //nolint:gosec // test file
		t.Fatalf("sign ran build tools: %s", data)
	}
	if _, err := os.Stat(filepath.Join(c.opts.Work, "signatures", "manifest.json.sigs")); err != nil {
		t.Fatal(err)
	}
}

// Task: TASK-0337 AC-01
// sign accepts the rebuild report only for exactly what it checked itself.
func TestSignRefusesAMismatchedReport(t *testing.T) {
	t.Parallel()
	key := newFixtureKey(t)
	other := newFakeKey(t)
	fo := fixtureOptions{KeyIDs: []string{key.KeyIDString()}}
	edit := func(field string, v any) func(map[string]any) {
		return func(m map[string]any) { m[field] = v }
	}
	for name, tc := range map[string]struct {
		change func(map[string]any)
		want   string
	}{
		"manifest":   {edit("manifest_sha256", strings.Repeat("0", 64)), "manifest SHA-256"},
		"index":      {edit("index_sha256", strings.Repeat("0", 64)), "channel index SHA-256"},
		"advisories": {edit("advisories_sha256", strings.Repeat("0", 64)), "advisory list SHA-256"},
		"commit":     {edit("commit", strings.Repeat("a", 40)), "commit"},
		"epoch":      {edit("source_date_epoch", 1), "SOURCE_DATE_EPOCH"},
		"version":    {edit("version", "1.4.1"), "version"},
		"repo":       {edit("repo", "someone/else"), "repository"},
		"key IDs":    {edit("key_ids", []string{other.KeyIDString()}), "key IDs"},
		"no key IDs": {edit("key_ids", []string{}), "key IDs"},
		"binary":     {func(m map[string]any) { m["binaries"].(map[string]any)["amd64/halvod"] = strings.Repeat("1", 64) }, "binary hashes"},
		"artifact":   {func(m map[string]any) { m["artifacts"].(map[string]any)["extra.deb"] = strings.Repeat("1", 64) }, "artifact list"},
		"schema":     {edit("schema", "halvo-rebuild-report/0"), "schema"},
		"unknown":    {edit("identical_enough", true), "unknown field"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newRebuiltSignCase(t, "1.4.0", fo, key)
			data, err := os.ReadFile(c.opts.Report)
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err := json.Unmarshal(data, &m); err != nil {
				t.Fatal(err)
			}
			tc.change(m)
			data, _ = json.Marshal(m)
			writeFile(t, c.opts.Report, string(data))
			mustContain(t, sign(t.Context(), c.opts), tc.want)
			assertNothingSigned(t, c)
		})
	}
	t.Run("no report", func(t *testing.T) {
		t.Parallel()
		c := newSignCase(t, "1.4.0", fo, key)
		c.opts.Report = ""
		mustContain(t, sign(t.Context(), c.opts), "-report is required")
	})
	t.Run("missing report file", func(t *testing.T) {
		t.Parallel()
		c := newSignCase(t, "1.4.0", fo, key)
		mustContain(t, sign(t.Context(), c.opts), "rebuild report")
		assertNothingSigned(t, c)
	})
}

// changeOnRead rewrites a file when sign first reads the confirmation.
type changeOnRead struct {
	t     *testing.T
	path  string
	reply string
	done  bool
}

func (r *changeOnRead) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		data, err := os.ReadFile(r.path)
		if err != nil {
			r.t.Error(err)
		}
		if err := os.WriteFile(r.path, append(data, []byte("# swapped\n")...), 0o700); err != nil { //nolint:gosec // test tool
			r.t.Error(err)
		}
	}
	n := copy(p, r.reply)
	r.reply = r.reply[n:]
	return n, nil
}

// Task: TASK-0337 AC-01
// minisign is re-hashed right before it starts: a minisign replaced after
// sign pinned it (here while Jonas reads the summary) is refused.
func TestSignRefusesAChangedTool(t *testing.T) {
	parallelFixtureTest(t)
	key := newFixtureKey(t)
	c := newRebuiltSignCase(t, "1.4.0", fixtureOptions{KeyIDs: []string{key.KeyIDString()}}, key)
	c.opts.Yes = false
	c.opts.Stdin = &changeOnRead{t: t, path: c.opts.Minisign, reply: "1.4.0\n"}
	mustContain(t, sign(t.Context(), c.opts), "changed since it was checked")
	assertNothingSigned(t, c)
}

// Task: TASK-0337 AC-01
// Programs and PATH entries ahead of the system directories must be
// root-owned and not group or world writable.
func TestSigningContextChecks(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("ownership checks are meaningless as root (sign refuses root)")
	}
	own := t.TempDir()
	tool := filepath.Join(own, "minisign")
	writeFile(t, tool, "#!/bin/sh\n")
	if err := os.Chmod(tool, 0o755); err != nil { //nolint:gosec // test tool
		t.Fatal(err)
	}
	pins := &toolPins{}
	if _, err := pins.pinTool(tool); err == nil || !strings.Contains(err.Error(), "root-owned") {
		t.Fatalf("a user-owned minisign was accepted: %v", err)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pins.pinTool(sh); err != nil {
		t.Fatalf("the system sh was refused: %v", err)
	}
	for _, path := range []string{
		own + ":/usr/bin:/bin",
		"relative/bin:/usr/bin",
		":/usr/bin",
		filepath.Join(own, "missing") + ":/usr/bin",
		"/opt/does-not-exist-" + filepath.Base(own),
	} {
		if err := checkSearchPath(path); err == nil {
			t.Errorf("PATH %q accepted", path)
		}
	}
	for _, path := range []string{"/usr/bin:/bin", "/usr/bin:" + own, "/bin:/usr/bin"} {
		if err := checkSearchPath(path); err != nil {
			t.Errorf("PATH %q refused: %v", path, err)
		}
	}
	// A missing entry ahead of the system directories below a root-owned
	// directory nobody else can write is fine.
	if err := checkSearchPath("/usr/does-not-exist-halvo:/usr/bin"); err != nil {
		t.Errorf("missing root-owned entry refused: %v", err)
	}
}

// Task: TASK-0337 AC-01
// sign refuses to run from the rebuild tree or from a tree where npm
// packages were installed.
func TestCheckSignerPaths(t *testing.T) {
	t.Parallel()
	tree := t.TempDir()
	writeFile(t, filepath.Join(tree, ".git", "HEAD"), "ref: refs/heads/main\n")
	bin := filepath.Join(tree, "tools", "release", "release")
	writeFile(t, bin, "")
	if err := checkSignerPaths(map[string]string{"the release binary": bin}, ""); err != nil {
		t.Fatalf("a clean checkout was refused: %v", err)
	}
	if err := checkSignerPaths(map[string]string{"the release binary": bin}, tree); err == nil || !strings.Contains(err.Error(), "rebuild tree") {
		t.Fatalf("a binary in the rebuild tree was accepted: %v", err)
	}
	if err := checkSignerPaths(map[string]string{"the working directory": filepath.Join(tree, "tools")}, tree); err == nil {
		t.Fatal("a working directory in the rebuild tree was accepted")
	}
	if err := checkSignerPaths(map[string]string{"the release binary": bin}, tree+"-other"); err != nil {
		t.Fatalf("a sibling of the rebuild tree was refused: %v", err)
	}
	writeFile(t, filepath.Join(tree, "web", "app", "node_modules", ".modules.yaml"), "")
	if err := checkSignerPaths(map[string]string{"the working directory": filepath.Join(tree, "tools", "release")}, ""); err == nil || !strings.Contains(err.Error(), "node_modules") {
		t.Fatalf("a tree with node_modules was accepted: %v", err)
	}
}
