package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"go/build"
	"io"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/egg"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/egg/template"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/moby/moby/client"
	"google.golang.org/protobuf/proto"
)

const shellLine = `./start && echo $(id) ${HALVO_TEST_GREETING} {{HALVO_TEST_GREETING}}`

// inShellMode is the same server with its egg in shell mode.
func inShellMode(s *daemonv1.ServerSpec, l runtime.Launch) (*daemonv1.ServerSpec, runtime.Launch) {
	s = proto.CloneOf(s)
	s.StartupMode, s.StartupArgv = daemonv1.StartupMode_STARTUP_MODE_SHELL, []string{"{{var.HALVO_TEST_GREETING}}"}
	l.Argv = []string{shellLine}
	return s, l
}

// recordingDocker answers a create and keeps the body of its request.
type recordingDocker struct {
	server      string
	imageConfig string // the "Config" object of the image, "" without the image
	creates     []map[string]any
	raw         []string
	headers     []string
	// files are the entries of the image. looks counts the containers for an
	// image lookup, open the ones that are not removed yet; deaf fails every
	// lookup.
	files       imageFiles
	looks, open int
	deaf        bool
}

func (d *recordingDocker) roundTrip(r *http.Request) (*http.Response, error) {
	body, status := `{"message":"No such container"}`, http.StatusNotFound
	header := http.Header{"Content-Type": {"application/json"}}
	switch path := r.URL.Path; {
	case strings.HasSuffix(path, "/containers/json"):
		status, body = http.StatusOK, `[]`
	case strings.HasSuffix(path, "/containers/create") && lookName(r.URL.Query().Get("name")):
		d.looks, d.open = d.looks+1, d.open+1
		status, body = http.StatusCreated, `{"Id":"look"}`
	case strings.HasSuffix(path, "/containers/look") && r.Method == http.MethodDelete:
		d.open--
		status, body = http.StatusNoContent, ""
	case strings.HasSuffix(path, "/containers/look/archive"):
		if status, body = http.StatusInternalServerError, `{"message":"no answer"}`; !d.deaf {
			var stat string
			if status, body, stat = d.files.archive(r); stat != "" {
				header.Set("X-Docker-Container-Path-Stat", stat)
			}
		}
	case strings.Contains(path, "/images/") && strings.HasSuffix(path, "/json"):
		if d.imageConfig != "" {
			status, body = http.StatusOK, `{"Id":"sha256:abc","Config":`+d.imageConfig+`}`
		}
	case strings.HasSuffix(path, "/containers/create"):
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var request map[string]any
		if err := json.Unmarshal(b, &request); err != nil {
			return nil, err
		}
		d.creates, d.raw = append(d.creates, request), append(d.raw, r.URL.String()+"\n"+string(b))
		d.headers = append(d.headers, fmt.Sprint(r.Header))
		status, body = http.StatusCreated, `{"Id":"created"}`
	case strings.HasSuffix(path, "/containers/created/json"):
		status, body = http.StatusOK, fmt.Sprintf(`{"Id":"created","Config":{"Labels":{"halvo.server_id":%q,"halvo.generation":"1"}},"State":{"Running":false,"ExitCode":0}}`, d.server)
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func recorder(t *testing.T, s *daemonv1.ServerSpec) (*Runtime, *recordingDocker) {
	t.Helper()
	d := &recordingDocker{server: s.GetServerId(), imageConfig: `{"Entrypoint":["tini","--"],"Cmd":["/entrypoint.sh"]}`}
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(d.roundTrip)}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return &Runtime{client: c, config: Config{UID: 988, GID: 988, Policy: testPolicy(s.GetImage()), LogMaxSize: "10m", LogMaxFile: 3, Identity: &fakeIdentity{}}}, d
}

// D64: a shell-mode container is the argv container. The whole create request
// is compared, not a list of fields, so a setting that somebody adds for one
// mode only fails here: the only differences are the missing Entrypoint and
// Cmd and the added STARTUP.
//
// Task: TASK-0555 AC-03
// AC: SPEC-0002 AC-56
func TestAttackShellModeIsTheArgvContainer(t *testing.T) {
	base := func() (*daemonv1.ServerSpec, runtime.Launch) {
		s := dockerSpec()
		return s, runtime.Launch{Command: "command", Image: s.GetImage(), Argv: []string{"/halvo-test-server", "--port", "1"}, Volume: "/var/lib/halvo/servers/" + s.GetServerId(), Network: true, HeapMiB: 32}
	}
	for name, setup := range map[string]func(*daemonv1.ServerSpec, *runtime.Launch) *daemonv1.NodeSettings{
		"bridge":     func(*daemonv1.ServerSpec, *runtime.Launch) *daemonv1.NodeSettings { return nil },
		"no network": func(_ *daemonv1.ServerSpec, l *runtime.Launch) *daemonv1.NodeSettings { l.Network = false; return nil },
		"installation": func(s *daemonv1.ServerSpec, _ *runtime.Launch) *daemonv1.NodeSettings {
			s.Install = installSpec(s)
			return nil
		},
		"everything": func(s *daemonv1.ServerSpec, l *runtime.Launch) *daemonv1.NodeSettings {
			s.Limits.SwapMib, s.Limits.Pids = 64, 0
			s.TmpfsExec, s.TmpfsSizeMib = new(true), new(uint32(64))
			s.DockerLabels = map[string]string{"app": "game"}
			s.Ports = []*daemonv1.PortBinding{{HostIp: "203.0.113.5", HostPort: 25566, ContainerPort: 25565, Primary: true}}
			l.Ports = []runtime.PortBinding{{HostIP: netip.MustParseAddr("203.0.113.5"), HostPort: 25566, ContainerPort: 25565, Primary: true}}
			l.Mounts = []runtime.Mount{{Source: "/var/lib/halvo/mounts/srv/mnt_a", Target: "/mnt/maps", ReadOnly: true}}
			l.Dedicated, l.Cpuset, l.IOWeight = true, "2-3", 300
			return &daemonv1.NodeSettings{Pids: 1024, TmpfsSizeMib: 250, DnsServers: []string{"192.0.2.53"}}
		},
		"macvlan": func(_ *daemonv1.ServerSpec, l *runtime.Launch) *daemonv1.NodeSettings {
			l.Network, l.NetworkContainer = false, strings.Repeat("a", 64)
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, l := base()
			defaults := setup(s, &l)
			shellSpec, shellLaunch := inShellMode(s, l)
			r, d := recorder(t, s)
			r.config.NodeSettings = func(context.Context) (*daemonv1.NodeSettings, error) { return defaults, nil }

			argv, err := r.createOptions(s, l, defaults)
			if err != nil {
				t.Fatal(err)
			}
			shell, err := r.createOptions(shellSpec, shellLaunch, defaults)
			if err != nil {
				t.Fatal(err)
			}
			if shell.Config.Entrypoint != nil || shell.Config.Cmd != nil {
				t.Errorf("shell mode sets entrypoint %q and command %q", shell.Config.Entrypoint, shell.Config.Cmd)
			}
			if want := append(slices.Clone(argv.Config.Env), "STARTUP="+shellLine); !slices.Equal(shell.Config.Env, want) {
				t.Errorf("env = %q, want %q", shell.Config.Env, want)
			}
			if !reflect.DeepEqual(shell.HostConfig, argv.HostConfig) {
				t.Errorf("host config differs:\nshell %+v\nargv  %+v", shell.HostConfig, argv.HostConfig)
			}
			shell.Config.Entrypoint, shell.Config.Cmd, shell.Config.Env = argv.Config.Entrypoint, argv.Config.Cmd, argv.Config.Env
			if !reflect.DeepEqual(shell, argv) {
				t.Errorf("create options differ:\nshell %+v\nargv  %+v", shell, argv)
			}

			// The request that Docker receives says the same.
			for _, c := range []struct {
				s *daemonv1.ServerSpec
				l runtime.Launch
			}{{s, l}, {shellSpec, shellLaunch}} {
				if _, err := r.Create(t.Context(), c.s, c.l); err != nil {
					t.Fatal(err)
				}
			}
			argvBody, shellBody := d.creates[0], d.creates[1]
			for _, field := range []string{"Entrypoint", "Cmd"} {
				if argvBody[field] == nil || shellBody[field] != nil {
					t.Errorf("%s: argv %v, shell %v", field, argvBody[field], shellBody[field])
				}
				delete(argvBody, field)
				delete(shellBody, field)
			}
			env, _ := shellBody["Env"].([]any)
			if n := len(env) - 1; n < 0 || env[n] != "STARTUP="+shellLine {
				t.Fatalf("env %v", env)
			}
			shellBody["Env"] = env[:len(env)-1]
			if !reflect.DeepEqual(shellBody, argvBody) {
				t.Errorf("requests differ:\nshell %v\nargv  %v", shellBody, argvBody)
			}
		})
	}
}

