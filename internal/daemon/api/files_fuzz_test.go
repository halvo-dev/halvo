package api

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/datapath"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// FuzzFileAPIRequests (AC-33) drives every File API endpoint with fuzzed
// paths, query values, JSON and form bodies, with a valid and an invalid
// credential. It asserts: no panic and no 500 for client input, no host
// path in any response, nothing written outside the root, and no root
// acquisition before verification.
// AC: SPEC-0003 AC-33
func FuzzFileAPIRequests(f *testing.F) {
	h := newFilesHarness(f)
	h.write("a.txt", "content")
	h.write("dir/b.txt", "b")
	outside := filepath.Join(h.dir, "outside.txt")
	if err := os.WriteFile(outside, []byte("host"), 0o600); err != nil {
		f.Fatal(err)
	}
	endpoints := datapath.Endpoints()
	f.Add(uint8(0), "a.txt", "create", []byte(`{"path":"x"}`), true)
	f.Add(uint8(3), "../etc/passwd", "replace", []byte(`{"items":[{"from":"a.txt","to":"../x"}]}`), true)
	f.Add(uint8(5), "dir", "", []byte("token=x&path=a.txt"), false)
	f.Add(uint8(7), ".halvo-tmp/x", "create", []byte(`{"paths":["a.txt","a.txt"],"destination":"a.txt/z","format":"zip"}`), true)
	f.Add(uint8(9), "/abs", "x", []byte(`{"path":"a.txt","mode":"4755"}`), true)
	f.Add(uint8(11), "a\x00b", "create", []byte("\xff\xfe"), true)
	f.Fuzz(func(t *testing.T, which uint8, path, mode string, body []byte, valid bool) {
		if len(path) > 8192 || len(body) > 64<<10 || len(mode) > 64 {
			return
		}
		h.t = t // helpers report on this iteration
		ep := endpoints[int(which)%len(endpoints)]
		credential := "invalid"
		if valid {
			perms := tokens.AllowedPerms(tokens.Scope(ep.Scope))
			credential = h.token(tokens.Scope(ep.Scope), perms...)
		}
		q := url.Values{"path": {path}}
		if mode != "" {
			q.Set("mode", mode)
		}
		target := h.start().URL + strings.ReplaceAll(strings.ReplaceAll(ep.Path, "{server_id}", h.serverID), "{operation_id}", path) + "?" + q.Encode()
		if strings.ContainsAny(path, "?#/") && strings.Contains(ep.Path, "{operation_id}") {
			target = h.start().URL + strings.ReplaceAll(strings.ReplaceAll(ep.Path, "{server_id}", h.serverID), "{operation_id}", url.PathEscape(path))
		}
		var reader io.Reader
		if ep.Method != http.MethodGet {
			if ep.CredentialFormField != "" && len(body) == 0 {
				body = []byte(url.Values{"token": {credential}, "path": {path}}.Encode())
			}
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(t.Context(), ep.Method, target, reader)
		if err != nil {
			return
		}
		if ep.CredentialFormField == "" {
			req.Header.Set("Authorization", "Bearer "+credential)
			req.Header.Set("Content-Type", "application/json")
			if ep.OperationID == "writeContent" {
				req.Header.Set("Content-Type", "application/octet-stream")
			}
		} else {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		before := h.roots.acquisitions.Load()
		res, err := h.start().Client().Do(req)
		if err != nil {
			return
		}
		out, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode == http.StatusInternalServerError {
			t.Fatalf("500 for %s %q: %s", ep.OperationID, path, out)
		}
		h.noHostPath(out)
		if res.StatusCode == http.StatusUnauthorized && h.roots.acquisitions.Load() != before {
			t.Fatal("root acquired before verification")
		}
		if !valid && ep.CredentialFormField == "" && h.roots.acquisitions.Load() != before {
			t.Fatal("invalid token acquired a root")
		}
		if b, _ := os.ReadFile(filepath.Clean(outside)); string(b) != "host" {
			t.Fatal("host file outside the root changed")
		}
		entries, _ := os.ReadDir(h.dir)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		slices.Sort(names)
		if !slices.Equal(names, []string{"data", "outside.txt", "recovery"}) {
			t.Fatal("entry created outside the root", names)
		}
	})
}
