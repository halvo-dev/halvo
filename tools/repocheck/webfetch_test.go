package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeWeb(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// allowedWeb are the sanctioned transports (the generated client's
// wrapper, the XHR upload adapter and the node reachability probe).
var allowedWeb = map[string]string{
	"web/app/src/lib/api.ts":                  "const c = createApiClient({ fetch: (request) => globalThis.fetch(request) });\n",
	"web/app/src/features/files/xhr-fetch.ts": "// over XMLHttpRequest\nexport const x = () => new XMLHttpRequest();\n",
	"web/app/src/lib/node-trust.ts":           "await fetch(`${origin}/health/live`, { mode: \"no-cors\", credentials: \"omit\" });\n",
}

// Parity D3-01 (FT-R1c): a second fetch pattern in the SPA fails task lint.
func TestWebFetchFindsTransportsOutsideTheClient(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"bare fetch", "export async function f() { return fetch(\"/api/x\"); }\n", "fetch()"},
		{"awaited fetch", "const r = await fetch(url, { method: \"POST\" });\n", "fetch()"},
		{"window fetch", "window.fetch(\"/api/x\");\n", "global fetch"},
		{"globalThis fetch", "const f = globalThis.fetch;\n", "global fetch"},
		{"optional global fetch", "self?.fetch(\"/x\");\n", "global fetch"},
		{"indexed fetch", "globalThis[\"fetch\"](\"/x\");\n", "global fetch"},
		{"xhr", "const x = new XMLHttpRequest();\n", "XMLHttpRequest"},
		{"after a URL string", "const u = \"https://x\"; fetch(u);\n", "fetch()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{"web/app/src/features/x/x-page.tsx": tc.src}
			for k, v := range allowedWeb {
				files[k] = v
			}
			writeWeb(t, root, files)
			problems, err := checkWebFetch(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(problems) != 1 || !strings.HasPrefix(problems[0], "web/app/src/features/x/x-page.tsx:1: "+tc.want+" ") {
				t.Fatalf("problems = %q", problems)
			}
		})
	}
}

// Comments, properties, parameters, refetch/prefetch, tests and test
// helpers are not transports.
func TestWebFetchIgnoresNonCalls(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"web/app/src/features/x/a.ts": "// fetch(\"/x\") was the old way\n/* new XMLHttpRequest() */\n" +
			"const o = { fetch };\nfunction g(fetch?: (r: Request) => Promise<Response>) { return fetch; }\n" +
			"query.refetch(); prefetch(); client.fetch(x); const s = \"// not a comment\";\nconst m = { fetch: msg`Download` };\n",
		"web/app/src/features/x/a.test.tsx": "await fetch(\"/x\"); new XMLHttpRequest();\n",
		"web/app/src/test/msw.ts":           "await fetch(\"/x\");\n",
		"web/app/src/routeTree.gen.ts":      "fetch(\"/x\");\n",
	}
	for k, v := range allowedWeb {
		files[k] = v
	}
	writeWeb(t, root, files)
	problems, err := checkWebFetch(root)
	if err != nil || len(problems) != 0 {
		t.Fatalf("problems = %q, err = %v", problems, err)
	}
}

// The allowances are exact: the upload adapter may not fetch, the client
// wrapper may not use XHR, and an allowance whose use is gone is reported.
func TestWebFetchAllowancesAreExact(t *testing.T) {
	root := t.TempDir()
	writeWeb(t, root, map[string]string{
		"web/app/src/lib/api.ts":                  "const c = createApiClient({});\nnew XMLHttpRequest();\n",
		"web/app/src/features/files/xhr-fetch.ts": "export const x = () => new XMLHttpRequest();\nfetch(\"/x\");\n",
	})
	problems, err := checkWebFetch(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"web/app/src/features/files/xhr-fetch.ts:2: fetch() outside",
		"web/app/src/lib/api.ts: allowed global fetch is no longer used",
		"web/app/src/lib/api.ts:2: XMLHttpRequest outside",
		"web/app/src/lib/node-trust.ts: allowed fetch() is no longer used",
	}
	if len(problems) != len(want) {
		t.Fatalf("problems = %q", problems)
	}
	for i, w := range want {
		if !strings.HasPrefix(problems[i], w) {
			t.Errorf("problem %d = %q, want prefix %q", i, problems[i], w)
		}
	}
}

// TASK-0215: the probe's allowance covers exactly one fetch() in
// node-trust.ts; a second one there, any other transport there, or a
// fetch() in another file still fails.
func TestWebFetchNodeTrustProbeAllowanceIsNarrow(t *testing.T) {
	for _, tc := range []struct{ name, file, src, want string }{
		{"second fetch in the probe file", "web/app/src/lib/node-trust.ts",
			"await fetch(`${origin}/health/live`, { mode: \"no-cors\" });\nawait fetch(`${origin}/data`);\n",
			"web/app/src/lib/node-trust.ts:2: fetch() used more than 1 time(s)"},
		{"two fetches on one line", "web/app/src/lib/node-trust.ts",
			"await fetch(a); await fetch(b);\n",
			"web/app/src/lib/node-trust.ts:1: fetch() used more than 1 time(s)"},
		{"global fetch in the probe file", "web/app/src/lib/node-trust.ts",
			"await fetch(a);\nwindow.fetch(b);\n",
			"web/app/src/lib/node-trust.ts:2: global fetch outside"},
		{"fetch elsewhere", "web/app/src/features/files/files-api.ts",
			"await fetch(`${origin}/health/live`, { mode: \"no-cors\" });\n",
			"web/app/src/features/files/files-api.ts:1: fetch() outside"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{}
			for k, v := range allowedWeb {
				files[k] = v
			}
			files[tc.file] = tc.src
			writeWeb(t, root, files)
			problems, err := checkWebFetch(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(problems) != 1 || !strings.HasPrefix(problems[0], tc.want) {
				t.Fatalf("problems = %q, want one with prefix %q", problems, tc.want)
			}
		})
	}
}

// The repository itself passes (the check task lint runs).
func TestWebFetchRepository(t *testing.T) {
	problems, err := checkWebFetch(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems:\n%s", strings.Join(problems, "\n"))
	}
}
