// Package install tests the shared download function of install.sh and
// node.sh with the real curl against local HTTPS servers (ADR-0041,
// TASK-0326): the download host redirects to the GitHub asset host, and a
// redirect to any other host is refused. The bats suite in test/ covers the
// rest of the scripts with a curl stub.
package install

import (
	"bytes"
	"html"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/safehttp/safehttptest"
)

// fetchBash finds a Bash that supports the installer's local - syntax.
func fetchBash(t *testing.T) string {
	t.Helper()
	const versionCheck = `(( BASH_VERSINFO[0] > 4 || (BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] >= 4) ))`
	for _, cmd := range []*exec.Cmd{
		exec.CommandContext(t.Context(), "bash", "-c", versionCheck),
		exec.CommandContext(t.Context(), "/opt/homebrew/bin/bash", "-c", versionCheck),
		exec.CommandContext(t.Context(), "/usr/local/bin/bash", "-c", versionCheck),
	} {
		cmd.Env = []string{}
		if cmd.Run() == nil {
			return cmd.Path
		}
	}
	const message = "installer fetch tests require Bash 4.4 or newer (checked PATH, /opt/homebrew/bin/bash and /usr/local/bin/bash)"
	if runtime.GOOS == "linux" {
		t.Fatal(message)
	}
	t.Skip(message)
	return ""
}

// commonBlock returns the functions shared by install.sh and node.sh.
func commonBlock(t *testing.T, script string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Clean(script))
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	begin := strings.Index(s, "# ---- common begin")
	end := strings.Index(s, "# ---- common end")
	if begin < 0 || end < begin {
		t.Fatalf("%s: no common block", script)
	}
	return s[begin:end]
}

type curlEnv struct {
	hosts *safehttptest.Hosts
	home  string
}

// newCurlEnv serves handlers and writes a .curlrc that connects every host
// name to the local server and trusts its certificate (curl reads it from
// CURL_HOME; the scripts never pass -q).
func newCurlEnv(t *testing.T, handlers map[string]http.Handler) *curlEnv {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Fatal("the installer download test needs curl")
	}
	e := &curlEnv{hosts: safehttptest.New(t, handlers), home: t.TempDir()}
	var rc strings.Builder
	for name := range handlers {
		rc.WriteString("connect-to = " + name + ":443:" + e.hosts.Addr() + "\n")
	}
	rc.WriteString("cacert = " + e.hosts.CAFile(t, e.home) + "\n")
	if err := os.WriteFile(filepath.Join(e.home, ".curlrc"), []byte(rc.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return e
}

// fetch runs the script's fetch URL OUT MAX and returns the downloaded
// file, the log and the exit error.
func (e *curlEnv) fetch(t *testing.T, bash, script, url string) ([]byte, string, error) {
	t.Helper()
	dir := t.TempDir()
	lib := filepath.Join(dir, "common.bash")
	if err := os.WriteFile(lib, []byte(commonBlock(t, script)), 0o600); err != nil {
		t.Fatal(err)
	}
	out, logFile := filepath.Join(dir, "out"), filepath.Join(dir, "log")
	if err := os.WriteFile(logFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The values reach bash through the environment, never as code.
	cmd := exec.CommandContext(t.Context(), bash, "-c", `set -euo pipefail; source "$FETCH_LIB"; LOG_FILE=$FETCH_LOG; fetch "$FETCH_URL" "$FETCH_OUT" 1048576`)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "CURL_HOME=" + e.home, "HOME=" + e.home,
		"FETCH_LIB=" + lib, "FETCH_LOG=" + logFile, "FETCH_URL=" + url, "FETCH_OUT=" + out}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	logData, _ := os.ReadFile(filepath.Clean(logFile))
	data, _ := os.ReadFile(filepath.Clean(out))
	return data, string(logData) + stderr.String(), err
}

func assetHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("asset " + html.EscapeString(r.URL.Path)))
	})
}

// Task: TASK-0326 AC-05
// Task: TASK-0465 AC-01
func TestFetchFollowsOneRedirectToTheAssetHost(t *testing.T) {
	bash := fetchBash(t)
	e := newCurlEnv(t, map[string]http.Handler{
		"get.halvo.dev":                        safehttptest.Redirect("https://release-assets.githubusercontent.com", http.StatusFound, nil),
		"release-assets.githubusercontent.com": assetHandler(),
	})
	for _, script := range []string{"install.sh", "node.sh"} {
		data, log, err := e.fetch(t, bash, script, "https://get.halvo.dev/releases/1.2.3/manifest.json")
		if err != nil || string(data) != "asset /releases/1.2.3/manifest.json" {
			t.Fatalf("%s: %q, %v\n%s", script, data, err, log)
		}
	}
	want := []string{"https://get.halvo.dev/releases/1.2.3/manifest.json", "https://release-assets.githubusercontent.com/releases/1.2.3/manifest.json"}
	if got := e.hosts.Requests(); len(got) != 4 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("requests %v", got)
	}
}

// Task: TASK-0326 AC-02
// Task: TASK-0326 AC-05
// Task: TASK-0465 AC-01
func TestFetchRefusesRedirectsOutsideTheAllowList(t *testing.T) {
	bash := fetchBash(t)
	for _, target := range []string{"https://evil.example", "http://github.com", "https://github.com:8443", "https://127.0.0.1"} {
		e := newCurlEnv(t, map[string]http.Handler{
			"get.halvo.dev": safehttptest.Redirect(target, http.StatusFound, nil),
			"evil.example":  assetHandler(),
			"github.com":    assetHandler(),
		})
		for _, script := range []string{"install.sh", "node.sh"} {
			_, log, err := e.fetch(t, bash, script, "https://get.halvo.dev/channels/stable.json")
			if err == nil || !strings.Contains(log, "refused a redirect") {
				t.Fatalf("%s via %s: err %v\n%s", script, target, err, log)
			}
		}
		if got := e.hosts.Requests(); len(got) != 2 {
			t.Fatalf("%s: requests %v", target, got)
		}
	}
	// A chain longer than three redirects is refused too.
	gh := "https://github.com"
	e := newCurlEnv(t, map[string]http.Handler{
		"get.halvo.dev": safehttptest.Redirect(gh+"/1", http.StatusFound, nil),
		"github.com": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", gh+r.URL.Path+"/x")
			w.WriteHeader(http.StatusFound)
		}),
	})
	_, log, err := e.fetch(t, bash, "install.sh", "https://get.halvo.dev/a")
	if err == nil || !strings.Contains(log, "more than 3 redirects") {
		t.Fatalf("redirect chain: %v\n%s", err, log)
	}
	if got := e.hosts.Requests(); len(got) != 4 {
		t.Fatalf("redirect chain requests %v", got)
	}
}
