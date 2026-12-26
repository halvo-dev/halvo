package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
)

// CI artifacts are obtained by the release coordinator for the candidate
// SHA. D24 evidence directories are never read here. A failure/skip in any
// provided run wins over a pass; package failure also invalidates its tests.
// The result maps each target to the blocking jobs whose run passed it, so a
// proof bound to one job's build is not credited by another job's
// declaration of the same name.
func ciResults(ctx context.Context, root, dir string) (map[target]map[string]bool, error) {
	passed := map[target]map[string]bool{}
	pass := func(t target, job string) {
		if passed[t] == nil {
			passed[t] = map[string]bool{}
		}
		passed[t][job] = true
	}
	mapping, err := loadProofMapping(root)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return passed, nil
	}
	b, err := read(dir, "commit.txt")
	if err != nil {
		return nil, fmt.Errorf("CI artifact commit.txt: %w", err)
	}
	head, err := output(ctx, root, "git", "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(b)) != strings.TrimSpace(string(head)) {
		return nil, fmt.Errorf("CI results belong to a different commit")
	}
	dirty, err := output(ctx, root, "git", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(dirty)) != 0 {
		return nil, fmt.Errorf("CI candidate worktree is dirty; commit the candidate before checking its results")
	}
	if err := checkVerdict(dir, strings.TrimSpace(string(head)), mapping.jobs); err != nil {
		return nil, err
	}
	module, err := goModulePath(root, "go.mod")
	if err != nil {
		return nil, err
	}
	releaseModule, err := goModulePath(root, releaseModuleDir+"/go.mod")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if releaseModule == module {
		return nil, fmt.Errorf("%s/go.mod must have its own module path", releaseModuleDir)
	}
	blocked := map[target]bool{}
	failedPkg := map[string]bool{}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		job, _, artifact := artifactJob(parts[0])
		if _, ok := mapping.jobs[job]; len(parts) < 2 || !artifact || !ok {
			return nil
		}
		if !strings.HasSuffix(path, ".tsv") && !strings.HasSuffix(path, ".json") && !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		data, err := read(dir, rel)
		if err != nil {
			return err
		}
		record := func(pkg, name, status string, line int) {
			if strings.HasPrefix(job, "e2e") {
				if i := strings.Index(filepath.ToSlash(pkg), "test/e2e/specs/"); i >= 0 {
					pkg = filepath.ToSlash(pkg)[i:]
				}
				if !strings.HasPrefix(pkg, "test/e2e/specs/") || !strings.HasSuffix(pkg, ".spec.ts") || line <= 0 {
					return
				}
				t := target{pkg + ":" + strconv.Itoa(line), name}
				if status == "pass" {
					if mapping.allows(job, t) {
						pass(t, job)
					}
				} else {
					blocked[t] = true
				}
				return
			}
			pkg = resultPackage(pkg, module, releaseModule)
			if pkg == "" {
				return
			}
			if name == "" {
				if status != "pass" {
					failedPkg[pkg] = true
				}
				return
			}
			if !testName.MatchString(name) {
				return
			}
			t := target{pkg, name}
			if status == "pass" {
				if mapping.allows(job, t) {
					pass(t, job)
				}
			} else {
				blocked[t] = true
			}
		}
		if strings.HasPrefix(job, "e2e") && strings.HasSuffix(path, ".json") {
			return readPlaywright(data, record)
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 4096), 16*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasSuffix(path, ".tsv") {
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				cols := strings.Split(line, "\t")
				if len(cols) < 3 {
					return fmt.Errorf("%s: invalid results.tsv row", path)
				}
				if cols[2] == "status" {
					continue
				}
				if cols[2] != "pass" && cols[2] != "fail" && cols[2] != "skip" {
					return fmt.Errorf("%s: invalid test status", path)
				}
				line := 0
				if len(cols) > 3 && cols[3] != "" {
					line, err = strconv.Atoi(cols[3])
					if err != nil {
						return err
					}
				}
				record(cols[0], cols[1], cols[2], line)
			} else {
				var ev struct{ Action, Package, Test string }
				if err := json.Unmarshal([]byte(line), &ev); err != nil {
					return err
				}
				if ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip" {
					record(ev.Package, ev.Test, ev.Action, 0)
				}
			}
		}
		return sc.Err()
	})
	for t := range passed {
		if blocked[t] || failedPkg[t.Package] {
			delete(passed, t)
		}
	}
	return passed, err
}

func goModulePath(root, file string) (string, error) {
	b, err := read(root, file)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(b))
	if len(fields) < 2 || fields[0] != "module" {
		return "", fmt.Errorf("%s: missing Go module path", file)
	}
	return fields[1], nil
}

func resultPackage(pkg, module, releaseModule string) string {
	if releaseModule != "" {
		if pkg == releaseModule {
			return "./" + releaseModuleDir
		}
		if suffix, ok := strings.CutPrefix(pkg, releaseModule+"/"); ok {
			return "./" + releaseModuleDir + "/" + suffix
		}
	}
	suffix, ok := strings.CutPrefix(pkg, module+"/")
	if !ok || isReleasePackage("./"+suffix) {
		return ""
	}
	return "./" + suffix
}

type playwrightSuite struct {
	File   string            `json:"file"`
	Suites []playwrightSuite `json:"suites"`
	Specs  []struct {
		File  string                                    `json:"file"`
		Title string                                    `json:"title"`
		Line  int                                       `json:"line"`
		Tests []struct{ ExpectedStatus, Status string } `json:"tests"`
	} `json:"specs"`
}

func readPlaywright(data []byte, record func(string, string, string, int)) error {
	var report struct {
		Config struct {
			RootDir string `json:"rootDir"`
		} `json:"config"`
		Suites []playwrightSuite `json:"suites"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return err
	}
	var visit func(playwrightSuite)
	visit = func(s playwrightSuite) {
		for _, spec := range s.Specs {
			file := spec.File
			if file == "" {
				file = s.File
			}
			if !filepath.IsAbs(file) {
				file = filepath.Join(report.Config.RootDir, file)
			}
			status := "skip"
			for _, test := range spec.Tests {
				if test.ExpectedStatus == "passed" && (test.Status == "expected" || test.Status == "flaky") {
					status = "pass"
				} else {
					status = "fail"
					break
				}
			}
			record(file, spec.Title, status, spec.Line)
		}
		for _, child := range s.Suites {
			visit(child)
		}
	}
	for _, suite := range report.Suites {
		visit(suite)
	}
	return nil
}
