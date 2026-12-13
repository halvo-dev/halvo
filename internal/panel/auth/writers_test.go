package auth_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// sessionStatements are the auth/store queries that write auth.sessions
// and the functions of package auth allowed to call each (SPEC-0009 D39,
// D62): exactly two functions insert a session — establish
// (EstablishSession and its transition path) and rotateSession.
var sessionStatements = map[string][]string{
	"InsertSession": {"establish", "rotateSession"},
	// The old row of a transition or rotation.
	"DeleteSessionByID": {"establish", "rotateSession"},
	// A primary login replaces a presented session.
	"DeleteSession": {"EstablishSession"},
	// Logout ends its own session.
	"DeleteSessionOfUser": {"Logout"},
	// Reset and setup completion (D79), the recovery CLI, the recovery
	// redeem, the set-password CLI and `halvo user disable-mfa` (D27) end
	// every session of the user; an application key deleted by another
	// admin ends every session of its creator (TASK-0084, D72); a
	// confirmed email change and an account deletion end every session of
	// the user (TASK-0085, D26, D46); every auth.Admin mutation and an
	// admin deletion end every session of the target (TASK-0155, SPEC-0010
	// D9, D33, S-03).
	"DeleteUserSessions": {"ConfirmEmailChange", "DeleteKey", "DisableMfa", "Recover", "RedeemRecoveryTicket", "SetPassword", "deleteAccount", "deleteUser", "redeem", "revokeTarget"},
	// A password change, the session revocations, a key deletion and an
	// SSH key removal (TASK-0151, D42) keep only the acting session (D41,
	// D62, D72).
	"DeleteOtherUserSessions": {"ChangePassword", "DeleteKey", "DeleteSSHKey", "revokeSessions"},
	"PruneSessions":           {"Prune"},
	// TASK-0148 FT-P2: the retention clears IP and user agent only; it
	// never changes a session's state, token or expiry.
	"PruneSessionClientData": {"PruneClientData"},
	// Updates that never create or change a session's state or token:
	// the idle extension, the policy re-stamp, the legacy public ID.
	"TouchSession":       {"Authenticate"},
	"RestampSession":     {"reevaluate"},
	"SetSessionPublicID": {"listSessions"},
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test")
		}
		dir = parent
	}
}

