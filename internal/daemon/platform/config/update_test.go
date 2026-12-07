package config

import (
	"slices"
	"testing"
)

// SPEC-0012 D15, D16, D23, D45(2): the self-update flags and commands.
func TestSelfUpdateFlagsAndCommands(t *testing.T) {
	c, err := Parse([]string{"run", "--dev", "--listen", "127.0.0.1:8443"})
	if err != nil || c.ReleaseURL != DefaultReleaseURL || c.UpdateDir != DefaultUpdateDir || !slices.Contains(c.OwnDirs(), DefaultUpdateDir) {
		t.Fatalf("defaults: %q %q %v", c.ReleaseURL, c.UpdateDir, err)
	}
	// doctor --quick accepts the run flags the updater passes through.
	c, err = Parse([]string{"doctor", "--quick", "--dev", "--listen", "127.0.0.1:8443", "--release-url", "https://r.example", "--update-dir", "/srv/upd"})
	if err != nil || !c.Quick || c.UpdateDir != "/srv/upd" || c.ReleaseURL != "https://r.example" {
		t.Fatalf("doctor --quick: %+v %v", c, err)
	}
	c, err = Parse([]string{"version", "--json"})
	if err != nil || c.Command != "version" || !c.JSON {
		t.Fatalf("version: %+v %v", c, err)
	}
	c, err = Parse([]string{"uninstall", "--purge", "--servers-dir", "/srv/servers"})
	if err != nil || c.Command != "uninstall" || !c.Purge || c.ServersDir != "/srv/servers" || c.StateDir != "/var/lib/halvod" {
		t.Fatalf("uninstall: %+v %v", c, err)
	}
	c, err = Parse([]string{"update", "apply", "--update-dir", "/var/lib/halvod", "--run-id", "upd_x"})
	if err != nil || c.Command != "update-apply" || c.RunID != "upd_x" || c.UpdateDir != "/var/lib/halvod" {
		t.Fatalf("update apply: %+v %v", c, err)
	}
	for _, args := range [][]string{
		{"version", "extra"}, {"update"}, {"update", "rollback"}, {"update", "apply"}, {"update", "apply", "--run-id", "x", "--update-dir", "rel"},
		{"run", "--dev", "--listen", "127.0.0.1:8443", "--update-dir", "relative"}, {"run", "--dev", "--listen", "127.0.0.1:8443", "--update-dir", "/"},
		{"uninstall", "--quick"}, {"run", "--dev", "--listen", "127.0.0.1:8443", "--purge"},
	} {
		if _, err = Parse(args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

// TASK-0317 AC-03: --self-update (HALVOD_SELF_UPDATE) is enabled by default;
// disabled switches the node's pre-staging and UpdateDaemon off; any other
// value is refused.
// Task: TASK-0317 AC-03
func TestSelfUpdateSwitch(t *testing.T) {
	run := []string{"run", "--dev", "--listen", "127.0.0.1:8443", "--env-file", ""}
	c, err := Parse(run)
	if err != nil || c.SelfUpdateDisabled {
		t.Fatalf("default: %v %v", c.SelfUpdateDisabled, err)
	}
	if c, err = Parse(append(slices.Clone(run), "--self-update", "disabled")); err != nil || !c.SelfUpdateDisabled {
		t.Fatalf("flag: %v %v", c.SelfUpdateDisabled, err)
	}
	if c, err = ParseEnv(run, envOf(map[string]string{"HALVOD_SELF_UPDATE": "disabled"})); err != nil || !c.SelfUpdateDisabled {
		t.Fatalf("environment: %v %v", c.SelfUpdateDisabled, err)
	}
	if c, err = ParseEnv(append(slices.Clone(run), "--self-update", "enabled"), envOf(map[string]string{"HALVOD_SELF_UPDATE": "disabled"})); err != nil || c.SelfUpdateDisabled {
		t.Fatalf("the flag must win over the environment: %v %v", c.SelfUpdateDisabled, err)
	}
	for _, v := range []string{"off", "false", "Disabled"} {
		if _, err = Parse(append(slices.Clone(run), "--self-update", v)); err == nil {
			t.Errorf("--self-update %s accepted", v)
		}
	}
}
