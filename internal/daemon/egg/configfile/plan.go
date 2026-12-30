package configfile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// PerFileTimeout bounds one file's read, evaluation and staging (§ Limits).
const PerFileTimeout = 2 * time.Second

// Target is one config file of the spec with its rendered edits. A Path with
// placeholders goes through RenderPath first.
type Target struct {
	Path   string
	Parser Parser
	Create bool
	Edits  []Edit

	template string // the Path before RenderPath
	refused  error  // why RenderPath left it
}

// messageName is how a warning or an error names a config file: a name with
// placeholders by the text of the egg (template), since the rendered path
// holds the value of a variable.
func messageName(path, template string) string {
	if template != "" {
		return template
	}
	return path
}

// fileError is the error of a config file. An error of fs has the rendered
// path as well, so an interpolated name keeps only its cause.
func fileError(path, template string, err error) error {
	var fe *fs.Error
	if template != "" && errors.As(err, &fe) {
		err = fe.Cause
	}
	return &FileError{Path: messageName(path, template), Err: err}
}

// Entry states of the config_plan journal field (D53).
const (
	StatePlanned   = "planned"
	StatePublished = "published"
)

// Entry is one journaled plan row: {path, original_sha256, result_sha256,
// mode, state}, and template for messages. Index names the staging file;
// Missing marks a file created by the plan (original_sha256 is then empty).
type Entry struct {
	Index int    `json:"index"`
	Path  string `json:"path"`
	// Template is the name before RenderPath, empty for a literal one.
	Template       string `json:"template,omitempty"`
	OriginalSHA256 string `json:"original_sha256"`
	ResultSHA256   string `json:"result_sha256"`
	Mode           uint32 `json:"mode"`
	Missing        bool   `json:"missing,omitempty"`
	State          string `json:"state"`
}

// FileError names the failing file by its validated relative path only
// (messageName); it never carries file content.
type FileError struct {
	Path string
	Err  error
}

func (e *FileError) Error() string {
	return "config file " + strconv.Quote(e.Path) + ": " + e.Err.Error()
}
func (e *FileError) Unwrap() error { return e.Err }

