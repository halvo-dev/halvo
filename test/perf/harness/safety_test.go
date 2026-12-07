package harness

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSafetyRefusals(t *testing.T) {
	absent := func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	if CheckSafety(false, absent) == nil {
		t.Fatal("missing opt-in accepted")
	}
	if err := CheckSafety(true, absent); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{nil, os.ErrPermission} {
		if CheckSafety(true, func(path string) (os.FileInfo, error) {
			if path != ProductionState {
				t.Fatal(path)
			}
			return nil, err
		}) == nil {
			t.Fatal("production state accepted")
		}
	}
}

func TestDockerTargetIsLocal(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(name string) string { return values[name] }
	}
	for _, ok := range []map[string]string{{}, {"DOCKER_HOST": LocalDocker}, {"DOCKER_CONTEXT": "default"}} {
		if err := CheckDockerTarget(env(ok)); err != nil {
			t.Fatal(ok, err)
		}
	}
	for _, bad := range []map[string]string{{"DOCKER_HOST": "tcp://203.0.113.7:2376"}, {"DOCKER_HOST": "unix:///run/user/1000/docker.sock"}, {"DOCKER_CONTEXT": "remote-empty"}} {
		if CheckDockerTarget(env(bad)) == nil {
			t.Fatal("non-local Docker target accepted", bad)
		}
	}
	got := LocalEnv([]string{"PATH=/usr/bin", "DOCKER_HOST=tcp://x", "DOCKER_CONTEXT=remote", "DOCKER_CERT_PATH=/c", "DOCKER_HOSTNAME=kept"})
	if !slices.Equal(got, []string{"PATH=/usr/bin", "DOCKER_HOSTNAME=kept"}) {
		t.Fatal(got)
	}
}

type fakeDocker struct {
	calls   [][]string
	foreign bool
}

func (f *fakeDocker) Output(_ context.Context, program string, args ...string) ([]byte, error) {
	if program != "docker" {
		return nil, errors.New("unexpected executable")
	}
	f.calls = append(f.calls, args)
	if args[1] == "ls" {
		return []byte(strings.Repeat("a", 64)), nil
	}
	if args[1] == "inspect" {
		label := "bench-test"
		if f.foreign {
			label = "production"
		}
		return fmt.Appendf(nil, `[{"Config":{"Labels":{"%s":"%s"}},"Labels":{"%s":"%s"}}]`, Label, label, Label, label), nil
	}
	if args[1] == "rm" {
		return nil, nil
	}
	return nil, errors.New("unexpected Docker command")
}

func TestCleanupOnlyOwnedObjects(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		f := &fakeDocker{foreign: foreign}
		err := (Docker{f, "bench-test"}).Cleanup(context.Background())
		if (err != nil) != foreign {
			t.Fatal(err)
		}
		removed := 0
		for _, c := range f.calls {
			if c[1] == "rm" {
				removed++
			}
		}
		if foreign && removed != 0 {
			t.Fatal("removed foreign object")
		}
		if !foreign && removed != 3 {
			t.Fatal("missing owned cleanup", removed)
		}
	}
	f := &fakeDocker{}
	if (Docker{f, "--production"}).Cleanup(context.Background()) == nil || len(f.calls) > 0 {
		t.Fatal("unsafe ID reached executable")
	}
}

func TestCleanupDirectoryOwnership(t *testing.T) {
	parent := t.TempDir()
	path, err := NewWorkspace(parent, "bench-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = NewWorkspace(parent, "bench-test"); err == nil {
		t.Fatal("adopted existing directory")
	}
	outside := t.TempDir()
	if err = os.WriteFile(filepath.Join(outside, "keep"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, filepath.Join(path, "outside")); err != nil {
		t.Fatal(err)
	}
	if err = RemoveWorkspace(parent, "bench-test"); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatal("followed symlink", err)
	}
	if err = os.Mkdir(filepath.Join(parent, "unowned"), 0700); err != nil {
		t.Fatal(err)
	}
	if RemoveWorkspace(parent, "unowned") == nil {
		t.Fatal("removed unowned directory")
	}
	if RemoveWorkspace(parent, "../outside") == nil {
		t.Fatal("traversal accepted")
	}
}

func TestArtifactMismatchNeverPublished(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("tampered")) }))
	defer server.Close()
	dir := t.TempDir()
	a := Artifact{ID: "paper", Version: "fixture", URL: server.URL, SHA256: Hash([]byte("expected")), License: "GPL-3.0-only"}
	if err := Download(context.Background(), server.Client(), a, dir); err == nil {
		t.Fatal("mismatch accepted")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatal("unverified artifact published", entries, err)
	}
	a.SHA256 = Hash([]byte("tampered"))
	if err = Download(context.Background(), server.Client(), a, dir); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "paper"), []byte("corrupt cache"), 0600); err != nil {
		t.Fatal(err)
	}
	if Download(context.Background(), server.Client(), a, dir) == nil {
		t.Fatal("corrupt cached artifact used")
	}
	a.ID = "../escape"
	if a.Validate() == nil {
		t.Fatal("unsafe artifact ID accepted")
	}
	a.ID = "paper"
	a.URL = "http://localhost"
	if a.Validate() == nil {
		t.Fatal("HTTP artifact accepted")
	}
}
