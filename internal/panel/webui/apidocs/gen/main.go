// Command gen writes the document behind the panel's API documentation page
// (internal/panel/webui/apidocs/openapi.json) from the contract: an OpenAPI
// document with the operations an API key can call, and nothing else. The web
// app loads it as a chunk of its own when somebody opens the page.
//
// Task: TASK-0591 AC-02
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

const (
	contractFile = "contracts/openapi/panel.yaml"
	accessFile   = "contracts/access.yaml"
	stubDir      = "internal/panel/httpapi"
	outputFile   = "internal/panel/webui/apidocs/openapi.json"
)

// sessionOnly are the operations of a class for keys that refuse every key
// all the same: they need a session in sudo mode, which a key never has.
// TestSessionOnlyFollowsTheCode finds them in the panel's code.
var sessionOnly = []string{"resetAdminUserMfa", "startNodeUpdates", "startPanelUpdate"}

// extensions are the x- fields a reader with a key needs; the others steer
// the panel's own code.
var extensions = []string{"x-halvo-access", "x-halvo-errors", "x-halvo-permission", "x-halvo-permission-by-field"}

var methods = []string{"delete", "get", "head", "patch", "post", "put"}

type object = map[string]any

func main() {
	root := "."
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
	if err := run(root); err != nil {
		fmt.Fprintln(os.Stderr, "apidocs:", err)
		os.Exit(1)
	}
}

func run(root string) error {
	doc, err := generate(root)
	if err != nil {
		return err
	}
	repository, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	// The file exists and keeps its mode.
	return errors.Join(repository.WriteFile(outputFile, doc, 0o600), repository.Close())
}

func generate(root string) ([]byte, error) {
	repository := os.DirFS(root)
	contract, err := fs.ReadFile(repository, contractFile)
	if err != nil {
		return nil, err
	}
	access, err := fs.ReadFile(repository, accessFile)
	if err != nil {
		return nil, err
	}
	stubs, err := notImplemented(filepath.Join(root, stubDir))
	if err != nil {
		return nil, err
	}
	return build(contract, access, append(stubs, sessionOnly...))
}

// notImplemented returns the operations every panel of this version answers
// with 501, the methods of a type wowStubs, if there is one: documenting them
// would promise something that does not work. They come from the code, so an
// operation is documented with the change that implements it.
func notImplemented(dir string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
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
	return ids, nil
}

// build reduces the contract to the operations a key can call, less the ones
// to leave out, and the components they use.
func build(contract, access []byte, without []string) ([]byte, error) {
	var doc object
	if err := yaml.Unmarshal(contract, &doc); err != nil {
		return nil, fmt.Errorf("contract: %w", err)
	}
	classes, err := keyClasses(access)
	if err != nil {
		return nil, err
	}
	paths, _ := doc["paths"].(object)
	components, _ := doc["components"].(object)
	if len(paths) == 0 || len(components) == 0 {
		return nil, errors.New("contract: no paths or no components")
	}
	text := prose{contractNames(doc)}
	kept := object{}
	for path, item := range paths {
		if out := text.pathItem(item, classes, without); out != nil {
			kept[path] = out
		}
	}
	used, err := text.reachable(kept, components)
	if err != nil {
		return nil, err
	}
	schemes, _ := components["securitySchemes"].(object)
	bearer, ok := schemes["apiKeyBearer"]
	if !ok {
		return nil, errors.New("contract: no security scheme apiKeyBearer")
	}
	used["securitySchemes"] = object{"apiKeyBearer": text.stripped(bearer)}
	return encode(object{"openapi": doc["openapi"], "info": doc["info"], "paths": kept, "components": used})
}

// keyClasses returns the access classes that let a kind of API key through.
// Routes that ignore credentials altogether are no use of a key.
func keyClasses(access []byte) (map[string]bool, error) {
	var matrix struct {
		Classes []struct {
			Class string            `yaml:"class"`
			Cells map[string]string `yaml:"cells"`
		} `yaml:"classes"`
	}
	if err := yaml.Unmarshal(access, &matrix); err != nil {
		return nil, fmt.Errorf("access matrix: %w", err)
	}
	classes := map[string]bool{}
	for _, c := range matrix.Classes {
		key := c.Cells["account_key"] == "allow" || c.Cells["application_key"] == "allow"
		if key && c.Cells["no_session"] != "allow" {
			classes[c.Class] = true
		}
	}
	if len(classes) == 0 {
		return nil, errors.New("access matrix: no class for API keys")
	}
	return classes, nil
}

