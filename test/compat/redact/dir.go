package redact

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// LogName is the redaction log Dir writes next to the fixtures of a dialect.
const LogName = "REDACTION.json"

// FileLog counts per rule what was replaced in one file.
type FileLog map[string]map[string]int

// Dir redacts every fixture below src into dst and writes the log. src must
// never leave the machine it was recorded on.
func Dir(src, dst string) (FileLog, error) {
	log := FileLog{}
	err := each(src, func(rel string, data []byte) error {
		v, err := Decode(data)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		v, found := Value(v)
		for _, f := range found {
			if log[rel] == nil {
				log[rel] = map[string]int{}
			}
			log[rel][f.Rule]++
		}
		out, err := Encode(v)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		left, err := Check(out)
		if err != nil {
			return err
		}
		if len(left) > 0 {
			return fmt.Errorf("%s: still has %d finding(s) after the redaction, first: %s at %s",
				rel, len(left), left[0].Rule, left[0].Path)
		}
		return write(filepath.Join(dst, rel), out)
	})
	if err != nil {
		return nil, err
	}
	out, err := Encode(log)
	if err != nil {
		return nil, err
	}
	return log, write(filepath.Join(dst, LogName), out)
}

// CheckDir returns one problem per value that must not be in a committed
// fixture. A directory without a fixture is a problem too.
func CheckDir(dir string) ([]string, error) {
	var problems []string
	n := 0
	err := each(dir, func(rel string, data []byte) error {
		n++
		found, err := Check(data)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		for _, f := range found {
			problems = append(problems, fmt.Sprintf("%s: %s at %s", rel, f.Rule, f.Path))
		}
		return nil
	})
	if err == nil && n == 0 {
		err = errors.New("no fixture below " + dir)
	}
	return problems, err
}

func each(dir string, f func(rel string, data []byte) error) error {
	fsys := os.DirFS(dir)
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".json") || d.Name() == LogName {
			return err
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		return f(path, data)
	})
	if err != nil {
		return fmt.Errorf("fixtures: %w", err)
	}
	return nil
}

func write(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("write fixture: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write fixture: %w", err)
	}
	return nil
}
