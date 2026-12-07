package admin_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// writeToForeign matches a statement that writes a table of the auth or
// authz schema.
var writeToForeign = regexp.MustCompile(`(?is)\b(insert\s+into|update|delete\s+from|truncate(\s+table)?|merge\s+into|alter\s+table|drop\s+table)\s+"?(auth|authz)"?\s*\.`)

// SPEC-0010 AC-03, D33 (seam): the admin module never writes an auth.* or
// authz.* table; user and role changes go through auth.Admin and
// authz.Roles. Its store queries, its SQL literals and its imports are
// checked: no write statement on those schemas, no import of their store
// packages.
// AC: SPEC-0010 AC-03
func TestAttackAdminWritesNoAuthTables(t *testing.T) {
	q, err := os.ReadFile(filepath.Join("store", "queries.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if m := writeToForeign.Find(q); m != nil {
		t.Errorf("admin/store/queries.sql writes a foreign table: %q", m)
	}
	if !writeToForeign.MatchString("UPDATE auth.users SET x = 1") || !writeToForeign.MatchString("insert into authz.user_roles") {
		t.Fatal("the write pattern misses a write")
	}
	forbidden := []string{"/internal/panel/auth/store", "/internal/panel/authz/store"}
	err = filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			for _, bad := range forbidden {
				if strings.HasSuffix(p, bad) {
					t.Errorf("%s imports %s", path, p)
				}
			}
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path) //nolint:gosec // a path of the walked source tree
		if err != nil {
			return err
		}
		if m := writeToForeign.Find(src); m != nil {
			t.Errorf("%s writes a foreign table: %q", path, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
