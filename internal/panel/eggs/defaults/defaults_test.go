package defaults_test

import (
	"net/mail"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/defaults"
	"github.com/halvo/halvo/internal/panel/eggs/format"
)

// SPEC-0004 AC-30, AC-33: the three default eggs validate, use runtime: jvm
// with exactly one {{JVM_OPTS}} splice, Paper and Vanilla carry the boolean
// MINECRAFT_EULA and Velocity a BACKEND_ADDRESS that accepts a bridge
// address.
// AC: SPEC-0004 AC-30
// AC: SPEC-0004 AC-33
func TestDefaultEggs(t *testing.T) {
	for _, name := range defaults.Names {
		t.Run(name, func(t *testing.T) {
			def, err := defaults.Definition(name)
			if err != nil {
				t.Fatal(err)
			}
			if !def.JVM() {
				t.Fatal("runtime is not jvm")
			}
			// Pterodactyl refuses an egg file whose author is not an address.
			if a, err := mail.ParseAddress(def.Author); err != nil || a.Address != def.Author {
				t.Fatalf("author %q is not a plain email address", def.Author)
			}
			for _, im := range def.Images {
				if im.JavaMajor == nil || *im.JavaMajor < 21 {
					t.Fatalf("image %s without a Java 21+ java_major", im.Label)
				}
			}
			for _, s := range def.Startup {
				if n := countOf(s.Argv, format.SpliceJVMOpts); n != 1 {
					t.Fatalf("startup %s has %d splices", s.Label, n)
				}
			}
			// Review minors 4 and 5: runtime images pinned by digest; the jar
			// name never starts with a dash (S-12: it is a command argument).
			for _, im := range def.Images {
				if !strings.Contains(im.Ref, "@sha256:") {
					t.Fatalf("image %s is not pinned by digest", im.Ref)
				}
			}
			jar, _ := def.Variable("SERVER_JARFILE")
			for v, ok := range map[string]bool{"server.jar": true, "paper-1.21.jar": true, "_x.jar": true, "-x.jar": false, "--help.jar": false, "a/b.jar": false, ".jar": false} {
				if (format.CheckValue(jar.Rules, v) == nil) != ok {
					t.Fatalf("SERVER_JARFILE %q accepted=%v", v, !ok)
				}
			}
			canon, err := format.Canonical(def)
			if err != nil {
				t.Fatal(err)
			}
			back, errs, err := format.DecodeJSON(canon)
			if err != nil || len(errs) > 0 || !back.JVM() {
				t.Fatalf("round trip: %v %v", err, errs)
			}
			switch name {
			case "paper.json", "vanilla.json":
				v, ok := def.Variable("MINECRAFT_EULA")
				if !ok || v.Rules.Type != "boolean" || format.CheckValue(v.Rules, "true") != nil || format.CheckValue(v.Rules, "yes") == nil {
					t.Fatalf("MINECRAFT_EULA: %+v", v)
				}
			case "velocity.json":
				v, ok := def.Variable("BACKEND_ADDRESS")
				if !ok {
					t.Fatal("BACKEND_ADDRESS missing")
				}
				for _, ok := range []string{"srv-01jd5m3w9q8k7c6v5b4n3x2z1a:25565", "127.0.0.1:30066"} {
					if err := format.CheckValue(v.Rules, ok); err != nil {
						t.Fatalf("%s rejected: %v", ok, err)
					}
				}
				for _, bad := range []string{"srv x:1", "host", "a:b"} {
					if format.CheckValue(v.Rules, bad) == nil {
						t.Fatalf("%s accepted", bad)
					}
				}
			}
		})
	}
	if _, err := defaults.Source("../x.json"); err == nil {
		t.Fatal("unknown name served")
	}
}

