// Command docsref generates the reference pages of the operator guide and
// checks the guide against the tree (SPEC-0015 D7, AC-06; TASK-0157).
// Standard library only.
//
//	go run ./tools/docsref gen   [-root .]   # task docs:ref
//	go run ./tools/docsref check [-root .]   # task docs:check
//
// gen writes, below docs/operator/reference/:
//
//   - cli.md: the help output of `halvo help`, `halvo <command> -h`,
//     `halvod` and `halvod <command> -h` of binaries built from this tree,
//     plus halvod's flag tables from its flag definitions;
//   - config.md: every HALVO_*/HALVOD_* name of the non-test code of cmd/,
//     internal/ and gen/ (go/ast: constants, os.Getenv/os.LookupEnv
//     arguments, string literals), the instance settings' environment
//     locks and the HALVOD_* form of every halvod flag;
//   - errors.md: the problem codes of gen/errors.
//
// The pages are generated: any task may regenerate them with task docs:ref.
//
// check runs every check against the real tree and reports each finding:
// the committed reference pages equal a fresh rendering (drift; it builds
// the binaries), every HALVO_*/HALVOD_* literal, halvod flag and problem
// code is in them (coverage), every SPEC-0015 D7 page exists and is linked
// from the index, relative links and anchors in docs/operator/** resolve,
// so do the links of the product to files of this repository on GitHub,
// and the hand-written pages hold no real hostname, public address, token
// or private key. go test ./tools/docsref/... tests the tool on fixtures
// only, so a product change never fails go test for a task that cannot
// edit docs/operator. Exit status: 0 clean, 1 findings, 2 an error.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "gen" && args[0] != "check") {
		_, _ = fmt.Fprintln(stderr, "usage: docsref gen|check [-root DIR]")
		return 2
	}
	fs := flag.NewFlagSet("docsref "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "repository root")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return 2
	}
	if os.Geteuid() == 0 {
		// gen and check run every listed command with -h; never as root.
		_, _ = fmt.Fprintln(stderr, "docsref: refusing to run as root")
		return 2
	}
	var err error
	if args[0] == "gen" {
		err = generate(ctx, *root, stdout)
	} else {
		var findings []string
		findings, err = check(ctx, *root, renderAll)
		for _, f := range findings {
			_, _ = fmt.Fprintln(stdout, f)
		}
		if err == nil && len(findings) > 0 {
			_, _ = fmt.Fprintf(stderr, "docsref: %d findings; for drift or coverage run task docs:ref\n", len(findings))
			return 1
		}
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "docsref:", err)
		return 2
	}
	return 0
}

// staticReferences are the pages generated from the source alone.
func staticReferences(s *source) (map[string]string, error) {
	cfg, err := configReference(s)
	if err != nil {
		return nil, err
	}
	errs, err := errorsReference(s)
	if err != nil {
		return nil, err
	}
	return map[string]string{
		OperatorDir + "/reference/config.md": cfg,
		OperatorDir + "/reference/errors.md": errs,
	}, nil
}

// renderer renders every reference page of a tree in memory.
type renderer func(ctx context.Context, root string) (map[string]string, error)

// renderAll is the production renderer: the static pages and cli.md from
// binaries built from the tree.
func renderAll(ctx context.Context, root string) (map[string]string, error) {
	s, err := loadSource(root)
	if err != nil {
		return nil, err
	}
	pages, err := staticReferences(s)
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "docsref-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	bins, err := buildBinaries(ctx, root, tmp)
	if err != nil {
		return nil, err
	}
	cli, err := cliReference(ctx, s, bins, execRunner)
	if err != nil {
		return nil, err
	}
	pages[OperatorDir+"/reference/cli.md"] = cli
	return pages, nil
}

func generate(ctx context.Context, root string, stdout io.Writer) error {
	pages, err := renderAll(ctx, root)
	if err != nil {
		return err
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	for _, rel := range sortedKeys(pages) {
		if err := r.MkdirAll(path.Dir(rel), 0o750); err != nil {
			return err
		}
		if err := r.WriteFile(rel, []byte(pages[rel]), 0o644); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(stdout, "wrote", rel)
	}
	return nil
}

// check runs every check of the tree at root; render produces the fresh
// reference pages for the drift check.
func check(ctx context.Context, root string, render renderer) ([]string, error) {
	var findings []string
	links := func(r string) ([]string, error) { return checkLinks(r, OperatorDir) }
	hygiene := func(r string) ([]string, error) { return checkHygiene(r, OperatorDir) }
	for _, c := range []func(string) ([]string, error){checkTopics, checkCoverage, links, checkProductLinks, hygiene} {
		f, err := c(root)
		if err != nil {
			return nil, err
		}
		findings = append(findings, f...)
	}
	f, err := checkDrift(ctx, root, render)
	if err != nil {
		return nil, err
	}
	return append(findings, f...), nil
}
