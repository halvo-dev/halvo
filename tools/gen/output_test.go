package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	previousContent = "previous complete output"
	freshContent    = "fresh complete output"
)

func parentDirectory(path string) string { return path[:strings.LastIndex(path, "/")] }

func outputFixture(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, output := range ownedOutputs {
		name := output.path
		if output.dir {
			name += "/old.go"
		}
		if err := root.MkdirAll(parentDirectory(name), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(name, []byte(previousContent), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// freshOutput writes a complete fresh output into the staging root.
func freshOutput(stage *os.Root) error {
	for _, output := range ownedOutputs {
		name := strings.TrimPrefix(output.staged(), stageName+"/")
		if output.dir {
			name += "/fresh.go"
		}
		if i := strings.LastIndex(name, "/"); i > 0 {
			if err := stage.MkdirAll(name[:i], 0o750); err != nil {
				return err
			}
		}
		if err := stage.WriteFile(name, []byte(freshContent), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func assertPreviousOutput(t *testing.T, root *os.Root) {
	t.Helper()
	for _, output := range ownedOutputs {
		if !output.dir {
			data, err := root.ReadFile(output.path)
			if err != nil || string(data) != previousContent {
				t.Fatalf("%s changed on failure: %s, %v", output.path, data, err)
			}
			continue
		}
		data, err := root.ReadFile(output.path + "/old.go")
		if err != nil || string(data) != previousContent {
			t.Fatalf("%s changed on failure: %s, %v", output.path, data, err)
		}
		if _, err := root.Stat(output.path + "/fresh.go"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("partial output published in %s: %v", output.path, err)
		}
		files, err := fs.ReadDir(root.FS(), output.path)
		if err != nil || len(files) != 1 || files[0].Name() != "old.go" {
			t.Fatalf("partial files appeared in %s: %v, %v", output.path, files, err)
		}
	}
}

func TestStaleGeneratedFilesRemoved(t *testing.T) {
	root := outputFixture(t)
	// Unowned files next to owned outputs, including a sibling of a file output.
	unowned := []string{"README.md", "gen/README.md", "web/api-client/src/index.ts", "web/ws-types/package.json"}
	for _, name := range unowned {
		if err := root.MkdirAll(parentDirectory("./"+name), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(name, []byte("not generator-owned"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// old.go models a tracked protobuf output whose source was deleted.
	if err := regenerate(root, freshOutput); err != nil {
		t.Fatal(err)
	}
	for _, output := range ownedOutputs {
		if !output.dir {
			if data, err := root.ReadFile(output.path); err != nil || string(data) != freshContent {
				t.Fatalf("fresh output missing in %s: %s, %v", output.path, data, err)
			}
			continue
		}
		if _, err := root.Stat(output.path + "/old.go"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("stale generated file survived in %s: %v", output.path, err)
		}
		if data, err := root.ReadFile(output.path + "/fresh.go"); err != nil || string(data) != freshContent {
			t.Fatalf("fresh output missing: %v", err)
		}
	}
	for _, name := range unowned {
		if data, err := root.ReadFile(name); err != nil || string(data) != "not generator-owned" {
			t.Fatalf("generation changed the unowned file %s: %v", name, err)
		}
	}
	for _, scratch := range []string{stageName, backupName} {
		if _, err := root.Stat(scratch); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("scratch output left behind: %v", err)
		}
	}
}

func TestCatalogWriteFailureDoesNotPublishPartialOutput(t *testing.T) {
	root := outputFixture(t)
	err := regenerate(root, func(stage *os.Root) error {
		// Make the second file unwritable without relying on Unix permissions
		// (tests must also work when run as root).
		if err := stage.MkdirAll("permissions/permissions.go", 0o750); err != nil {
			return err
		}
		return writeCatalogs(stage, realInputs(t))
	})
	if err == nil {
		t.Fatal("second catalog write unexpectedly succeeded")
	}
	assertPreviousOutput(t, root)
	if _, err := root.Stat(stageName); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed staging was not cleaned: %v", err)
	}
}

func TestInvalidSecondCatalogDoesNotPublishPartialOutput(t *testing.T) {
	root := outputFixture(t)
	err := regenerate(root, func(stage *os.Root) error {
		in := realInputs(t)
		in.permissions = strings.NewReader("permissions:\n" + validPermission + "    unknown: text\n")
		return writeCatalogs(stage, in)
	})
	if err == nil {
		t.Fatal("invalid second catalog was accepted")
	}
	assertPreviousOutput(t, root)
}

func TestPublicationFailureRollsBackEarlierOutputs(t *testing.T) {
	root := outputFixture(t)
	if err := root.Mkdir(stageName, 0o750); err != nil {
		t.Fatal(err)
	}
	stage, err := root.OpenRoot(stageName)
	if err != nil {
		t.Fatal(err)
	}
	if err := freshOutput(stage); err != nil {
		t.Fatal(err)
	}
	if err := stage.Close(); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected rename failure")
	count := 0
	keep, err := publishGenerated(root, func(from, to string) error {
		count++
		if count == 4 {
			return injected
		}
		return root.Rename(from, to)
	})
	if !errors.Is(err, injected) || keep {
		t.Fatalf("publication result = %v, recovery needed %v", err, keep)
	}
	assertPreviousOutput(t, root)
	if _, err := root.Stat(backupName); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("rollback did not clean the backup: %v", err)
	}
}

func TestInvalidLaterInputDoesNotPublishPartialOutput(t *testing.T) {
	for name, mutate := range map[string]func(*contractInputs){
		"OpenAPI":   func(in *contractInputs) { in.openAPI = strings.NewReader("openapi: 3.1.0\npaths: {}\n") },
		"WS schema": func(in *contractInputs) { in.ws = strings.NewReader(`{"oneOf": []}`) },
	} {
		t.Run(name, func(t *testing.T) {
			root := outputFixture(t)
			err := regenerate(root, func(stage *os.Root) error {
				in := realInputs(t)
				mutate(&in)
				return writeCatalogs(stage, in)
			})
			if err == nil {
				t.Fatal("invalid input was accepted")
			}
			assertPreviousOutput(t, root)
		})
	}
}

func TestCatalogWritesEveryOwnedOutput(t *testing.T) {
	root := outputFixture(t)
	if err := regenerate(root, func(stage *os.Root) error { return writeCatalogs(stage, realInputs(t)) }); err == nil {
		t.Fatal("catalog-only staging lacks the openapi and proto outputs but was published")
	}
	assertPreviousOutput(t, root)
	root = outputFixture(t)
	err := regenerate(root, func(stage *os.Root) error {
		for _, directory := range []string{"openapi", "proto", "daemonapi"} {
			if err := stage.MkdirAll(directory, 0o750); err != nil {
				return err
			}
		}
		if err := writeCatalogs(stage, realInputs(t)); err != nil {
			return err
		}
		// Stands in for the openapi-typescript steps.
		if err := stage.WriteFile("web/api-client/src/daemon-schema.ts", []byte("export interface paths {}\n"), 0o600); err != nil {
			return err
		}
		return stage.WriteFile("web/api-client/src/schema.ts", []byte("export interface paths {}\n"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gen/errors/errors.go", "gen/errors/operations.go", "gen/permissions/permissions.go", "gen/permissions/operations.go", "gen/ws/console.go", "web/ws-types/src/index.ts", "web/permissions/src/index.ts", "web/api-client/src/errors.ts", "gen/datapath/endpoints.go"} {
		if info, err := root.Stat(name); err != nil || info.Size() == 0 {
			t.Fatalf("%s was not generated: %v", name, err)
		}
	}
}

// A failing generator step, the TS client generation included, publishes
// nothing: every earlier output stays staged and is discarded.
func TestFailingStepPublishesNothing(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	failing := step{10 * time.Second, func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, self, "-test.run=^TestFailingStepChild$")
		cmd.Env = append(os.Environ(), "HALVO_GEN_TEST_FAIL=1")
		return cmd
	}}
	root := outputFixture(t)
	err = regenerate(root, func(stage *os.Root) error {
		// Every other generator already succeeded, including errors.ts and
		// the Go outputs; only the last (TS) step fails.
		if err := freshOutput(stage); err != nil {
			return err
		}
		if err := stage.Remove("web/api-client/src/schema.ts"); err != nil {
			return err
		}
		return runSteps(stage, []step{failing})
	})
	if err == nil {
		t.Fatal("a failing generator step was ignored")
	}
	assertPreviousOutput(t, root)
	if _, err := root.Stat(stageName); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed staging was not cleaned: %v", err)
	}
}

func TestFailingStepChild(t *testing.T) {
	if os.Getenv("HALVO_GEN_TEST_FAIL") == "1" {
		os.Exit(3)
	}
}

// The TS client is the last generation step and writes into staging, never
// into web/api-client/src directly.
func TestSchemaTSGenerationIsStaged(t *testing.T) {
	steps := generationSteps("gen")
	cmd := steps[len(steps)-1].build(t.Context())
	args := strings.Join(cmd.Args, " ")
	if !strings.Contains(args, "openapi-typescript ../../contracts/openapi/panel.yaml --output "+stagedSchemaTS) || !strings.Contains(args, "--dir web/api-client exec") {
		t.Fatalf("TS step = %s", args)
	}
	if output := filepath.ToSlash(filepath.Join("web/api-client", stagedSchemaTS)); output != stageName+"/web/api-client/src/schema.ts" {
		t.Fatalf("TS output %s is not staged", output)
	}
	staged := false
	for _, output := range ownedOutputs {
		staged = staged || (output.path == "web/api-client/src/schema.ts" && !output.dir)
	}
	if !staged {
		t.Fatal("schema.ts is not a published output")
	}
}
