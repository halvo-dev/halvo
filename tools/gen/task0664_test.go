package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// saysNotBuilt finds the sentence of an operation nobody has built yet.
var saysNotBuilt = regexp.MustCompile(`(?i)\b501\b|\bnot_implemented\b|\buntil implemented\b`)

// panelStubs returns the operations every panel of this version answers with
// 501: the methods of wowStubs in the panel's code.
func panelStubs(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("../../internal/panel/httpapi/*.go")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !fn.Name.IsExported() {
				continue
			}
			pointer, _ := fn.Recv.List[0].Type.(*ast.StarExpr)
			if pointer == nil {
				continue
			}
			if receiver, _ := pointer.X.(*ast.Ident); receiver != nil && receiver.Name == "wowStubs" {
				ids = append(ids, strings.ToLower(fn.Name.Name[:1])+fn.Name.Name[1:])
			}
		}
	}
	return ids
}

// An operation says that it answers 501 exactly while it is a stub: whoever
// builds one also corrects its text. The daemon has no stub.
//
// Task: TASK-0664 AC-01
func TestTASK0664TextsNameTheStubsThatAreLeft(t *testing.T) {
	for _, contract := range []struct {
		file  string
		stubs []string
	}{
		{"contracts/openapi/panel.yaml", panelStubs(t)},
		{daemonOpenAPI, nil},
	} {
		seen := map[string]bool{}
		paths := lookup(loadPanel(t, contract.file), "paths")
		for i := 1; i < len(paths.Content); i += 2 {
			item := paths.Content[i]
			for j := 1; j < len(item.Content); j += 2 {
				id, _ := stringValue(lookup(item.Content[j], "operationId"))
				if id == "" {
					continue
				}
				seen[id] = true
				description, _ := stringValue(lookup(item.Content[j], "description"))
				says, stub := saysNotBuilt.MatchString(description), slices.Contains(contract.stubs, id)
				switch {
				case says && !stub:
					t.Errorf("%s: %s is built, but its description says that it answers 501", contract.file, id)
				case stub && !says:
					t.Errorf("%s: %s is a stub, but its description does not say so", contract.file, id)
				}
			}
		}
		if len(seen) == 0 {
			t.Errorf("%s: no operations", contract.file)
		}
		for _, id := range contract.stubs {
			if !seen[id] {
				t.Errorf("%s: the stub %s is no operation of the contract", contract.file, id)
			}
		}
	}
}
