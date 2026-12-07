package main

import (
	"strings"
	"testing"
)

// AC: SPEC-0015 AC-04
func TestS16HelperExemption(t *testing.T) {
	for _, caller := range []string{"test", "production", "platform", "transitive", "lookalike"} {
		t.Run(caller, func(t *testing.T) {
			root := fixture(t)
			const helper = "internal/panel/auth/authfake"
			const second = "internal/panel/auth/webauthntest"
			put(t, root, helper+"/fake.go", "package authfake\n")
			put(t, root, second+"/fake.go", "package webauthntest\n")
			source := "package guard\nimport _ \"example.test/fixture/" + helper + "\"\n"
			file := "internal/guard/caller.go"
			switch caller {
			case "test":
				file = "internal/guard/caller_test.go"
			case "platform":
				file = "internal/guard/caller_linux.go"
				source = "//go:build linux\n\n" + source
			case "transitive":
				put(t, root, second+"/fake.go", strings.Replace(source, "package guard", "package webauthntest", 1))
				source = "package guard\nimport _ \"example.test/fixture/" + second + "\"\n"
			case "lookalike":
				put(t, root, "internal/panel/auth/othertest/fake.go", "package othertest\n")
			}
			put(t, root, file, source)
			edit(t, root, "AGENTS.md", "`internal/guard`", "`internal/guard`, `internal/panel/auth`")
			findings, err := s16(root, map[target]bool{{"./internal/guard", "FuzzOne"}: true, {"./tools/gen", "FuzzCatalogs"}: true, {"./tools/gen", "FuzzWSSchema"}: true})
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(findings, "\n")
			if strings.Contains(got, "./"+helper) != (caller != "test") {
				t.Fatalf("helper exemption for %s: %s", caller, got)
			}
			if caller == "transitive" && !strings.Contains(got, "./"+second) {
				t.Fatal("production use through another helper remained exempt")
			}
			if caller == "lookalike" && !strings.Contains(got, "othertest") {
				t.Fatal("test-like production package was exempt")
			}
		})
	}
	root := fixture(t)
	put(t, root, "internal/broken/broken.go", "not Go")
	if _, err := testOnlyHelpers(root); err == nil {
		t.Fatal("invalid production source must fail closed")
	}
}

// AC: SPEC-0015 AC-04
func TestS16RealTreeCoverage(t *testing.T) {
	ts, err := loadTargets("../..")
	if err != nil {
		t.Fatal(err)
	}
	attack := map[target]bool{}
	for _, target := range ts {
		attack[target] = true
	}
	findings, err := s16("../..", attack)
	if err != nil || len(findings) != 0 {
		t.Fatalf("real S-16 coverage: %v, %v", findings, err)
	}
	helpers, err := testOnlyHelpers("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range helperPackages {
		if !helpers["./"+pkg] {
			t.Errorf("test fixture acquired a production caller: %s", pkg)
		}
	}
}