// pathItem keeps the operations of a path that accept a key and are not in
// without, or nil.
func (p prose) pathItem(item any, classes map[string]bool, without []string) object {
	in, _ := item.(object)
	out := object{}
	for _, method := range methods {
		op, _ := in[method].(object)
		id, _ := op["operationId"].(string)
		class, _ := op["x-halvo-access"].(string)
		if op == nil || !classes[class] || !takesKey(op) || slices.Contains(without, id) {
			continue
		}
		kept, _ := p.stripped(op).(object)
		kept["security"] = []any{object{"apiKeyBearer": []any{}}}
		out[method] = kept
	}
	if len(out) == 0 {
		return nil
	}
	if shared, ok := in["parameters"]; ok {
		out["parameters"] = p.stripped(shared)
	}
	return out
}

// stripped copies a node without the extensions that are about generated code
// and without references to documents a reader does not have.
func (p prose) stripped(node any) any {
	switch v := node.(type) {
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = p.stripped(child)
		}
		return out
	case object:
		out := object{}
		for name, child := range v {
			text, isText := child.(string)
			switch {
			case isText && (name == "description" || name == "summary"):
				if text = p.clean(text); text != "" {
					out[name] = text
				}
			case name == "x-halvo-errors":
				out[name] = p.stripped(withoutNotImplemented(child))
			case !strings.HasPrefix(name, "x-") || slices.Contains(extensions, name):
				out[name] = p.stripped(child)
			}
		}
		return out
	}
	return node
}

// withoutNotImplemented drops the code of an operation nobody has built yet:
// the document has none of these (notImplemented).
func withoutNotImplemented(codes any) any {
	list, _ := codes.([]any)
	return slices.DeleteFunc(slices.Clone(list), func(code any) bool { return code == "not_implemented" })
}

func takesKey(op object) bool {
	schemes, _ := op["security"].([]any)
	return slices.ContainsFunc(schemes, func(scheme any) bool {
		_, ok := scheme.(object)["apiKeyBearer"]
		return ok
	})
}

// reachable returns the components the kept operations refer to, directly or
// through other components.
func (p prose) reachable(paths, components object) (object, error) {
	used := object{}
	var visit func(node any) error
	visit = func(node any) error {
		switch v := node.(type) {
		case []any:
			for _, child := range v {
				if err := visit(child); err != nil {
					return err
				}
			}
		case object:
			if ref, ok := v["$ref"].(string); ok {
				rest, local := strings.CutPrefix(ref, "#/components/")
				kind, name, split := strings.Cut(rest, "/")
				group, _ := components[kind].(object)
				target, found := group[name]
				if !local || !split || !found {
					return fmt.Errorf("contract: unknown reference %q", ref)
				}
				seen, _ := used[kind].(object)
				if seen == nil {
					seen = object{}
					used[kind] = seen
				}
				if _, done := seen[name]; !done {
					seen[name] = p.stripped(target)
					if err := visit(target); err != nil {
						return err
					}
				}
			}
			for _, child := range v {
				if err := visit(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return used, visit(paths)
}

// encode writes one path and one component per line: small enough to ship,
// and a contract change shows as the lines it changes.
func encode(doc object) ([]byte, error) {
	var b bytes.Buffer
	var write func(value any, depth int) error
	write = func(value any, depth int) error {
		group, ok := value.(object)
		if !ok || depth == 0 {
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(value); err != nil {
				return err
			}
			b.Truncate(b.Len() - 1) // the newline of Encode
			return nil
		}
		b.WriteString("{\n")
		for i, name := range slices.Sorted(maps.Keys(group)) {
			if i > 0 {
				b.WriteString(",\n")
			}
			key, err := json.Marshal(name)
			if err != nil {
				return err
			}
			b.Write(key)
			b.WriteString(": ")
			next := depth - 1
			if name == "components" {
				next = depth // one line per component, not per kind
			}
			if err := write(group[name], next); err != nil {
				return err
			}
		}
		b.WriteString("\n}")
		return nil
	}
	if err := write(doc, 2); err != nil {
		return nil, err
	}
	b.WriteByte('\n')
	return b.Bytes(), nil
}
