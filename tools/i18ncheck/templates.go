package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/template/parse"

	"github.com/halvo/halvo/internal/panel/i18n"
)

// templateFile is one parsed locale file of the mail templates
// (<locale>.txt.tmpl or <locale>.html.tmpl).
type templateFile struct {
	Path    string
	Text    string
	Defines map[string]*parse.Tree
}

// templateFuncs are the functions the mail templates may call
// (internal/panel/mail/templates.go); parse needs their names only.
// The text/template built-ins are listed too: parse.Parse does not know
// them.
var templateFuncs = func() map[string]any {
	stub := func() {} // parse only checks that a name is defined (non-nil)
	m := map[string]any{"button": stub}
	for _, b := range []string{"and", "call", "html", "index", "slice", "js", "len", "not", "or", "print", "printf", "println", "urlquery", "eq", "ge", "gt", "le", "lt", "ne"} {
		m[b] = stub
	}
	return m
}()

func readTemplates(path string) (templateFile, error) {
	data, err := os.ReadFile(path) //nolint:gosec // a template path of the repository
	if err != nil {
		return templateFile{}, err
	}
	trees, err := parse.Parse(filepath.Base(path), string(data), "{{", "}}", templateFuncs)
	if err != nil {
		return templateFile{}, fmt.Errorf("%s: %w", path, err)
	}
	defines := map[string]*parse.Tree{}
	for name, t := range trees {
		if name == filepath.Base(path) {
			continue // the file's top level: comments and whitespace only
		}
		defines[name] = t
	}
	return templateFile{Path: path, Text: string(data), Defines: defines}, nil
}

// placeholders are the fields ({{.ServerName}}), the invoked templates
// ({{template "button" …}}) and the called functions of one define.
func placeholders(t *parse.Tree) []string {
	set := map[string]bool{}
	var walk func(parse.Node)
	walkPipe := func(p *parse.PipeNode) {
		if p == nil {
			return
		}
		for _, c := range p.Cmds {
			for _, a := range c.Args {
				walk(a)
			}
		}
	}
	walk = func(n parse.Node) {
		switch n := n.(type) {
		case *parse.ListNode:
			if n == nil {
				return
			}
			for _, c := range n.Nodes {
				walk(c)
			}
		case *parse.ActionNode:
			walkPipe(n.Pipe)
		case *parse.FieldNode:
			set["."+strings.Join(n.Ident, ".")] = true
		case *parse.ChainNode:
			walk(n.Node)
			if len(n.Field) > 0 {
				set["."+strings.Join(n.Field, ".")] = true
			}
		case *parse.IdentifierNode:
			set[n.Ident+"()"] = true
		case *parse.PipeNode:
			walkPipe(n)
		case *parse.IfNode:
			walkPipe(n.Pipe)
			walk(n.List)
			walk(n.ElseList)
		case *parse.RangeNode:
			walkPipe(n.Pipe)
			walk(n.List)
			walk(n.ElseList)
		case *parse.WithNode:
			walkPipe(n.Pipe)
			walk(n.List)
			walk(n.ElseList)
		case *parse.TemplateNode:
			set[`template "`+n.Name+`"`] = true
			walkPipe(n.Pipe)
		}
	}
	walk(t.Root)
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// templatePath is <directory of the locale>/mail.<kind>.tmpl.
func templatePath(dir, locale, kind string) string {
	return filepath.Join(dir, i18n.Directory(locale), "mail."+kind+".tmpl")
}

// checkCommunityTemplates verifies one file of a machine-translated locale;
// one that does not exist yet is fine.
func (r *run) checkCommunityTemplates(path, kind, locale string, source templateFile) {
	f, err := readTemplates(path)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		r.add("mail-templates", r.rel(path), 0, "cannot read the %s templates of %s: %v", kind, locale, err)
		return
	}
	names := make([]string, 0, len(f.Defines))
	for name := range f.Defines {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		line := lineOf(f.Text, int(f.Defines[name].Root.Position()))
		want, ok := source.Defines[name]
		if !ok {
			r.add("mail-templates", r.rel(path), line, "define %q (%s) no longer exists in %s", name, kind, r.cfg.Locales[0])
			continue
		}
		if got, ref := placeholders(f.Defines[name]), placeholders(want); !slices.Equal(got, ref) {
			r.add("mail-templates", r.rel(path), line, "define %q uses %v in %s but %v in %s", name, got, locale, ref, r.cfg.Locales[0])
		}
	}
}

// checkTemplates verifies the mail templates (SPEC-0013 D18): every
// required template has its subject, text and HTML part in every locale,
// every define exists in every locale, and each define uses the same
// placeholders in every locale. The machine-translated locales have what is
// translated so far (the mail module fills up with English); that part has to
// fit the source locale.
func (r *run) checkTemplates() {
	dir := r.path(r.cfg.MailTemplates)
	files := map[string]map[string]templateFile{} // kind → locale → file
	for _, kind := range []string{"txt", "html"} {
		files[kind] = map[string]templateFile{}
		for _, loc := range r.cfg.Locales {
			path := templatePath(dir, loc, kind)
			f, err := readTemplates(path)
			if err != nil {
				r.add("mail-templates", r.rel(path), 0, "cannot read the %s templates of %s: %v", kind, loc, err)
				continue
			}
			files[kind][loc] = f
		}
	}
	for _, name := range r.cfg.MailTemplateNames {
		for kind, parts := range map[string][]string{"txt": {".subject", ".text"}, "html": {".html"}} {
			for _, loc := range r.cfg.Locales {
				f, ok := files[kind][loc]
				if !ok {
					continue
				}
				for _, part := range parts {
					if _, ok := f.Defines[name+part]; !ok {
						r.add("mail-templates", r.rel(f.Path), 0, "template %s%s is missing in %s", name, part, loc)
					}
				}
			}
		}
	}
	for kind, byLocale := range files {
		names := map[string]bool{}
		for _, f := range byLocale {
			for n := range f.Defines {
				names[n] = true
			}
		}
		sorted := make([]string, 0, len(names))
		for n := range names {
			sorted = append(sorted, n)
		}
		slices.Sort(sorted)
		for _, n := range sorted {
			var ref []string
			refLoc := ""
			for _, loc := range r.cfg.Locales {
				f, ok := byLocale[loc]
				if !ok {
					continue
				}
				t, ok := f.Defines[n]
				if !ok {
					r.add("mail-templates", r.rel(f.Path), 0, "define %q (%s) is missing in %s", n, kind, loc)
					continue
				}
				got := placeholders(t)
				if refLoc == "" {
					ref, refLoc = got, loc
					continue
				}
				if !slices.Equal(got, ref) {
					r.add("mail-templates", r.rel(f.Path), lineOf(f.Text, int(t.Root.Position())), "define %q uses %v in %s but %v in %s", n, got, loc, ref, refLoc)
				}
			}
		}
	}
	for _, kind := range []string{"txt", "html"} {
		source, ok := files[kind][r.cfg.Locales[0]]
		if !ok {
			continue
		}
		for _, loc := range r.cfg.Community {
			r.checkCommunityTemplates(templatePath(dir, loc, kind), kind, loc, source)
		}
	}
	for _, kind := range []string{"txt", "html"} {
		for _, loc := range r.cfg.Locales {
			if f, ok := files[kind][loc]; ok && strings.HasPrefix(loc, "de") {
				r.informalFile(f.Path)
			}
		}
	}
}
