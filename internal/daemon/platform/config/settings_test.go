package config

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/daemonsettings"
)

// Every flag has its value and where it comes from; a secret has no value.
//
// Task: TASK-0582 AC-01
func TestSettingsKnowTheirSource(t *testing.T) {
	file := writeFile(t, filepath.Join(confDir(t), "halvod.env"), "HALVOD_LOG_MAX_FILE=7\nHALVOD_LOG_MAX_SIZE=2m\n", 0o640)
	auth := writeFile(t, filepath.Join(confDir(t), "auth.json"), `{"auths":{}}`, 0o600)
	c, err := ParseEnv(args(file, "--log-max-size", "1m", "--search-skip", "a", "--search-skip", "b", "--release-url", "https://user:pass@example.com/x", "--registry-auth-file", auth),
		envOf(map[string]string{"HALVOD_CPU_BURST": "false"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []Setting{
		{Flag: "log-max-size", Value: "1m", Source: SourceFlag}, // the flag wins over the file
		{Flag: "log-max-file", Value: "7", Source: SourceEnv},
		{Flag: "cpu-burst", Value: "false", Source: SourceEnv},
		{Flag: "search-skip", Value: "a,b", Source: SourceFlag},
		{Flag: "disk-check-interval", Value: "1m0s"},
		{Flag: "registry-auth-file", Source: SourceFlag, Secret: true},
		{Flag: "release-url", Value: "https://example.com/x", Source: SourceFlag},
	} {
		if got, ok := c.Setting(want.Flag); !ok || got != want {
			t.Errorf("%s: %+v, want %+v", want.Flag, got, want)
		}
	}
	for _, name := range []string{"no-such-flag", "env-file"} { // the path of the operator's file stays on the node
		if got, ok := c.Setting(name); ok {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if !slices.IsSortedFunc(c.Settings, func(a, b Setting) int { return strings.Compare(a.Flag, b.Flag) }) {
		t.Error("the settings are not in the order of their names")
	}
	// A renamed flag must not lose the lock of its setting.
	for _, name := range daemonsettings.Fields() {
		if _, ok := c.Setting(daemonsettings.Flag(name)); !ok && !daemonsettings.RootOnly(name) {
			t.Errorf("%s: halvod has no flag %q", name, daemonsettings.Flag(name))
		}
	}
	if got := withoutUserinfo("https://user:pa%ss@example.com"); got != "" {
		t.Errorf("a broken URL is shown as %q", got)
	}
}