func installSpec(s *daemonv1.ServerSpec) *daemonv1.InstallSpec {
	return &daemonv1.InstallSpec{Image: s.GetImage(), Shell: daemonv1.InstallShell_INSTALL_SHELL_SH, Script: "true\n", TimeoutSeconds: 600, Rootfs: daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE}
}

// D64, D72: neither mode is a fallback for the other. A launch that does not
// fit the mode of the spec, and an image without a program of its own, start
// nothing.
//
// Task: TASK-0555 AC-03
// AC: SPEC-0002 AC-56
func TestShellModeNeverFallsBack(t *testing.T) {
	s := dockerSpec()
	launch := runtime.Launch{Command: "command", Image: s.GetImage(), Argv: s.GetStartupArgv(), HeapMiB: 32}
	shellSpec, shellLaunch := inShellMode(s, launch)
	for name, c := range map[string]struct {
		s    *daemonv1.ServerSpec
		argv []string
	}{
		"a line in argv mode":      {s, []string{shellLine}},
		"no argv in shell mode":    {shellSpec, nil},
		"two lines in shell mode":  {shellSpec, []string{"a", "b"}},
		"empty line in shell mode": {shellSpec, []string{""}},
		"newline in shell mode":    {shellSpec, []string{"a\nb"}},
	} {
		r, d := recorder(t, s)
		l := launch
		l.Argv = c.argv
		if _, err := r.Create(t.Context(), c.s, l); runtime.Code(err) != "validation_failed" || len(d.creates) != 0 {
			t.Errorf("%s: %v, %d creates", name, err, len(d.creates))
		}
	}
	for config, ok := range map[string]bool{
		`{}`: false, `null`: false, `{"Entrypoint":[],"Cmd":null}`: false,
		`{"Entrypoint":["tini"]}`: true, `{"Cmd":["/bin/bash","/entrypoint.sh"]}`: true,
	} {
		r, d := recorder(t, s)
		d.imageConfig = config
		_, err := r.Create(t.Context(), shellSpec, shellLaunch)
		if ok != (err == nil) || !ok && (runtime.Code(err) != "runtime_failed" || !strings.Contains(err.Error(), "neither an entrypoint nor a command")) || ok != (len(d.creates) == 1) {
			t.Errorf("image %s: %v, %d creates", config, err, len(d.creates))
		}
		if _, err := r.Create(t.Context(), s, launch); err != nil {
			t.Errorf("image %s in argv mode: %v", config, err)
		}
	}
}