// SPEC-0009 AC-18 (D39, D62; S-10): every statement that writes
// auth.sessions is one of sessionStatements, each is called only from its
// listed functions, exactly one statement inserts, and no other code of
// the repository writes the table.
// AC: SPEC-0009 AC-18
func TestSessionWriters(t *testing.T) {
	root := repoRoot(t)
	repo := os.DirFS(root)
	queries, err := fs.ReadFile(repo, "internal/panel/auth/store/queries.sql")
	if err != nil {
		t.Fatal(err)
	}
	writes := regexp.MustCompile(`(?i)\b(INSERT\s+INTO|UPDATE|DELETE\s+FROM)\s+auth\.sessions\b`)
	inserts := 0
	var named []string
	for _, block := range strings.Split(string(queries), "-- name: ")[1:] {
		name := strings.Fields(block)[0]
		m := writes.FindAllStringSubmatch(stripSQLComments(block), -1)
		if len(m) == 0 {
			continue
		}
		named = append(named, name)
		for _, w := range m {
			if strings.HasPrefix(strings.ToUpper(w[1]), "INSERT") {
				inserts++
				if name != "InsertSession" {
					t.Errorf("%s inserts into auth.sessions", name)
				}
			}
		}
	}
	if inserts != 1 {
		t.Errorf("%d inserts into auth.sessions, want exactly InsertSession", inserts)
	}
	var want []string
	for k := range sessionStatements {
		want = append(want, k)
	}
	sort.Strings(named)
	sort.Strings(want)
	if !slices.Equal(named, want) {
		t.Errorf("statements writing auth.sessions %v, want %v", named, want)
	}

	// Callers in package auth.
	callers := map[string]map[string]bool{}
	files, err := filepath.Glob(filepath.Join(root, "internal", "panel", "auth", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if _, tracked := sessionStatements[sel.Sel.Name]; tracked {
					if callers[sel.Sel.Name] == nil {
						callers[sel.Sel.Name] = map[string]bool{}
					}
					callers[sel.Sel.Name][fn.Name.Name] = true
				}
				return true
			})
		}
	}
	for stmt, allowed := range sessionStatements {
		var got []string
		for fn := range callers[stmt] {
			got = append(got, fn)
		}
		sort.Strings(got)
		exp := slices.Clone(allowed)
		sort.Strings(exp)
		if !slices.Equal(got, exp) {
			t.Errorf("%s is called from %v, want exactly %v", stmt, got, exp)
		}
	}

	// Nothing else in the repository writes auth.sessions (migrations and
	// tests aside): no other module, no hand-written SQL.
	err = fs.WalkDir(repo, ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch rel {
			case ".git", "node_modules", "web", "docs", "specs", "tasks", "internal/panel/migrations":
				return fs.SkipDir
			}
			return nil
		}
		isGo, isSQL := strings.HasSuffix(rel, ".go"), strings.HasSuffix(rel, ".sql")
		if strings.HasSuffix(rel, "_test.go") || (!isGo && !isSQL) {
			return nil
		}
		switch rel {
		case "internal/panel/auth/store/queries.sql", "internal/panel/auth/store/queries.sql.go":
			return nil
		}
		b, err := fs.ReadFile(repo, rel)
		if err != nil {
			return err
		}
		code := stripSQLComments(string(b))
		if isGo {
			code = goStrings(t, rel, b)
			// Review L4: package auth is the only caller of the auth
			// store's session statements; another package (auth/http, an
			// admin or module package) calling them would create or end
			// sessions outside EstablishSession and rotateSession.
			if path.Dir(rel) != "internal/panel/auth" {
				for _, call := range storeSessionCalls(t, rel, b) {
					t.Errorf("%s calls the auth store's %s outside package auth", rel, call)
				}
			}
		}
		if writes.MatchString(code) {
			t.Errorf("%s writes auth.sessions outside the auth store", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// authStore is the import path of the auth store.
const authStore = "github.com/halvo/halvo/internal/panel/auth/store"

// storeSessionCalls returns the session statements of sessionStatements
// that a file importing the auth store calls.
func storeSessionCalls(t *testing.T, name string, src []byte) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	imported := false
	for _, imp := range f.Imports {
		imported = imported || strings.Trim(imp.Path.Value, `"`) == authStore
	}
	if !imported {
		return nil
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if _, tracked := sessionStatements[sel.Sel.Name]; tracked {
					out = append(out, sel.Sel.Name)
				}
			}
		}
		return true
	})
	return out
}

// The cross-package scan finds a session insert through the store from
// another package (review L4).
func TestStoreSessionCallsDetected(t *testing.T) {
	src := []byte(`package other

import (
	"context"

	"github.com/halvo/halvo/internal/panel/auth/store"
)

func sneak(ctx context.Context, q *store.Queries) {
	_, _ = q.InsertSession(ctx, store.InsertSessionParams{})
	_, _ = store.New(nil).DeleteOtherUserSessions(ctx, store.DeleteOtherUserSessionsParams{})
}
`)
	if got := storeSessionCalls(t, "other.go", src); !slices.Equal(got, []string{"InsertSession", "DeleteOtherUserSessions"}) {
		t.Fatalf("detected %v", got)
	}
	if got := storeSessionCalls(t, "other.go", []byte("package other\n\nfunc InsertSession() {}\nfunc f() { x.InsertSession() }\n")); got != nil {
		t.Fatalf("a file without the store import: %v", got)
	}
}

// stripSQLComments drops -- comments.
func stripSQLComments(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if i := strings.Index(line, "--"); i >= 0 {
			line = line[:i]
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}

// goStrings returns the string literals of a Go file (SQL lives there).
func goStrings(t *testing.T, path string, src []byte) string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	ast.Inspect(f, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			b.WriteString(lit.Value)
			b.WriteString("\n")
		}
		return true
	})
	return b.String()
}
