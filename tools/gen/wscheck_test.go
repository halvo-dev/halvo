package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"regexp"
	"strings"
	"sync"
)

// The generated package imports only the standard library; one importer is
// shared so its export data is loaded once per test process.
var (
	stdImporterOnce sync.Once
	stdImporter     types.Importer
	stdImporterMu   sync.Mutex
)

type lockedImporter struct{}

func (lockedImporter) Import(path string) (*types.Package, error) {
	stdImporterMu.Lock()
	defer stdImporterMu.Unlock()
	return stdImporter.Import(path)
}

// typeCheckGo parses and type-checks one generated Go file; an accepted
// schema must always produce a package that compiles.
func typeCheckGo(source []byte) error {
	stdImporterOnce.Do(func() { stdImporter = importer.Default() })
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "console.go", source, parser.AllErrors|parser.ParseComments)
	if err != nil {
		return err
	}
	conf := types.Config{Importer: lockedImporter{}}
	_, err = conf.Check("github.com/halvo/halvo/gen/ws", fset, []*ast.File{file}, nil)
	return err
}

// The TS renderer emits only these line shapes. Checking every line keeps any
// schema text from leaving a string literal or a comment.
var (
	tsIdentifier = `[A-Za-z_][A-Za-z0-9_]*`
	tsLiteral    = `"(?:[^"\\]|\\.)*"`
	tsLines      = []*regexp.Regexp{
		regexp.MustCompile(`^$`),
		regexp.MustCompile(`^// [^\n]*$`),
		regexp.MustCompile(`^export type ` + tsIdentifier + ` = ` + tsLiteral + `(?: \| ` + tsLiteral + `)*;$`),
		regexp.MustCompile(`^export type (?:ClientMessage|ServerMessage) = (?:never|` + tsIdentifier + `(?: \| ` + tsIdentifier + `)*);$`),
		regexp.MustCompile(`^export const ` + tsIdentifier + ` = (?:-?[0-9]+|` + tsLiteral + `);$`),
		regexp.MustCompile(`^export interface ` + tsIdentifier + ` \{$`),
		regexp.MustCompile(`^  type: ` + tsLiteral + `;$`),
		regexp.MustCompile(`^  [a-z][a-z0-9_]*: (?:string|number|` + tsIdentifier + `)(?:\[\])?;$`),
		// An optional object property (SPEC-0013 D35, TASK-0510).
		regexp.MustCompile(`^  [a-z][a-z0-9_]*\?: ` + tsIdentifier + `;$`),
		regexp.MustCompile(`^\}$`),
	}
	tsStringLiteral = regexp.MustCompile(tsLiteral)
)

// checkTS verifies the line grammar, that every string literal is a valid
// JSON (and so TS) string, that braces balance, and that the unions name
// exactly the declared interfaces.
func checkTS(source []byte, schema *wsSchema) error {
	depth := 0
	for i, line := range strings.Split(string(source), "\n") {
		if doc, ok := strings.CutPrefix(strings.TrimPrefix(line, "  "), "/** "); ok {
			if inner, closed := strings.CutSuffix(doc, " */"); !closed || strings.Contains(inner, "*/") {
				return fmt.Errorf("TS line %d: doc comment escapes its block: %q", i+1, line)
			}
			continue
		}
		matched := false
		for _, shape := range tsLines {
			if shape.MatchString(line) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("TS line %d has an unexpected shape: %q", i+1, line)
		}
		if !strings.HasPrefix(line, "//") {
			for _, literal := range tsStringLiteral.FindAllString(line, -1) {
				var decoded string
				if err := json.Unmarshal([]byte(literal), &decoded); err != nil {
					return fmt.Errorf("TS line %d: invalid string literal %s", i+1, literal)
				}
			}
		}
		switch {
		case strings.HasSuffix(line, "{"):
			depth++
		case line == "}":
			depth--
		}
		if depth < 0 || depth > 1 {
			return fmt.Errorf("TS line %d: unbalanced braces", i+1)
		}
	}
	if depth != 0 {
		return fmt.Errorf("TS braces are unbalanced")
	}
	var clients, servers []string
	for _, variant := range schema.Variants {
		if !strings.Contains(string(source), "export interface "+variant.Title+" {\n  type: "+tsString(variant.Type)+";\n") {
			return fmt.Errorf("TS lacks interface %s", variant.Title)
		}
		for _, field := range variant.Fields {
			if field.Object == nil {
				continue
			}
			object := field.objectVariant(variant).Title
			if !strings.Contains(string(source), "export interface "+object+" {\n") || !strings.Contains(string(source), "  "+field.Name+"?: "+object+";\n") {
				return fmt.Errorf("TS lacks the optional object %s of %s", object, variant.Title)
			}
		}
		if variant.Client {
			clients = append(clients, variant.Title)
		} else {
			servers = append(servers, variant.Title)
		}
	}
	for name, members := range map[string][]string{"ClientMessage": clients, "ServerMessage": servers} {
		union := "never"
		if len(members) > 0 {
			union = strings.Join(members, " | ")
		}
		if !strings.Contains(string(source), "export type "+name+" = "+union+";\n") {
			return fmt.Errorf("TS union %s does not list exactly its variants", name)
		}
	}
	return nil
}
