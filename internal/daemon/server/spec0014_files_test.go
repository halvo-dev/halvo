package server

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// SPEC-0014 D46, D58, D75 (AC-06): an xml patch the editor refuses leaves
// the file unchanged, logs config_patch_failed with the file and the key
// path, and the start succeeds. The refused edit wants a second root element;
// a missing element below the root is created since TASK-0563.
// AC: SPEC-0014 AC-06
func TestRefusedXMLPatchIsAStartWarning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		var logs syncBuffer
		e.o.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		e.restart(t)
		e.spec.ConfigFiles = append(e.spec.ConfigFiles, &daemonv1.ConfigFile{Path: "config/server.xml", Parser: daemonv1.ConfigParser_CONFIG_PARSER_XML,
			Edits: []*daemonv1.ConfigEdit{{Key: "other.port", Value: "x", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_STRING}}})
		e.installed(t)
		dir := e.volumes.Mountpoint(e.spec.GetServerId())
		if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte("level=a\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "config"), 0o750); err != nil {
			t.Fatal(err)
		}
		const xml = "<server><port>1</port></server>\n"
		if err := os.WriteFile(filepath.Join(dir, "config", "server.xml"), []byte(xml), 0600); err != nil {
			t.Fatal(err)
		}
		c := e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
			t.Fatalf("start %+v", got)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "config", "server.xml")); string(b) != xml { //nolint:gosec // test path
			t.Fatalf("refused file changed: %q", b)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "server.properties")); string(b) != "level=b\nserver-port=25565\n" { //nolint:gosec // test path
			t.Fatalf("other file not patched: %q", b)
		}
		out := logs.String()
		if !strings.Contains(out, `"error_code":"config_patch_failed"`) || !strings.Contains(out, `"path":"config/server.xml"`) || !strings.Contains(out, `"key":"other.port"`) {
			t.Fatalf("no config_patch_failed warning with file and key: %s", out)
		}
	})
}

// SPEC-0014 D36 (AC-06): the manager hands the file denylist of every
// spec it adopts to the roots: at a start's spec pull and from the stored
// spec at daemon start.
// AC: SPEC-0014 AC-06
func TestAdoptedSpecSetsTheDenylist(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		var mu sync.Mutex
		got := map[string][]string{}
		e.o.Denylist = func(id string, _ uint64, patterns []string) {
			mu.Lock()
			defer mu.Unlock()
			got[id] = slices.Clone(patterns)
		}
		e.restart(t)
		e.spec.FileDenylist = []string{"secret.yml", "private/"}
		e.installed(t)
		dir := e.volumes.Mountpoint(e.spec.GetServerId())
		if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte("level=a\n"), 0600); err != nil {
			t.Fatal(err)
		}
		c := e.send(t, "start")
		synctest.Wait()
		_ = e.result(t, c)
		mu.Lock()
		if !slices.Equal(got[e.spec.GetServerId()], []string{"secret.yml", "private/"}) {
			t.Fatalf("after the start: %v", got)
		}
		clear(got)
		mu.Unlock()
		e.restart(t)
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(got[e.spec.GetServerId()], []string{"secret.yml", "private/"}) {
			t.Fatalf("after a daemon restart: %v", got)
		}
	})
}
