//go:build linux || darwin

package archive

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// stagingTree creates a staging directory with n files in 100 directories.
// The first entries go through fs; the bulk is written directly (a fixture
// standing in for an extraction, without one fsync per file).
func stagingTree(t *testing.T, e *env, name string, n int) fs.TempRecord {
	t.Helper()
	ctx := context.Background()
	rec, err := e.root.CreateStaging(ctx, name)
	must(t, err)
	base := filepath.Join(e.area, rec.Name)
	for i := 0; i < n; i++ {
		d := fmt.Sprintf("d%02d", i%100)
		if i < 100 {
			must(t, e.root.StagingMkdirAll(ctx, rec, d, 0))
		}
		file := fmt.Sprintf("%s/f%05d", d, i)
		if i < 10 {
			must(t, e.root.StagingCreate(ctx, rec, file, strings.NewReader(""), 0, 0))
			continue
		}
		must(t, os.WriteFile(filepath.Join(base, file), nil, 0600))
	}
	return rec
}

func (e *env) stagingExists(rec fs.TempRecord) bool {
	_, err := os.Lstat(filepath.Join(e.area, rec.Name))
	return err == nil
}

// SPEC-0003 AC-13: Cleanup of a 25 000-entry staging tree takes ≥ 3 bounded,
// identity-checked steps, also with a canceled parent context and with a
// 1 ms step deadline; done only when the entry is verified gone; a swapped
// staging directory returns ErrIdentityUnproven and is not touched.
// AC: SPEC-0003 AC-13
func TestCleanupBoundedSteps(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		name string
		ctx  context.Context
		step time.Duration
	}{
		{"plain", context.Background(), 30 * time.Second},
		{"canceled parent", canceled, 30 * time.Second},
		{"1 ms step deadline", context.Background(), time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, 0)
			rec := stagingTree(t, e, "extract-big", 25_000)
			old := stepTimeout
			stepTimeout = c.step
			defer func() { stepTimeout = old }()
			steps := 0
			for {
				steps++
				done, err := Cleanup(c.ctx, e.root, rec)
				must(t, err)
				if done {
					break
				}
				if !e.stagingExists(rec) || !e.m.has(rec.Name) {
					t.Fatal("not done, but the staging directory or its record is gone")
				}
				if steps > 2000 {
					t.Fatal("cleanup does not progress")
				}
			}
			if steps < 3 {
				t.Fatalf("%d steps for 25 100 entries with a 10 000-visit bound", steps)
			}
			if e.stagingExists(rec) || e.m.has(rec.Name) {
				t.Fatal("done, but not gone")
			}
			t.Logf("%d steps", steps)
		})
	}
}

func TestCleanupSwappedStaging(t *testing.T) {
	e := newEnv(t, 0)
	rec := stagingTree(t, e, "extract-swap", 10)
	area := e.area
	must(t, os.Rename(filepath.Join(area, rec.Name), filepath.Join(area, "original")))
	must(t, os.Mkdir(filepath.Join(area, rec.Name), 0700))
	must(t, os.WriteFile(filepath.Join(area, rec.Name, "tenant"), []byte("keep"), 0600))
	done, err := Cleanup(context.Background(), e.root, rec)
	if done || !errors.Is(err, fs.ErrIdentityUnproven) {
		t.Fatalf("swapped staging: done=%v err=%v", done, err)
	}
	if _, err := os.Stat(filepath.Join(area, rec.Name, "tenant")); err != nil || !e.m.has(rec.Name) {
		t.Fatal("swapped staging touched or record dropped")
	}
	if entries, err := os.ReadDir(filepath.Join(area, "original")); err != nil || len(entries) != 10 {
		t.Fatal("original staging changed")
	}
}

// S-12 / T-C09: archive and sftp touch files only through internal/daemon/fs:
// no package file imports os, filepath, syscall, unix or similar.
func TestOnlyFSTouchesFiles(t *testing.T) {
	denied := map[string]bool{
		"os": true, "os/exec": true, "os/signal": true, "io/ioutil": true, "path/filepath": true,
		"syscall": true, "unsafe": true, "plugin": true, "golang.org/x/sys/unix": true,
	}
	for _, dir := range []string{".", "../sftp"} {
		entries, err := os.ReadDir(dir)
		must(t, err)
		files := 0
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			files++
			f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, e.Name()), nil, parser.ImportsOnly)
			must(t, err)
			for _, imp := range f.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				if denied[p] {
					t.Errorf("%s/%s imports %s", dir, e.Name(), p)
				}
			}
		}
		if files == 0 {
			t.Errorf("%s: no package files checked", dir)
		}
	}
}
