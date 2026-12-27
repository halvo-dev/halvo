package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// Paths relative to the repository root.
const (
	stageName  = "gen/.codegen-stage"
	backupName = "gen/.codegen-backup"
)

// generatedOutput is one generator-owned path. A directory output is replaced
// as a whole, which removes obsolete generated files; a file output replaces
// only that file, because its directory also holds files the generator does
// not own (web/api-client/src).
type generatedOutput struct {
	path string
	dir  bool
}

var ownedOutputs = []generatedOutput{
	{"gen/errors", true},
	{"gen/permissions", true},
	{"gen/openapi", true},
	{"gen/proto", true},
	{"gen/ws", true},
	{"gen/egg", true},
	{"gen/daemonapi", true},
	{"gen/datapath", true},
	{"gen/backup", true},
	{"gen/activity", true},
	{"gen/settings", true},
	{"gen/compat", true},
	{"web/ws-types/src", true},
	{"web/permissions/src", true},
	{"web/api-client/src/errors.ts", false},
	{"web/api-client/src/schema.ts", false},
	{"web/api-client/src/egg.ts", false},
	{"web/api-client/src/daemon-schema.ts", false},
	{"web/api-client/src/backup.ts", false},
	{"web/api-client/src/activity.ts", false},
	{"web/api-client/src/settings.ts", false},
}

// staged is the output's path inside the staging directory. Go outputs keep
// their gen/-relative layout, which the oapi-codegen and buf configurations
// also use.
func (o generatedOutput) staged() string {
	return stageName + "/" + strings.TrimPrefix(o.path, "gen/")
}

func (o generatedOutput) backup() string {
	return backupName + "/" + strings.ReplaceAll(o.path, "/", "_")
}

// regenerate builds a complete fresh tree before touching published output.
// root is the repository root; generate writes into the staging directory.
func regenerate(root *os.Root, generate func(*os.Root) error) (err error) {
	if _, statErr := root.Lstat(backupName); !errors.Is(statErr, fs.ErrNotExist) {
		return fmt.Errorf("previous codegen backup exists or cannot be inspected: %w", errors.Join(statErr, fs.ErrExist))
	}
	if err := root.MkdirAll("gen", 0o750); err != nil {
		return err
	}
	if err := root.Mkdir(stageName, 0o750); err != nil {
		return err
	}
	keepRecoveryFiles := false
	defer func() {
		if !keepRecoveryFiles {
			err = errors.Join(err, root.RemoveAll(stageName))
		}
	}()
	stage, err := root.OpenRoot(stageName)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, stage.Close()) }()
	if err := generate(stage); err != nil {
		return err
	}

	keepRecoveryFiles, err = publishGenerated(root, root.Rename)
	return err
}

func checkKind(info fs.FileInfo, output generatedOutput, what string) error {
	if output.dir && !info.IsDir() {
		return fmt.Errorf("%s %s is not a directory", what, output.path)
	}
	if !output.dir && !info.Mode().IsRegular() {
		return fmt.Errorf("%s %s is not a regular file", what, output.path)
	}
	return nil
}

// The rename function is injected so tests can exercise an actual publication
// failure after earlier renames have already succeeded.
func publishGenerated(root *os.Root, rename func(string, string) error) (keepRecoveryFiles bool, err error) {
	for _, output := range ownedOutputs {
		fresh, err := root.Lstat(output.staged())
		if err != nil {
			return false, err
		}
		if err := checkKind(fresh, output, "staged"); err != nil {
			return false, err
		}
		existing, err := root.Lstat(output.path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		if err == nil {
			if err := checkKind(existing, output, "output"); err != nil {
				return false, err
			}
		}
	}
	if err := root.Mkdir(backupName, 0o750); err != nil {
		return false, err
	}
	type move struct{ from, to string }
	var completed []move
	defer func() {
		if err != nil {
			var rollbackErr error
			for i := len(completed) - 1; i >= 0; i-- {
				m := completed[i]
				rollbackErr = errors.Join(rollbackErr, root.Rename(m.to, m.from))
			}
			if rollbackErr != nil {
				keepRecoveryFiles = true
				err = errors.Join(err, fmt.Errorf("rollback failed; preserve %s and %s: %w", stageName, backupName, rollbackErr))
				return
			}
		}
		err = errors.Join(err, root.RemoveAll(backupName))
	}()
	for _, output := range ownedOutputs {
		if _, statErr := root.Lstat(output.path); statErr == nil {
			m := move{output.path, output.backup()}
			if err = rename(m.from, m.to); err != nil {
				return false, err
			}
			completed = append(completed, m)
		}
		m := move{output.staged(), output.path}
		if err = rename(m.from, m.to); err != nil {
			return false, err
		}
		completed = append(completed, m)
	}
	return false, nil
}
