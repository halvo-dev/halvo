package deps

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// renovateConfig is the part of renovate.json this policy test reads.
// Pointers tell an absent option from its zero value.
type renovateConfig struct {
	Extends              []string              `json:"extends"`
	IgnorePaths          []string              `json:"ignorePaths"`
	EnabledManagers      []string              `json:"enabledManagers"`
	MinimumReleaseAge    *string               `json:"minimumReleaseAge"`
	InternalChecksFilter string                `json:"internalChecksFilter"`
	Automerge            *bool                 `json:"automerge"`
	VulnerabilityAlerts  map[string]any        `json:"vulnerabilityAlerts"`
	PackageRules         []renovatePackageRule `json:"packageRules"`
}

type renovatePackageRule struct {
	MatchManagers     []string `json:"matchManagers"`
	PinDigests        *bool    `json:"pinDigests"`
	Enabled           *bool    `json:"enabled"`
	Automerge         *bool    `json:"automerge"`
	MinimumReleaseAge *string  `json:"minimumReleaseAge"`
}

// T-L02 (G6-1, 06 cross-cutting section 6): Renovate proposes updates only
// after the ADR-0039 cooldown of 14 days, security fixes without the wait,
// never merges on its own, keeps actions and images pinned by digest and
// leaves no manifest of the repository unwatched.
func TestRenovatePolicy(t *testing.T) {
	data, err := os.ReadFile("../../renovate.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg renovateConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("renovate.json: %v", err)
	}

	if cfg.MinimumReleaseAge == nil || *cfg.MinimumReleaseAge != "14 days" {
		t.Error(`minimumReleaseAge must be "14 days" (ADR-0039 cooldown)`)
	}
	// "strict" holds a branch back until the cooldown has passed instead of
	// opening a pull request that only waits on a pending check.
	if cfg.InternalChecksFilter != "strict" {
		t.Errorf("internalChecksFilter = %q, want strict", cfg.InternalChecksFilter)
	}
	if cfg.Automerge == nil || *cfg.Automerge {
		t.Error("automerge must be set to false: every update goes through review")
	}
	age, ok := cfg.VulnerabilityAlerts["minimumReleaseAge"]
	if !ok || age != nil {
		t.Errorf("vulnerabilityAlerts.minimumReleaseAge = %v (set: %v), want null (security updates immediately)", age, ok)
	}
	if !slices.Contains(cfg.Extends, "helpers:pinGitHubActionDigests") {
		t.Error("extends lacks helpers:pinGitHubActionDigests")
	}
	if !slices.Contains(cfg.Extends, "docker:pinDigests") {
		t.Error("extends lacks docker:pinDigests")
	}
	// config:recommended ignores **/test/** and similar paths, which would
	// drop test/e2e, test/perf/bots and test/images; only node_modules is skipped.
	if !slices.Equal(cfg.IgnorePaths, []string{"**/node_modules/**"}) {
		t.Errorf("ignorePaths = %q, want only **/node_modules/**", cfg.IgnorePaths)
	}
	if len(cfg.EnabledManagers) != 0 {
		t.Errorf("enabledManagers = %q: restricting managers leaves manifests unwatched", cfg.EnabledManagers)
	}

	pinned := map[string]bool{}
	for i, rule := range cfg.PackageRules {
		if rule.Enabled != nil && !*rule.Enabled {
			t.Errorf("packageRules[%d] disables updates for %q", i, rule.MatchManagers)
		}
		if rule.Automerge != nil && *rule.Automerge {
			t.Errorf("packageRules[%d] enables automerge", i)
		}
		if rule.MinimumReleaseAge != nil {
			t.Errorf("packageRules[%d] overrides the cooldown with %q", i, *rule.MinimumReleaseAge)
		}
		if rule.PinDigests != nil && *rule.PinDigests {
			for _, m := range rule.MatchManagers {
				pinned[m] = true
			}
		}
	}
	for _, m := range []string{"github-actions", "dockerfile", "docker-compose"} {
		if !pinned[m] {
			t.Errorf("no package rule keeps %s pinned by digest", m)
		}
	}
}
