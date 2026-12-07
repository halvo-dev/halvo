// Package dockerconfig implements `halvod setup-docker` (SPEC-0004 § 5, D11,
// ADR-0035): it adds only the requested keys to /etc/docker/daemon.json,
// keeps every other key, refuses any conflict, writes only with
// --fresh-install (atomically) and never restarts Docker.
package dockerconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"syscall"

	"github.com/halvo/halvo/internal/shared/atomicfile"

	"github.com/halvo/halvo/internal/daemon/resources"
	"golang.org/x/sys/unix"
)

// Exit codes of setup-docker.
const (
	ExitOK       = 0
	ExitBadFile  = 2
	ExitConflict = 3
)

// ErrConflict is a requested key present with another value.
var ErrConflict = errors.New("dockerconfig: a requested key has another value")

// ErrBadFile is a daemon.json that is not a bounded JSON object without
// duplicate keys.
var ErrBadFile = errors.New("dockerconfig: daemon.json is not a JSON object without duplicate keys")

// Key is one requested key with its JSON value.
type Key struct {
	Name  string
	Value any
}

// Plan merges the requested keys into the existing file (nil = missing):
// absent → added; same value → kept; another value → ErrConflict. The other
// keys keep their raw values.
func Plan(existing []byte, keys []Key) ([]byte, bool, error) {
	current := map[string]json.RawMessage{}
	if existing != nil {
		parsed, err := resources.ParseDaemonJSON(existing)
		if err != nil {
			return nil, false, ErrBadFile
		}
		current = parsed
	}
	changed := false
	for _, k := range keys {
		want, err := json.Marshal(k.Value)
		if err != nil {
			return nil, false, err
		}
		if raw, ok := current[k.Name]; ok {
			var have, wanted any
			if json.Unmarshal(raw, &have) != nil || json.Unmarshal(want, &wanted) != nil || fmt.Sprint(have) != fmt.Sprint(wanted) {
				return nil, false, fmt.Errorf("%w: %s", ErrConflict, k.Name)
			}
			continue
		}
		current[k.Name] = want
		changed = true
	}
	names := make([]string, 0, len(current))
	for n := range current {
		names = append(names, n)
	}
	sort.Strings(names)
	var b bytes.Buffer
	b.WriteString("{\n")
	for i, n := range names {
		name, _ := json.Marshal(n)
		var value bytes.Buffer
		if err := json.Indent(&value, current[n], "  ", "  "); err != nil {
			return nil, false, ErrBadFile
		}
		fmt.Fprintf(&b, "  %s: %s", name, value.Bytes())
		if i < len(names)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString("}\n")
	return b.Bytes(), changed, nil
}

// Read reads the file bounded; a missing file returns nil, nil.
// A symlink at path is refused (ErrBadFile): it is neither followed nor
// replaced.
func Read(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if errors.Is(err, unix.ELOOP) {
		return nil, ErrBadFile
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, ErrBadFile
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, resources.MaxDaemonJSON+1))
	if err != nil {
		return nil, err
	}
	if len(b) > resources.MaxDaemonJSON {
		return nil, ErrBadFile
	}
	return b, nil
}

// Write replaces path atomically: temp file in the same directory, fsync,
// rename, fsync of the directory. An existing file keeps its mode and owner;
// a new one is 0600 root (dockerd runs as root). A symlink at path is
// refused, never followed or replaced.
func Write(path string, content []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // /etc/docker is world-readable
		return err
	}
	mode, uid, gid := os.FileMode(0o600), -1, -1
	switch st, err := os.Lstat(path); {
	case err == nil && st.Mode()&os.ModeSymlink != 0:
		return ErrBadFile
	case err == nil && !st.Mode().IsRegular():
		return ErrBadFile
	case err == nil:
		mode = st.Mode().Perm()
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			uid, gid = int(sys.Uid), int(sys.Gid)
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	o := atomicfile.Options{Perm: mode}
	if uid >= 0 {
		o.Owner = &atomicfile.Owner{UID: uid, GID: gid}
	}
	return atomicfile.WriteFile(path, content, o)
}

// Run is the command: it prints the planned result; with fresh it writes.
// It returns the exit code of § 5 and never touches Docker itself.
func Run(path string, keys []Key, fresh bool, out io.Writer) int {
	existing, err := Read(path)
	if err != nil {
		_, _ = fmt.Fprintln(out, "halvod setup-docker: cannot read", path+":", err)
		return ExitBadFile
	}
	planned, changed, err := Plan(existing, keys)
	switch {
	case errors.Is(err, ErrConflict):
		_, _ = fmt.Fprintln(out, "halvod setup-docker:", err, "— nothing written; this Docker is configured differently")
		return ExitConflict
	case err != nil:
		_, _ = fmt.Fprintln(out, "halvod setup-docker:", err, "— nothing written")
		return ExitBadFile
	}
	if !fresh {
		_, _ = fmt.Fprintf(out, "planned %s (not written; pass --fresh-install on a freshly installed Docker):\n%s", path, planned)
		return ExitOK
	}
	if !changed && existing != nil {
		_, _ = fmt.Fprintln(out, path, "already holds the requested keys")
		return ExitOK
	}
	if err = Write(path, planned); err != nil {
		_, _ = fmt.Fprintln(out, "halvod setup-docker: write failed:", err)
		return ExitBadFile
	}
	_, _ = fmt.Fprintln(out, "wrote", path, "— restart Docker before its first containers start (setup-docker never restarts it)")
	return ExitOK
}
