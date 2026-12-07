package config_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/ids"
)

type enrollPanel struct {
	daemonv1connect.UnimplementedEnrollLinkHandler
	origin *string
	key    ed25519.PublicKey
}

func (p enrollPanel) Enroll(context.Context, *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error) {
	return &daemonv1.EnrollResponse{NodeId: ids.New(ids.Node), EnrollmentEpoch: 1, PanelOrigin: *p.origin,
		SigningKeys: []*daemonv1.SigningKey{{Kid: "current", PublicKey: p.key}}}, nil
}

func fakeEnrollPanel(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	origin := new(string)
	server := connect.NewServer()
	daemonv1connect.RegisterEnrollLinkHandler(server, enrollPanel{origin: origin, key: pub})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	s := httptest.NewUnstartedServer(mux)
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	s.Config.Protocols = protocols
	s.Start()
	t.Cleanup(s.Close)
	*origin = s.URL
	return s.URL
}

type fileFacts struct {
	data  []byte
	mode  os.FileMode
	mtime int64
	size  int64
}

func facts(t *testing.T, path string) fileFacts {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // test path
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fileFacts{data: data, mode: fi.Mode(), mtime: fi.ModTime().UnixNano(), size: fi.Size()}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// Parity D2-10 (FT-R1b, SPEC-0014 D52): the operator env file is read
// only. Enrolling with it and loading the run configuration from it (what
// halvod does on every boot) leaves it byte-for-byte unchanged, with its
// comments, blank lines and key order, its mode and its mtime; enrollment
// writes only its own state files in --state-dir, nothing next to the env
// file.
func TestOperatorEnvFileIsNeverRewritten(t *testing.T) {
	root := t.TempDir()
	etc := filepath.Join(root, "etc-halvo")
	if err := os.Mkdir(etc, 0o700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "state")
	tokenFile := filepath.Join(etc, "enroll.token")
	if err := os.WriteFile(tokenFile, []byte("one-time-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	panelURL := fakeEnrollPanel(t)
	envFile := filepath.Join(etc, "halvod.env")
	operator := "# Halvo daemon settings, maintained by the operator.\n" +
		"#   Do not lose this comment.\n\n" +
		"HALVOD_LOG_MAX_FILE=7\n" +
		"HALVOD_STATE_DIR=" + state + "\n" +
		"# panel\n" +
		"HALVOD_PANEL=" + panelURL + "\n" +
		"HALVOD_DEV=true\n" +
		"TZ=Europe/Berlin\n" +
		"# trailing comment without newline"
	if err := os.WriteFile(envFile, []byte(operator), 0o600); err != nil {
		t.Fatal(err)
	}
	// The packaged mode of /etc/halvo/halvod.env (root:halvo 0640).
	if err := os.Chmod(envFile, 0o640); err != nil { //nolint:gosec // the operator file's real mode
		t.Fatal(err)
	}
	before := facts(t, envFile)
	beforeNames := dirNames(t, etc)

	c, err := config.ParseEnv([]string{"enroll", "--env-file", envFile, "--token-file", tokenFile}, config.Env{})
	if err != nil {
		t.Fatal(err)
	}
	if c.StateDir != state || !c.Dev {
		t.Fatalf("env file not applied: state %q dev %v", c.StateDir, c.Dev)
	}
	if err := enroll.Enroll(t.Context(), enroll.Options{Dir: c.StateDir, Panel: c.Panel, Token: c.Token, Dev: c.Dev}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := enroll.Load(state); err != nil {
		t.Fatalf("enrollment state: %v", err)
	}
	// Boot: every start parses the same file again (twice, as a restart).
	for range 2 {
		rc, err := config.ParseEnv([]string{"run", "--env-file", envFile, "--listen", "127.0.0.1:8443"}, config.Env{DefaultFile: envFile})
		if err != nil {
			t.Fatal(err)
		}
		if rc.LogMaxFile != 7 || rc.StateDir != state {
			t.Fatalf("run config: %d %q", rc.LogMaxFile, rc.StateDir)
		}
	}

	after := facts(t, envFile)
	if !bytes.Equal(after.data, before.data) {
		t.Fatalf("operator env file rewritten:\n got %q\nwant %q", after.data, before.data)
	}
	if after.mode != before.mode || after.mtime != before.mtime || after.size != before.size {
		t.Fatalf("operator env file touched: %+v -> %+v", before, after)
	}
	if got := dirNames(t, etc); strings.Join(got, ",") != strings.Join(beforeNames, ",") {
		t.Fatalf("files appeared next to the env file: %v -> %v", beforeNames, got)
	}
}

// Parity D2-10 (FT-R1b): the config package has no writer. Its non-test
// sources call none of the os functions that create, change or remove a
// file, so a later "save the config" path fails here first.
func TestConfigPackageHasNoFileWriter(t *testing.T) {
	forbidden := map[string]bool{
		"WriteFile": true, "Create": true, "CreateTemp": true, "OpenFile": true, "Rename": true,
		"Remove": true, "RemoveAll": true, "Truncate": true, "Chmod": true, "Chown": true, "Lchown": true,
		"Chtimes": true, "Mkdir": true, "MkdirAll": true, "MkdirTemp": true, "Symlink": true, "Link": true,
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "os" || pkg.Name == "renameio" || pkg.Name == "ioutil") && forbidden[sel.Sel.Name] {
				t.Errorf("%s: %s.%s in the config package (the operator file is read only, SPEC-0014 D52)", fset.Position(sel.Pos()), pkg.Name, sel.Sel.Name)
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("no sources checked")
	}
}