func digest(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func readFile(ctx context.Context, root *fs.Root, name string) ([]byte, iofs.FileMode, bool, error) {
	info, err := root.Stat(ctx, name)
	if errors.Is(err, fs.ErrNotFound) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, false, fs.ErrNotRegular
	}
	r, err := root.Open(ctx, name, MaxFileBytes)
	if err != nil {
		return nil, 0, false, err
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(io.LimitReader(r, MaxFileBytes+1))
	if err != nil {
		return nil, 0, false, err
	}
	if len(b) > MaxFileBytes {
		return nil, 0, false, fail("file too large")
	}
	return b, info.Mode().Perm(), true, nil
}

// StagingPath is the staging directory of one command (D53).
func StagingPath(stateDir, commandID string) string {
	return filepath.Join(stateDir, "config-staging", commandID)
}

// Plan reads every file once through fs, evaluates its edits against that
// snapshot and stages each changed result in stagingDir/<index> (0600,
// fsync). It returns the journal rows of the changed files, all planned;
// nothing is written to the volume. Missing files are planned only with
// create. Any previous staging directory is discarded first.
func Plan(ctx context.Context, root *fs.Root, stagingDir string, files []Target) ([]Entry, error) {
	return PlanWarn(ctx, root, stagingDir, files, nil)
}

// Warning is a file of a Lenient parser whose patch was refused (SPEC-0014
// D46) or a file whose interpolated name was (path.go): the file is left
// unchanged and the start log reports Code with the validated relative path
// (messageName) and, for a refused edit, its key path. It never carries file
// content or the value of a placeholder.
type Warning struct {
	Path string
	Key  string
	Code string
	// Denied: the interpolated name is on the file denylist (RefuseDenied).
	Denied bool
}

// PlanWarn is Plan with the D46/D75 rule for the ini, xml and toml
// editors: with a non-nil warn, a refusal (ErrPatch) or the 2 s per-file
// limit of a Lenient parser's file leaves that file unplanned and is
// reported through warn, and so does a refused interpolated name for every
// parser, also one that names something else than a file (noFile); the other
// files are planned as usual. The config deadline (ctx) and every other fs
// refusal still fail the plan, and with a nil warn every refusal does (Plan).
func PlanWarn(ctx context.Context, root *fs.Root, stagingDir string, files []Target, warn func(Warning)) ([]Entry, error) {
	if err := Discard(stagingDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(stagingDir, 0700); err != nil {
		return nil, err
	}
	var plan []Entry
	refused := refusedNames(files)
	for i, f := range files {
		if refused[i] != nil {
			if warn == nil {
				return nil, fileError(f.Path, f.template, refused[i])
			}
			warn(Warning{Path: f.template, Code: CodeFailed, Denied: errors.Is(refused[i], errDenied)})
			continue
		}
		entry, changed, err := planOne(ctx, root, stagingDir, i, f)
		if err != nil && warn != nil && (softFailure(ctx, f.Parser, err) || f.template != "" && noFile(err)) {
			w := Warning{Path: messageName(f.Path, f.template), Code: CodeFailed}
			var ke *KeyError
			if errors.As(err, &ke) {
				w.Key = ke.Key
			}
			warn(w)
			continue
		}
		if err != nil {
			return nil, fileError(f.Path, f.template, err)
		}
		if changed {
			plan = append(plan, entry)
		}
	}
	if err := syncDir(stagingDir); err != nil {
		return nil, err
	}
	return plan, nil
}

// softFailure is D75: for ini, xml and toml every refusal, the per-file time
// limit included, is a warning; the config deadline (ctx) and fs refusals
// still fail.
func softFailure(ctx context.Context, parser Parser, err error) bool {
	if !Lenient(parser) {
		return false
	}
	return errors.Is(err, ErrPatch) || (errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil)
}

// noFile reports that fs refused a path because no regular file of the server
// is there: a directory, a link, a FIFO, a socket or a device, or one of them
// where the path needs a directory. fs never follows or opens it.
func noFile(err error) bool {
	return errors.Is(err, fs.ErrNotRegular) || errors.Is(err, fs.ErrSymlinkRefused) || errors.Is(err, fs.ErrHardlinkRefused)
}

func planOne(ctx context.Context, root *fs.Root, stagingDir string, i int, f Target) (Entry, bool, error) {
	fileCtx, cancel := context.WithTimeout(ctx, PerFileTimeout)
	defer cancel()
	content, mode, exists, err := readFile(fileCtx, root, f.Path)
	if err != nil {
		return Entry{}, false, err
	}
	if !exists && !f.Create {
		return Entry{}, false, nil
	}
	result, err := Apply(fileCtx, f.Parser, content, f.Edits)
	if err != nil {
		return Entry{}, false, err
	}
	if exists && bytes.Equal(result, content) {
		return Entry{}, false, nil
	}
	e := Entry{Index: i, Path: f.Path, Template: f.template, ResultSHA256: digest(result), Mode: uint32(mode), Missing: !exists, State: StatePlanned}
	if exists {
		e.OriginalSHA256 = digest(content)
	}
	if err = writeStaging(filepath.Join(stagingDir, strconv.Itoa(i)), result); err != nil {
		return Entry{}, false, err
	}
	return e, true, nil
}

func writeStaging(name string, b []byte) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|os.O_EXCL, 0600) //nolint:gosec // daemon staging path: <state-dir>/config-staging/<command_id>/<index>
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // daemon staging directory
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// Publish writes every planned entry exactly from its staging file through
// fs.WriteFile and reports each publication through published, which the
// caller journals before the next file. Conditions are never evaluated again
// (D53): a published entry is skipped; a planned entry whose current content
// already has the result digest is only marked published.
func Publish(ctx context.Context, root *fs.Root, stagingDir string, plan []Entry, published func(i int) error) error {
	for i := range plan {
		e := &plan[i]
		if e.State == StatePublished {
			continue
		}
		if err := publishOne(ctx, root, stagingDir, e); err != nil {
			return fileError(e.Path, e.Template, err)
		}
		e.State = StatePublished
		if err := published(i); err != nil {
			return err
		}
	}
	return nil
}

func publishOne(ctx context.Context, root *fs.Root, stagingDir string, e *Entry) error {
	fileCtx, cancel := context.WithTimeout(ctx, PerFileTimeout)
	defer cancel()
	current, _, exists, err := readFile(fileCtx, root, e.Path)
	if err != nil {
		return err
	}
	if exists && digest(current) == e.ResultSHA256 {
		return nil
	}
	staged, err := os.ReadFile(filepath.Join(stagingDir, strconv.Itoa(e.Index))) //nolint:gosec // daemon staging file
	if err != nil {
		return err
	}
	if digest(staged) != e.ResultSHA256 {
		return fail("staging file does not match the plan")
	}
	if !exists {
		if dir := path.Dir(e.Path); dir != "." {
			if err = root.MkdirAll(fileCtx, dir, 0); err != nil {
				return err
			}
		}
	}
	return root.WriteFile(fileCtx, e.Path, bytes.NewReader(staged), int64(len(staged)), iofs.FileMode(e.Mode).Perm())
}

// Discard removes a command's staging directory (on re-plan and at done).
func Discard(stagingDir string) error {
	err := os.RemoveAll(stagingDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