// Audit J-08: a Velocity network needs no manual file edits. Velocity uses
// modern forwarding with a hidden forwarding secret (passed as
// VELOCITY_FORWARDING_SECRET, which Velocity reads from its environment);
// Paper has a "behind Velocity" switch, its own online-mode switch and a
// hidden secret that config_files write into server.properties and
// config/paper-global.yml.
func TestVelocityNetworkPreset(t *testing.T) {
	velocity, err := defaults.Definition("velocity.json")
	if err != nil {
		t.Fatal(err)
	}
	paper, err := defaults.Definition("paper.json")
	if err != nil {
		t.Fatal(err)
	}

	forwarding := mustVariable(t, velocity, "VELOCITY_FORWARDING_SECRET")
	backend := mustVariable(t, paper, "VELOCITY_SECRET")
	for _, v := range []format.Variable{forwarding, backend} {
		if v.UserAccess != "hidden" || v.Rules.Type != "string" || v.Rules.Required || v.Default != "" {
			t.Fatalf("%s must be an optional hidden string with an empty default: %+v", v.EnvName, v)
		}
		// Both sides accept the same values, so a copied secret always validates.
		for value, ok := range map[string]bool{
			"":                                 true,
			"aB3dE6gH9jK2":                     true, // Velocity's own 12-character forwarding.secret
			"Zx8_Qw-4Er7Ty1Ui0OpAs5Df3Gh6Jk9L": true,
			"short":                            false,
			"has space in it":                  false,
			"quote\"inside-1234":               false,
			strings.Repeat("a", 129):           false,
		} {
			if (format.CheckValue(v.Rules, value) == nil) != ok {
				t.Fatalf("%s %q accepted=%v", v.EnvName, value, !ok)
			}
		}
	}
	if !slices.Equal(forwarding.Rules.Patterns, backend.Rules.Patterns) || *forwarding.Rules.MaxLength != *backend.Rules.MaxLength {
		t.Fatal("the proxy and backend secret rules differ")
	}

	mode := mustVariable(t, velocity, "FORWARDING_MODE")
	if mode.Rules.Type != "enum" || mode.Default != "modern" || !slices.Contains(mode.Rules.Values, "legacy") {
		t.Fatalf("FORWARDING_MODE: %+v", mode)
	}
	toml := mustConfig(t, velocity, "velocity.toml", "file")
	wantEdit(t, toml, "player-info-forwarding-mode = ", `player-info-forwarding-mode = "{{var.FORWARDING_MODE}}"`, "string")
	if !strings.Contains(velocity.Install.Script, `player-info-forwarding-mode = "modern"`) {
		t.Fatal("the generated velocity.toml does not start in modern forwarding")
	}

	behind := mustVariable(t, paper, "VELOCITY_ENABLED")
	online := mustVariable(t, paper, "ONLINE_MODE")
	for v, def := range map[*format.Variable]string{&behind: "false", &online: "true"} {
		if v.Rules.Type != "boolean" || *v.Rules.TrueValue != "true" || *v.Rules.FalseValue != "false" || v.Default != def {
			t.Fatalf("%s: %+v", v.EnvName, v)
		}
	}
	props := mustConfig(t, paper, "server.properties", "properties")
	wantEdit(t, props, "online-mode", "{{var.ONLINE_MODE}}", "string")
	global := mustConfig(t, paper, "config/paper-global.yml", "yaml")
	if !global.Create {
		t.Fatal("paper-global.yml must be created before Paper's first start")
	}
	wantEdit(t, global, "proxies.velocity.enabled", "{{var.VELOCITY_ENABLED}}", "boolean")
	wantEdit(t, global, "proxies.velocity.online-mode", "true", "boolean")
	wantEdit(t, global, "proxies.velocity.secret", "{{var.VELOCITY_SECRET}}", "string")
}

func mustVariable(t *testing.T, def format.Definition, env string) format.Variable {
	t.Helper()
	v, ok := def.Variable(env)
	if !ok {
		t.Fatalf("%s: variable %s missing", def.Name, env)
	}
	return v
}

func mustConfig(t *testing.T, def format.Definition, path, parser string) format.ConfigFile {
	t.Helper()
	for _, f := range def.ConfigFiles {
		if f.Path == path {
			if f.Parser != parser {
				t.Fatalf("%s: parser %s, want %s", path, f.Parser, parser)
			}
			return f
		}
	}
	t.Fatalf("%s: config file %s missing", def.Name, path)
	return format.ConfigFile{}
}

func wantEdit(t *testing.T, f format.ConfigFile, key, value, typ string) {
	t.Helper()
	for _, e := range f.Edits {
		if e.Key == key {
			if e.Value != value || e.Type != typ || e.WhenCurrentEquals != nil {
				t.Fatalf("%s %s: %+v, want value %q type %s, unconditional", f.Path, key, e, value, typ)
			}
			return
		}
	}
	t.Fatalf("%s: edit %s missing", f.Path, key)
}

func countOf(s []string, v string) int {
	return len(slices.DeleteFunc(slices.Clone(s), func(e string) bool { return e != v }))
}
