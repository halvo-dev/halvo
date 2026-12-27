package main

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
)

const repository = "../../../../.."

type operation struct {
	OperationID string                `json:"operationId"`
	Access      string                `json:"x-halvo-access"`
	Security    []map[string][]string `json:"security"`
}

type document struct {
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components map[string]map[string]json.RawMessage `json:"components"`
}

func operations(t *testing.T, doc []byte) (document, map[string]operation) {
	t.Helper()
	var d document
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	byID := map[string]operation{}
	for path, item := range d.Paths {
		for method, raw := range item {
			if method == "parameters" {
				continue
			}
			var op operation
			if err := json.Unmarshal(raw, &op); err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
			byID[op.OperationID] = op
		}
	}
	return d, byID
}

// The committed document is the one the contract gives now.
//
// Task: TASK-0591 AC-02
func TestDocumentIsCurrent(t *testing.T) {
	t.Parallel()
	want, err := generate(repository)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(repository, outputFile))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is stale; run go generate ./internal/panel", outputFile)
	}
}

// Exactly the operations a key can call: every operation of the two classes
// for keys, less those that answer every key with a refusal or with 501.
//
// Task: TASK-0591 AC-02
func TestOperationsForKeysOnly(t *testing.T) {
	t.Parallel()
	doc, err := generate(repository)
	if err != nil {
		t.Fatal(err)
	}
	d, got := operations(t, doc)
	stubs := stubbed(t)
	allows := func(class permissions.RouteClass, credential permissions.Credential) bool {
		access, ok := permissions.ClassAccess(class, credential)
		return ok && access == permissions.AccessAllow
	}
	routes := map[string]bool{}
	for _, rule := range permissions.Rules() {
		class, ok := permissions.OperationClass(rule.OperationID)
		if !ok {
			t.Fatalf("%s has no class", rule.OperationID)
		}
		key := allows(class, permissions.CredentialAccountKey) || allows(class, permissions.CredentialApplicationKey)
		want := key && class != permissions.ClassPublic &&
			!slices.Contains(stubs, rule.OperationID) && !slices.Contains(sessionOnly, rule.OperationID)
		op, listed := got[rule.OperationID]
		if listed != want {
			t.Errorf("%s (%s): listed %v, want %v", rule.OperationID, class, listed, want)
		}
		if listed && (len(op.Security) != 1 || op.Security[0]["apiKeyBearer"] == nil) {
			t.Errorf("%s: security %v", rule.OperationID, op.Security)
		}
		routes[rule.OperationID] = true // an operation has one rule per value of a field that decides
	}
	for id := range got {
		if !routes[id] {
			t.Errorf("%s has no route", id)
		}
	}
	if n := len(d.Components["securitySchemes"]); n != 1 {
		t.Errorf("%d security schemes", n)
	}
	for _, part := range []string{"x-go-type", "x-enum-varnames", "x-halvo-transfer", "LoginRequest", "halvo_session"} {
		if bytes.Contains(doc, []byte(`"`+part)) {
			t.Errorf("the document has %q", part)
		}
	}
}

// Every reference of the document resolves inside it.
//
// Task: TASK-0591 AC-02
func TestReferencesResolve(t *testing.T) {
	t.Parallel()
	doc, err := generate(repository)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := operations(t, doc)
	const prefix = `"$ref":"#/components/`
	rest := string(doc)
	n := 0
	for {
		_, after, ok := strings.Cut(rest, prefix)
		if !ok {
			break
		}
		ref, tail, _ := strings.Cut(after, `"`)
		kind, name, _ := strings.Cut(ref, "/")
		if d.Components[kind][name] == nil {
			t.Errorf("unknown reference %s", ref)
		}
		rest, n = tail, n+1
	}
	if n == 0 {
		t.Fatal("no reference found")
	}
}

// stubbed finds the operations that answer 501 by the text of the handlers,
// not by the way the generator reads them.
func stubbed(t *testing.T) []string {
	t.Helper()
	source := os.DirFS(repository)
	files, err := fs.Glob(source, "internal/panel/httpapi/*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := regexp.MustCompile(`(?m)^func \(\w+ \*\w+\) ([A-Z]\w*)\(.*\{\n\t\w+\.notImplemented\(w, r\)\n\}`)
	var ids []string
	for _, file := range files {
		text, err := fs.ReadFile(source, file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range calls.FindAllSubmatch(text, -1) {
			name := string(match[1])
			ids = append(ids, strings.ToLower(name[:1])+name[1:])
		}
	}
	return ids
}

// The list of the operations that refuse every key follows the code.
//
// Task: TASK-0591 AC-02
func TestSessionOnlyFollowsTheCode(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(repository, "internal/panel/auth/http/apikeys.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var refused []string
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || spec.Names[0].Name != "sessionOnlyOperations" {
			return true
		}
		for _, element := range spec.Values[0].(*ast.CompositeLit).Elts {
			id, err := strconv.Unquote(element.(*ast.KeyValueExpr).Key.(*ast.BasicLit).Value)
			if err != nil {
				t.Fatal(err)
			}
			refused = append(refused, id)
		}
		return false
	})
	if !slices.Equal(refused, sessionOnly) {
		t.Errorf("operations that refuse keys: %v, listed %v", refused, sessionOnly)
	}
}

func TestBrokenContract(t *testing.T) {
	t.Parallel()
	access := `{classes: [{class: client, cells: {no_session: deny, account_key: allow}}]}`
	op := `{get: {operationId: a, x-halvo-access: client, security: [{apiKeyBearer: []}], responses: {default: {$ref: "#/components/%"}}}}`
	for name, in := range map[string][2]string{
		"no paths":          {`{components: {schemas: {}}}`, access},
		"unknown reference": {`{paths: {/a: ` + op + `}, components: {responses: {}, securitySchemes: {apiKeyBearer: {}}}}`, access},
		"no scheme":         {`{paths: {/a: {}}, components: {schemas: {}}}`, access},
		"no key class":      {`{paths: {/a: {}}, components: {schemas: {}}}`, `{classes: []}`},
		"no YAML":           {`{`, access},
	} {
		if _, err := build([]byte(in[0]), []byte(in[1]), nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
