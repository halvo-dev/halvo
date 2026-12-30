package main

import (
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

const daemonGuide = "docs/operator/docker-daemon.md"

type recipeBind struct {
	Type     string `yaml:"type"`
	Source   string `yaml:"source"`
	Target   string `yaml:"target"`
	ReadOnly bool   `yaml:"read_only"`
	Bind     struct {
		Propagation string `yaml:"propagation"`
		Create      *bool  `yaml:"create_host_path"`
	} `yaml:"bind"`
}

// The Compose recipe of the daemon image gives the container every option and
// every directory that the operator guide names, in the mode it names: halvod
// refuses to start without most of them, and the firewall (S-15) needs the
// host's network.
// Task: TASK-0684 AC-02
func TestDaemonRecipe(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(repoRoot, "deploy/compose/daemon/compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	guide, err := os.ReadFile(filepath.Join(repoRoot, daemonGuide))
	if err != nil {
		t.Fatal(err)
	}
	var recipe struct {
		Services map[string]yaml.Node `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &recipe); err != nil {
		t.Fatal(err)
	}
	node, ok := recipe.Services["halvod"]
	if !ok || len(recipe.Services) != 1 {
		t.Fatalf("want exactly the service halvod, got %d", len(recipe.Services))
	}
	var options map[string]any
	var service struct {
		Image   string       `yaml:"image"`
		Restart string       `yaml:"restart"`
		Stop    string       `yaml:"stop_grace_period"`
		Volumes []recipeBind `yaml:"volumes"`
	}
	if err := node.Decode(&options); err != nil {
		t.Fatal(err)
	}
	if err := node.Decode(&service); err != nil {
		t.Fatal(err)
	}

	rows := regexp.MustCompile("(?m)^\\| `([a-z_]+): ([a-z]+)` \\| `--").FindAllStringSubmatch(string(guide), -1)
	if len(rows) != 5 {
		t.Fatalf("%s: found %d container options, want 5", daemonGuide, len(rows))
	}
	for _, r := range rows {
		var want any = r[2]
		if r[2] == "true" {
			want = true
		}
		if options[r[1]] != want {
			t.Errorf("%s is %v, the guide says %s", r[1], options[r[1]], r[2])
		}
	}
	// A restart of Docker stops the container, too.
	if service.Restart != "unless-stopped" {
		t.Errorf("restart is %q", service.Restart)
	}
	// halvod has 10 s for its last flush after everything else has stopped
	// (internal/daemon/platform/run.go).
	if d, err := time.ParseDuration(service.Stop); err != nil || d < 30*time.Second {
		t.Errorf("stop_grace_period is %q", service.Stop)
	}
	if !strings.Contains(string(guide), "`stop_grace_period: "+service.Stop+"`") {
		t.Errorf("%s does not name stop_grace_period: %s", daemonGuide, service.Stop)
	}
	// Only the operator names the image, and never without saying so.
	if !strings.HasPrefix(service.Image, "${HALVOD_IMAGE:?") {
		t.Errorf("image is %q", service.Image)
	}
	// HALVOD_DEPLOYMENT comes from the image, everything else from halvod.env.
	for _, key := range []string{"environment", "env_file", "command", "entrypoint", "user"} {
		if v, ok := options[key]; ok {
			t.Errorf("the recipe sets %s: %v", key, v)
		}
	}

	want := []string{
		"/etc/containerd ro",
		"/etc/docker ro",
		"/etc/halvo ro",
		"/etc/subgid ro",
		"/etc/subuid ro",
		"/run/containerd rslave",
		"/run/docker/netns rslave",
		"/var/lib/containerd rslave",
		"/var/lib/docker rslave",
		"/var/lib/halvod rshared",
		"/var/run/docker.sock",
	}
	var got []string
	for _, b := range service.Volumes {
		if b.Type != "bind" || b.Source != b.Target {
			t.Errorf("%s: not a bind at the same path (%s, %s)", b.Source, b.Type, b.Target)
		}
		// With userns-remap a directory that Docker creates belongs to root of
		// the servers' containers.
		if b.Bind.Create == nil || *b.Bind.Create {
			t.Errorf("%s: without create_host_path: false", b.Source)
		}
		mode := b.Bind.Propagation
		if b.ReadOnly {
			mode += "ro"
		}
		got = append(got, strings.TrimSpace(b.Source+" "+mode))
		if !strings.Contains(string(guide), "`"+b.Source) {
			t.Errorf("%s does not name %s", daemonGuide, b.Source)
		}
	}
	// The binds an operator can turn on, too.
	if binds, safe := strings.Count(string(raw), "- type: bind\n"), strings.Count(string(raw), "  create_host_path: false\n"); binds != safe || binds == len(service.Volumes) {
		t.Errorf("%d binds in the file, %d with create_host_path: false", binds, safe)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("directories\n%q, want\n%q", got, want)
	}
}

// panelSecrets are the secret files of the panel recipe with the user that
// reads each of them in its container.
var panelSecrets = map[string]int{
	"postgres-password": 999, "halvo-owner-password": 999, "halvo-password": 999,
	"database-owner-url": 65532, "database-url": 65532, "master.key": 65532,
}

// runPanelInit runs a copy of init.sh in dir. docker is the body of a stand-in
// for the Docker command, "" for a host without it. It returns the owner that
// the script gave each secret file, and what it printed.
func runPanelInit(t *testing.T, dir, docker string) (map[string]string, string, error) {
	t.Helper()
	script, err := os.ReadFile(filepath.Join(repoRoot, "deploy/compose/init.sh"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "init.sh"), string(script))

	// Only what the script needs is in PATH: a Docker of this computer must not
	// answer. Root and the owners are stand-ins, the files are real. Functions,
	// because Linux refuses to run a file that a parallel test holds open.
	bin, work := t.TempDir(), t.TempDir()
	for _, name := range []string{"bash", "cat", "chmod", "dirname", "grep", "head", "mkdir", "mktemp", "mv", "od", "rm", "tr"} {
		tool, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(tool, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	standIns := `id() { echo 0; }
stat() { echo 0; }
# chmod of macOS knows no "--" behind the mode.
chmod() { local mode=$1; shift 2; command chmod "$mode" "$@"; }
chown() { echo "$1 $3" >> "$CHOWN_LOG"; }
`
	if docker != "" {
		standIns += "docker() { " + docker + "; }\n"
	}
	writeFile(t, filepath.Join(work, "stand-ins.sh"), standIns)
	writeFile(t, filepath.Join(work, "chown.log"), "")

	cmd := exec.CommandContext(t.Context(), "bash", "init.sh")
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + bin, "BASH_ENV=" + filepath.Join(work, "stand-ins.sh"), "CHOWN_LOG=" + filepath.Join(work, "chown.log")}
	out, runErr := cmd.CombinedOutput()

	owners := map[string]string{}
	raw, err := fs.ReadFile(os.DirFS(work), "chown.log")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(raw)) {
		owner, file, _ := strings.Cut(strings.TrimSpace(line), " ")
		// A new file has the name .<secret>.<random> until it is complete.
		name := filepath.Base(file)
		if rest, ok := strings.CutPrefix(name, "."); ok {
			name = strings.TrimSuffix(rest, filepath.Ext(rest))
		}
		owners[name] = owner
	}
	return owners, string(out), runErr
}

// wantOwners are the owners of the panel's secrets when root of the containers
// has the host IDs uid and gid.
func wantOwners(uid, gid int) map[string]string {
	want := map[string]string{}
	for name, user := range panelSecrets {
		want[name] = strconv.Itoa(uid+user) + ":" + strconv.Itoa(gid+user)
	}
	return want
}

// On a Docker with userns-remap the users of the containers have shifted host
// IDs. The secrets belong to those, and only there.
// Task: TASK-0701 AC-01
func TestPanelRecipeSecretOwners(t *testing.T) {
	t.Parallel()
	const plain = `printf 'name=apparmor\nname=seccomp,profile=builtin\nname=cgroupns\n/var/lib/docker\n'`
	const remapped = `printf 'name=seccomp,profile=builtin\nname=cgroupns\nname=userns\n/var/lib/docker/100000.200000\n'`
	for _, tc := range []struct {
		name, docker string
		uid, gid     int
	}{
		{"no docker command", "", 0, 0},
		{"docker does not answer", "return 1", 0, 0},
		{"without userns-remap", plain, 0, 0},
		// The directory alone says nothing: an operator may have named it so.
		{"data directory that looks remapped", `printf 'name=cgroupns\n/srv/100000.200000\n'`, 0, 0},
		{"with userns-remap", remapped, 100000, 200000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, out, err := runPanelInit(t, t.TempDir(), tc.docker)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if want := wantOwners(tc.uid, tc.gid); !maps.Equal(got, want) {
				t.Errorf("owners\n%v, want\n%v", got, want)
			}
		})
	}

	t.Run("unknown host IDs", func(t *testing.T) {
		t.Parallel()
		got, out, err := runPanelInit(t, t.TempDir(), `printf 'name=userns\n/var/lib/docker\n'`)
		if err == nil || len(got) != 0 || !strings.Contains(out, "does not name the host IDs") {
			t.Errorf("error %v, owners %v\n%s", err, got, out)
		}
	})

	// Turned on later: the secrets stay, the owners follow.
	t.Run("run again", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if _, out, err := runPanelInit(t, dir, plain); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		before := readSecrets(t, dir)
		got, out, err := runPanelInit(t, dir, remapped)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if want := wantOwners(100000, 200000); !maps.Equal(got, want) {
			t.Errorf("owners\n%v, want\n%v", got, want)
		}
		if !maps.Equal(before, readSecrets(t, dir)) || strings.Contains(out, "Created") {
			t.Errorf("a second run changed the secrets")
		}
	})
}

func readSecrets(t *testing.T, dir string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for name := range panelSecrets {
		raw, err := fs.ReadFile(os.DirFS(dir), "secrets/"+name)
		if err != nil {
			t.Fatal(err)
		}
		got[name] = string(raw)
	}
	return got
}