// AC-56, S-12: creating a shell-mode container starts no process on the host.
// The line is one value of the request to Docker: programs of a PATH that
// record their calls see none, and no package that handles the line can start
// a program at all.
//
// Task: TASK-0555 AC-02
// AC: SPEC-0002 AC-56
func TestAttackShellLineReachesNoHostProcess(t *testing.T) {
	bin := t.TempDir()
	trace := bin + "/trace"
	for _, name := range []string{"sh", "bash", "docker", "env", "id"} {
		if err := os.WriteFile(bin+"/"+name, []byte("#!/bin/sh\necho \"$0 $*\" >>"+trace+"\n"), 0o700); err != nil { //nolint:gosec // test: a program on purpose
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("SHELL", bin+"/sh")
	if err := exec.CommandContext(t.Context(), "sh", "probe").Run(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(trace); err != nil || !strings.Contains(string(b), "probe") { //nolint:gosec // test file
		t.Fatalf("the recorder does not work: %q, %v", b, err)
	}
	if err := os.Remove(trace); err != nil {
		t.Fatal(err)
	}
	s := dockerSpec()
	shellSpec, launch := inShellMode(s, runtime.Launch{Command: "command", Image: s.GetImage(), HeapMiB: 32, Network: true})
	launch.Argv = []string{"touch " + trace + "; $(touch " + trace + ") `touch " + trace + "`"}
	r, d := recorder(t, s)
	if _, err := r.Create(t.Context(), shellSpec, launch); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(trace); !os.IsNotExist(err) {
		t.Fatalf("a host process ran: %v", err)
	}
	for _, dir := range []string{".", "..", "../../egg/template", "../../install", "../../server"} {
		p, err := build.ImportDir(dir, 0)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(p.Imports, "os/exec") {
			t.Errorf("%s imports os/exec", p.Dir)
		}
	}
	if len(d.raw) != 1 || strings.Contains(d.headers[0], "touch") || strings.Contains(strings.SplitN(d.raw[0], "\n", 2)[0], "touch") {
		t.Fatalf("the line left the body of the create request: %v %v", d.raw, d.headers)
	}
}

// AC-58: secrets of the daemon, in its environment, its settings and its state
// directory, appear nowhere in the create request, whatever the line or a
// value asks for. That covers STARTUP, the environment and the labels.
//
// Task: TASK-0555 AC-02
// AC: SPEC-0002 AC-58
func TestAttackShellModeCanaries(t *testing.T) {
	const canary = "CANARY-55c1d0e2-not-reachable"
	for _, name := range []string{"HALVO_CANARY", "HOME", "STARTUP", "BASH_ENV", "DOCKER_CONFIG", "SERVER_ID"} {
		t.Setenv(name, canary)
	}
	s := dockerSpec()
	r, d := recorder(t, s)
	r.RootDir, r.ServerVersion = "/var/lib/"+canary, canary
	r.config.NodeSettings = func(context.Context) (*daemonv1.NodeSettings, error) {
		return &daemonv1.NodeSettings{SettingsRevision: 7, PanelOrigins: []string{"https://" + canary}, ProtectedTuples: []*daemonv1.ProtectedTuple{{Address: canary, Port: 443}}}, nil
	}
	lines := []string{"./start", "{{config.token}}", "{{env.HALVO_CANARY}}", "${HALVO_CANARY} $HOME `env` $(env)", "{{node.key}}", "{{signing_keys}}", "{{journal}}", "{{var.V}} {{server.id}} {{node.gateway_ipv4}}", "%HALVO_CANARY% {{ .Env.HALVO_CANARY }}"}
	for _, v := range slices.Concat(egg.Vectors(), egg.LocationVectors()) {
		lines = append(lines, v.Template)
	}
	for _, e := range os.Environ() {
		name, _, _ := strings.Cut(e, "=")
		lines = append(lines, "${"+name+"}", "{{env."+name+"}}", "{{var."+name+"}}", "{{"+name+"}}")
	}
	started := 0
	for _, line := range lines {
		for _, value := range []string{"plain", "{{env.HALVO_CANARY}}", "${HALVO_CANARY}", "$(cat /proc/1/environ)", "{{config.token}}"} {
			spec := proto.CloneOf(s)
			spec.StartupMode, spec.StartupArgv = daemonv1.StartupMode_STARTUP_MODE_SHELL, []string{line}
			spec.Environment = map[string]string{"V": value}
			rendered, err := template.RenderShell(line, template.NewContext(spec, "172.29.0.1", 32))
			if err != nil {
				continue
			}
			if _, err := r.Create(t.Context(), spec, runtime.Launch{Command: "command", Image: s.GetImage(), Argv: []string{rendered}, HeapMiB: 32, Network: true}); err != nil {
				continue // refused by the policy
			}
			started++
			if n := len(d.raw) - 1; strings.Contains(d.raw[n], canary) || strings.Contains(d.headers[n], canary) {
				t.Fatalf("line %q with value %q leaks a canary: %s", line, value, d.raw[n])
			}
		}
	}
	if started < 50 {
		t.Fatalf("only %d containers created, the cases do not test much", started)
	}
}
