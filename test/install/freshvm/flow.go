package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	openapi "github.com/halvo/halvo/gen/openapi"
)

// The scenario of SPEC-0012 AC-09 against the fresh VM (D25, D43, D47(4)):
//
//  1. negative installs: a tampered package and an expired index are
//     refused before anything is installed;
//  2. the one command (curl … install.sh | sudo bash) → the wizard through
//     the API → node.sh --local → Paper from the local, signed egg index →
//     panel usable within 120 s and Paper TCP within the 900 s nested
//     regression ceiling; record the separate 300 s RC VPS target (D60);
//  3. two database logins, the runtime login without ADMIN on
//     halvo_activity_owner (D43);
//  4. panel update and daemon update of the node with Paper running;
//  5. downgrades refused (API, installer, daemon);
//  6. a broken release: the panel and the daemon roll back, Paper keeps
//     running.
type flow struct {
	vm           *vm
	api          *api
	panel        string
	origin       string
	site         string
	phases       string
	versions     []string
	paperCeiling time.Duration
	panelBudget  time.Duration
	nodeUIModule string
	publicURL    string
	edgeMode     string
	report       *report
	// shape bounds the guest's ingress to 100 Mbit/s (the nested VM); a
	// remote host keeps its real link (TASK-0250).
	shape bool
	// skipUpdates leaves out the update, downgrade and rollback steps.
	skipUpdates bool
	// prestageRequired: the updates must find the release pre-staged
	// (TASK-0291; the flow's drop-ins let the daemon pre-stage every 20 s).
	// The update mode of an existing host only notes it.
	prestageRequired bool
	// handover receives the root admin's login: a guest path or
	// local:/absolute/path on the harness machine; empty writes nothing.
	handover  string
	serverCPU int
	// dockerMode is node.sh's --docker-mode; "" and root leave it out.
	dockerMode string

	setupCode   string
	fingerprint string
	panelURL    string // the URL halvo setup code printed (the VM's view)
	user, mail  string
	password    string
	nodeID      string
	serverID    string
	containerAt string
	totpSecret  string
	otpauthURI  string
	recovery    []string
	start       time.Time // the one command was sent
	overBudget  error     // the timed path exceeded the budget (ADR-0021)
}

const (
	adminUser  = "admin"
	adminEmail = "admin@fresh-vm.example.com"
	// The Paper egg of the importer corpus (TASK-0017), the egg the online
	// suite pins (SPEC-0002 AC-41).
	paperVersion = "1.21.4"
	// paperStartupTimeout covers Paper's one-time remapping on the first start.
	paperStartupTimeout = 600 // the contract maximum (EggDefinition.startup_timeout_seconds)
	paperTarget         = 5 * time.Minute
	nestedPaperCeiling  = 15 * time.Minute
)

func runFlow(ctx context.Context, args []string) error {
	fs := newFlags("flow")
	f := &flow{prestageRequired: true}
	sshCmd := fs.String("ssh", "", "the guest ssh wrapper (vm-ssh)")
	fs.StringVar(&f.panel, "panel", "https://127.0.0.1:10443", "the panel as this host reaches it (hostfwd to the guest's 443)")
	fs.StringVar(&f.origin, "origin", "https://10.0.2.2:10444", "the release host as the guest reaches it")
	fs.StringVar(&f.site, "site", "", "the served directory (channel files are swapped in it)")
	fs.StringVar(&f.phases, "phases", "", "directory with install/, update/ and broken/ channel indexes")
	versions := fs.String("versions", "", "the three release versions: installed, update, broken")
	fs.DurationVar(&f.paperCeiling, "paper-ceiling", nestedPaperCeiling, "nested-VM Paper TCP regression ceiling, not the RC VPS target (SPEC-0012 D60)")
	fs.DurationVar(&f.paperCeiling, "budget", nestedPaperCeiling, "legacy alias for -paper-ceiling; upgrade composition may extend this prerequisite")
	fs.DurationVar(&f.panelBudget, "panel-budget", 2*time.Minute, "command → usable panel hard limit (SPEC-0012 D60)")
	fs.StringVar(&f.nodeUIModule, "node-ui-module", "", "the UI install-command.ts copied by the artifact build")
	logPath := fs.String("log", "", "guest command log")
	reportPath := fs.String("report", "", "Markdown report")
	conditions := fs.String("conditions", "unspecified (not acceptance evidence)", "recorded host, guest and network conditions")
	fs.BoolVar(&f.shape, "shape", true, "shape the guest's ingress to 100 Mbit/s (IFB/TBF); false on a remote host")
	fs.BoolVar(&f.skipUpdates, "skip-updates", false, "leave out the update, downgrade and rollback steps")
	fs.StringVar(&f.handover, "handover", "", "root admin login destination: guest path or local:/absolute/path (0600, never logged)")
	fs.StringVar(&f.publicURL, "public-url", "", "optional public panel URL passed to install.sh")
	fs.StringVar(&f.edgeMode, "security-edge", os.Getenv("HALVO_FRESH_VM_EDGE"), "optional security.edge setting for the restored panel")
	fs.IntVar(&f.serverCPU, "server-cpu", 400, "Paper's CPU limit in percent (100 per vCPU)")
	fs.StringVar(&f.dockerMode, "docker-mode", "root", "node.sh --docker-mode: root or rootless (TASK-0585)")
	remote := fs.Bool("remote", false, "the target is an existing host, not the nested VM (report heading)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	f.versions = strings.Split(*versions, ",")
	if *sshCmd == "" || f.site == "" || f.phases == "" || len(f.versions) != 3 || *logPath == "" || *reportPath == "" {
		return errors.New("flow: -ssh, -site, -phases, -versions v1,v2,v3, -log and -report are required")
	}
	logFile, err := os.Create(*logPath)
	if err != nil {
		return err
	}
	defer func() { _ = logFile.Close() }()
	f.vm = &vm{ssh: *sshCmd, log: logFile, redact: []*regexp.Regexp{regexp.MustCompile(`(Setup code: )\S+`)}}
	f.report = &report{path: *reportPath, started: time.Now(), panelBudget: f.panelBudget, paperCeiling: f.paperCeiling, remote: *remote}
	f.report.notef("Measurement conditions: %s", *conditions)
	f.password = randomPassword()
	f.vm.secret(f.password)
	f.user, f.mail = adminUser, adminEmail
	err = f.run(ctx)
	if werr := f.report.write(err); werr != nil && err == nil {
		err = werr
	}
	return err
}

type flowStep struct {
	name string
	fn   func(context.Context) error
}

// steps is the scenario in order. The handover file follows the timed
// path directly: the login is final once the wizard is done, and the
// later update steps must not decide whether the operator gets it.
func (f *flow) steps() []flowStep {
	steps := []flowStep{
		{"guest test-origin drop-ins (halvo_e2e builds only)", f.dropIns},
		{"negative: a tampered package is refused before anything is installed", f.tampered},
		{"negative: an expired channel index is refused before anything is installed", f.expired},
		{"one command → usable panel and Paper TCP (timed)", f.firstServer},
	}
	if f.handover != "" {
		steps = append(steps, flowStep{"handover file for the root admin (0600, contents never logged)", f.writeHandover})
	}
	steps = append(steps, flowStep{"two database logins (D43)", f.dbLogins})
	if f.skipUpdates {
		return steps
	}
	return append(steps,
		flowStep{"panel update " + f.versions[0] + " → " + f.versions[1], f.panelUpdate},
		flowStep{"daemon update " + f.versions[0] + " → " + f.versions[1] + " with Paper running", f.nodeUpdate},
		flowStep{"negative: downgrades are refused (API, installer, daemon)", f.downgrades},
		flowStep{"broken release " + f.versions[2] + ": the panel rolls back", f.panelRollback},
		flowStep{"broken release " + f.versions[2] + ": the daemon rolls back, Paper keeps running", f.nodeRollback},
	)
}

func (f *flow) run(ctx context.Context) error {
	if f.skipUpdates {
		f.report.notef("update, downgrade and rollback steps skipped (-skip-updates)")
	}
	return f.runSteps(ctx, f.steps())
}

func (f *flow) runSteps(ctx context.Context, steps []flowStep) (err error) {
	defer func() {
		started := time.Now()
		// A failed or canceled scenario must still stop its remote sampler.
		_, cleanupErr := f.vm.must(context.WithoutCancel(ctx), "measurement sampler cleanup", samplerCleanupScript, time.Minute)
		f.report.step("measurement sampler cleanup", time.Since(started), cleanupErr)
		err = errors.Join(err, cleanupErr)
	}()
	for _, s := range steps {
		start := time.Now()
		fmt.Printf("==> %s\n", s.name)
		err := s.fn(ctx)
		f.report.step(s.name, time.Since(start), err)
		if err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	return f.overBudget
}

// phase installs the channel index of one phase into the served layout.
func (f *flow) phase(name string) error {
	dst := filepath.Join(f.site, "rel", "channels")
	for _, n := range []string{"stable.json", "stable.json.sigs"} {
		if err := copyFile(filepath.Join(f.phases, name, n), filepath.Join(dst, n)); err != nil {
			return err
		}
	}
	return nil
}

// dropIns give the guest's halvo_e2e binaries the release host as their
// only test origin (SPEC-0012 D38(13)); release builds refuse the variable.
// The update helper reads it from /etc/halvo/update.env (added after the
// install, see firstServer).
func (f *flow) dropIns(ctx context.Context) error {
	script := "set -eu\n"
	if f.shape {
		script += shapeScript
	} else {
		script += "echo \"measurement: no ingress shaping (the host's real link)\"\n"
	}
	script += samplerScript
	script += fmt.Sprintf(`for unit in halvo halvod; do
  install -d -m 0755 /etc/systemd/system/$unit.service.d
  printf '[Service]\nEnvironment=HALVO_UPDATE_TEST_ORIGINS=%%s\n' %s > /etc/systemd/system/$unit.service.d/fresh-vm-test-origins.conf
done
# TASK-0291: the daemon checks for a release to pre-stage every 20 s (the
# run publishes the update minutes before it starts it; release builds
# check every 6 h).
printf '[Service]\nEnvironment=HALVO_UPDATE_PRESTAGE_INTERVAL=20s\n' > /etc/systemd/system/halvod.service.d/fresh-vm-prestage.conf
`, shellQuote(f.origin))
	_, err := f.vm.must(ctx, "drop-ins", script, time.Minute)
	return err
}

// samplerScript records the guest's CPU (including steal), iowait, blocked
// processes and memory every 5 seconds until the scenario ends (TASK-0261),
// so slow install phases can be told apart from host contention. The
// transient unit also stops itself after three hours if the harness is killed.
const samplerScript = samplerCleanupScript + `systemd-run --quiet --unit=halvo-fresh-vm-vmstat --property=RuntimeMaxSec=3h vmstat -t -n -w 5
`

// list-units succeeds with empty output for an absent unit. Stop failures
// propagate; reset-failed may find the transient unit already unloaded.
const samplerCleanupScript = `set -eu
loaded=$(systemctl list-units --all --no-legend --plain halvo-fresh-vm-vmstat.service)
if [ -n "$loaded" ]; then
  systemctl stop halvo-fresh-vm-vmstat.service
fi
systemctl reset-failed halvo-fresh-vm-vmstat.service >/dev/null 2>&1 || true
`

// aptTimeline prints the guest's dpkg and apt step timeline (TASK-0261):
// dpkg.log has a timestamp per unpack, configure and trigger, term.log the
// apt runs' boundaries and their output steps. It contains no percent
// sign, so callers may append it to a fmt format.
const aptTimeline = `echo "===== /var/log/dpkg.log (unpack, configure, triggers)"
grep -E ' (startup|unpack|configure|trigproc) ' /var/log/dpkg.log || true
echo "===== /var/log/apt/term.log (steps)"
grep -E '^(Log (started|ended)|Commandline|Unpacking|Setting up|Processing triggers)' /var/log/apt/term.log || true
echo "===== apt timers and unattended-upgrades (concurrent package managers)"
journalctl --no-pager -o short-iso -u apt-daily.service -u apt-daily-upgrade.service -u unattended-upgrades.service | tail -n 40 || true
tail -n 40 /var/log/unattended-upgrades/unattended-upgrades.log 2>/dev/null || true
echo "===== vmstat every 5 s (us sy id wa st: CPU; b: blocked processes)"
journalctl --no-pager -o cat -u halvo-fresh-vm-vmstat.service || true
`

// shapeScript bounds the nested guest's aggregate incoming traffic,
// including local release artifacts. No cached image, Java or Paper
// download is seeded.
const shapeScript = `iface=$(ip route show default | awk 'NR == 1 {print $5}')
test -n "$iface"
tc qdisc replace dev "$iface" handle ffff: ingress
ip link add name halvo-rate type ifb
ip link set dev halvo-rate up
tc qdisc add dev halvo-rate root tbf rate 100mbit burst 1mb latency 100ms
tc filter replace dev "$iface" parent ffff: protocol all u32 match u32 0 0 action mirred egress redirect dev halvo-rate
echo "measurement: guest ingress shaped to 100 Mbit/s on $iface via IFB/TBF"
`

// installCmd is the one command of deploy/install/README.md with the run's
// download host.
func (f *flow) installCmd(base string, extra ...string) string {
	args := append([]string{"--release-url", base}, extra...)
	if f.publicURL != "" {
		args = append(args, "--public-url", f.publicURL)
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return fmt.Sprintf("curl -fsSL --proto '=https' %s | bash -s -- %s",
		shellQuote(f.origin+"/scripts/install.sh"), strings.Join(quoted, " "))
}

// nothingInstalled fails unless the guest has no Halvo or PostgreSQL
// package, no PGDG source and no /etc/halvo/halvo.env.
func (f *flow) nothingInstalled(ctx context.Context, what string) error {
	out, err := f.vm.must(ctx, what+": nothing installed", `set -u
for p in halvo halvod postgresql-18 docker-ce; do
  if dpkg-query -W -f='${Status}' "$p" 2>/dev/null | grep -q 'install ok installed'; then echo "installed: $p"; fi
done
ls /etc/apt/sources.list.d/ 2>/dev/null | grep -i pgdg && echo "pgdg source present"
test -e /etc/halvo/halvo.env && echo "halvo.env present"
true
`, time.Minute)
	if err != nil {
		return err
	}
	if s := strings.TrimSpace(out); s != "" {
		return fmt.Errorf("%s left traces: %s", what, s)
	}
	return nil
}

func (f *flow) refusedInstall(ctx context.Context, base, what, want string) error {
	res, err := f.vm.run(ctx, what, f.installCmd(base), 10*time.Minute)
	if err != nil {
		return err
	}
	if res.Code == 0 {
		return fmt.Errorf("%s: the installer succeeded", what)
	}
	if !strings.Contains(res.Out, want) {
		return fmt.Errorf("%s: exit %d without %q:\n%s", what, res.Code, want, tail(res.Out, 20))
	}
	f.report.notef("%s: exit %d, %q", what, res.Code, want)
	return f.nothingInstalled(ctx, what)
}

func (f *flow) tampered(ctx context.Context) error {
	return f.refusedInstall(ctx, f.origin+"/tampered", "tampered package", "does not match its signed manifest")
}

func (f *flow) expired(ctx context.Context) error {
	return f.refusedInstall(ctx, f.origin+"/expired", "expired index", "channel index expired")
}

var (
	reSetupCode   = regexp.MustCompile(`Setup code: (\S+)`)
	reFingerprint = regexp.MustCompile(`Certificate fingerprint \(SHA-256\): ([0-9A-Fa-f:]+)`)
	reSetupURL    = regexp.MustCompile(`Open the setup wizard: (https://\S+)`)
)

// firstServer is the timed path of ADR-0021: from the one command to a
// running Paper server.
func (f *flow) firstServer(ctx context.Context) error {
	if err := f.phase("install"); err != nil {
		return err
	}
	f.start = time.Now()
	start := f.start
	out, err := f.vm.must(ctx, "install.sh", f.installCmd(f.origin+"/rel"), 20*time.Minute)
	if err != nil {
		return err
	}
	m, fp, u := reSetupCode.FindStringSubmatch(out), reFingerprint.FindStringSubmatch(out), reSetupURL.FindStringSubmatch(out)
	if m == nil || fp == nil || u == nil {
		return fmt.Errorf("install.sh printed no setup code, fingerprint or URL:\n%s", tail(f.vm.clean(out), 20))
	}
	f.setupCode, f.fingerprint = m[1], fp[1]
	pu, err := url.Parse(u[1])
	if err != nil {
		return err
	}
	f.panelURL = pu.Scheme + "://" + pu.Host
	f.report.mark("panel installed", time.Since(start))
	f.recordPhases(out)
	// The root helper's own test origin (update.env is root's, D42).
	if _, err := f.vm.must(ctx, "update.env test origin", fmt.Sprintf(
		"set -eu\nprintf 'HALVO_UPDATE_TEST_ORIGINS=%%s\\n' %s >> /etc/halvo/update.env\n", shellQuote(f.origin)), time.Minute); err != nil {
		return err
	}
	if f.api, err = newAPI(f.panel, f.fingerprint); err != nil {
		return err
	}
	f.api.observe = func(method, route string, took time.Duration) {
		if took >= time.Second {
			f.report.step("API "+method+" "+route, took, nil)
			fmt.Printf("    API %s %s took %s\n", method, route, took.Round(time.Second))
		}
	}
	var state openapi.SetupState
	if err := f.api.call(ctx, http.MethodGet, "/api/setup/state", nil, &state, http.StatusOK); err != nil {
		return err
	}
	f.report.panel = time.Since(start)
	// release:check criterion 6 reads the "panel usable" and "Paper
	// reachable" milestones (tools/releasecheck installTargets).
	f.report.mark(milestonePanelUsable, f.report.panel)
	f.recordBudget("usable panel", f.report.panel, f.panelBudget)
	if err := f.wizard(ctx); err != nil {
		return err
	}
	f.report.mark("wizard, node and egg done", time.Since(start))
	if err := f.paper(ctx); err != nil {
		return err
	}
	took := f.report.timed
	f.report.mark("Paper TCP connected (command → reachable)", took)
	f.report.mark(milestonePaperReachable, took)
	f.report.timed = took
	f.recordPaperTime(took)
	_, err = f.vm.must(ctx, "install phase diagnostics", nodeDocker+fmt.Sprintf(`set -eu
docker events --since %d --until "$(date +%%s)" --format '{{.TimeNano}} {{.Type}} {{.Action}} {{json .Actor.Attributes}}'
for id in $(docker ps -q); do
  docker logs --timestamps "$id" 2>&1
done
docker image ls --digests --no-trunc
if ip link show halvo-rate >/dev/null 2>&1; then tc -s qdisc show dev halvo-rate; fi
grep -E ' (configure|status installed) (postgresql-18|docker-ce|halvo|halvod)(:| )' /var/log/dpkg.log
grep -E 'Fetched |Need to get |Creating new PostgreSQL|Processing triggers|Setting up (postgresql|docker|containerd)' /var/log/halvo-install.log /var/log/halvo-node-install.log
`+aptTimeline, f.start.Unix()), time.Minute)
	if err != nil {
		return err
	}
	return nil
}

func (f *flow) step(ctx context.Context, step openapi.SetupStep, body openapi.SetupStepUpdate) error {
	return f.api.call(ctx, http.MethodPut, "/api/setup/steps/"+string(step), body, nil, http.StatusOK)
}

// recordBudget keeps the panel failure and still exercises update/rollback.
func (f *flow) recordBudget(name string, took, budget time.Duration) {
	f.recordLimit(name, took, budget, "budget")
}

func (f *flow) recordPaperTime(took time.Duration) {
	status := "met"
	if took > paperTarget {
		status = "MISSED"
	}
	f.report.notef("Paper RC VPS target %s: %s (actual %s; not a release blocker, SPEC-0012 D60)", paperTarget, status, took.Round(time.Second))
	f.recordLimit("Paper TCP connected", took, f.paperCeiling, "regression ceiling")
}

func (f *flow) recordLimit(name string, took, limit time.Duration, kind string) {
	if took > limit {
		err := fmt.Errorf("command → %s took %s, over the %s %s", name, took.Round(time.Second), limit, kind)
		f.overBudget = errors.Join(f.overBudget, err)
		f.report.notef("OVER LIMIT: %v", err)
	}
}

func (f *flow) recordPhases(out string) {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "Phase ") {
			f.report.notef("%s", line)
		}
	}
}

// nodeInstallCommand executes the actual UI command formatter (audit T1).
// Only the fixture download host, sudo (the guest is already root), and
// token input are adapted; no fingerprint is supplied by this flow.
func (f *flow) nodeInstallCommand(ctx context.Context, enroll openapi.Enrollment, publicURL string, current openapi.InstalledVersion) (string, error) {
	input, err := json.Marshal(struct {
		Enrollment openapi.Enrollment       `json:"enrollment"`
		PublicURL  string                   `json:"publicURL"`
		Module     string                   `json:"module"`
		Current    openapi.InstalledVersion `json:"current"`
	}{enroll, publicURL, f.nodeUIModule, current})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "--input-type=module", "-e", `
import {pathToFileURL} from "node:url";
import {readFileSync} from "node:fs";
const input = JSON.parse(readFileSync(0, "utf8"));
const {installCommand} = await import(pathToFileURL(input.module));
const command = installCommand(input.enrollment, input.publicURL, input);
if (command === null) process.exit(1);
process.stdout.write(command);
`)
	// The response includes a token: it reaches node through stdin only.
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("UI install command unavailable: %w", err)
	}
	prefix := "curl -fsSL https://get.halvo.dev/releases/" + current.Version + "/node.sh | sudo bash -s --"
	command := string(out)
	if !strings.HasPrefix(command, prefix+" ") {
		return "", errors.New("unexpected UI install command prefix")
	}
	command = "curl -fsSL " + shellQuote(f.origin+"/scripts/node.sh") + " | bash -s --" + strings.TrimPrefix(command, prefix)
	command += " --local --token-file /root/halvo-node-token --release-url " + shellQuote(f.origin+"/rel")
	if f.dockerMode != "" && f.dockerMode != "root" {
		command += " --docker-mode " + shellQuote(f.dockerMode)
	}
	return command, nil
}

// nodeDocker points the guest's docker command at the Docker of halvod, which
// has a socket of its own when it is rootless (TASK-0585).
const nodeDocker = `DOCKER_HOST=$(sed -n 's/^HALVOD_DOCKER_HOST=//p' /etc/halvo/halvod.env 2>/dev/null || true); export DOCKER_HOST
`

func ptr[T any](v T) *T { return &v }

// wizard completes the setup through the API (D20): code → session,
// language, instance, admin (then the normal login and the first TOTP
// factor, ADR-0029), the terminal-only steps skipped, the node created and
// enrolled with node.sh --local, the egg imported from the local index.
func (f *flow) wizard(ctx context.Context) error {
	var st openapi.SetupState
	if err := f.api.call(ctx, http.MethodPost, "/api/setup/session", openapi.SetupSessionCreate{Code: &f.setupCode}, &st, http.StatusCreated); err != nil {
		return err
	}
	complete, skip := openapi.SetupActionComplete, openapi.SetupActionSkip
	lang := openapi.SetupStepUpdateLanguage("en")
	if err := f.step(ctx, openapi.SetupStepLanguage, openapi.SetupStepUpdate{Action: complete, Language: &lang}); err != nil {
		return err
	}
	if err := f.step(ctx, openapi.SetupStepInstance, openapi.SetupStepUpdate{Action: complete, Name: ptr("Halvo fresh VM")}); err != nil {
		return err
	}
	email := openapi_types.Email(f.mail)
	if err := f.step(ctx, openapi.SetupStepAdmin, openapi.SetupStepUpdate{Action: complete, Username: &f.user, Email: &email, Password: &f.password}); err != nil {
		return err
	}
	if err := f.login(ctx); err != nil {
		return err
	}
	if err := f.configureEdge(ctx); err != nil {
		return err
	}
	for _, s := range []openapi.SetupStep{openapi.SetupStepMail, openapi.SetupStepRecovery, openapi.SetupStepMasterKey, openapi.SetupStepBackupTarget} {
		if err := f.step(ctx, s, openapi.SetupStepUpdate{Action: skip}); err != nil {
			return err
		}
	}
	if err := f.node(ctx); err != nil {
		return err
	}
	if err := f.step(ctx, openapi.SetupStepNode, openapi.SetupStepUpdate{Action: complete}); err != nil {
		return err
	}
	if err := f.egg(ctx); err != nil {
		return err
	}
	if err := f.step(ctx, openapi.SetupStepEggs, openapi.SetupStepUpdate{Action: complete}); err != nil {
		return err
	}
	if err := f.api.call(ctx, http.MethodPost, "/api/setup/complete", nil, nil, http.StatusNoContent); err != nil {
		return err
	}
	// Setup is closed afterwards (D19, D49(3)).
	err := f.api.call(ctx, http.MethodGet, "/api/setup/state", nil, nil, http.StatusOK)
	if status, code := problemCode(err); status != http.StatusNotFound || code != "setup_completed" {
		return fmt.Errorf("setup state after completion: want 404 setup_completed, got %w", err)
	}
	return nil
}

func (f *flow) configureEdge(ctx context.Context) error {
	if f.edgeMode == "" {
		return nil
	}
	if err := f.sudo(ctx); err != nil {
		return err
	}
	body := struct {
		Values map[string]string `json:"values"`
	}{Values: map[string]string{"security.edge": f.edgeMode}}
	return f.api.call(ctx, http.MethodPatch, "/api/application/settings", body, nil, http.StatusOK)
}

// login signs the root admin in and enrolls TOTP, the first factor that
// ADR-0029 demands of admins.
func (f *flow) login(ctx context.Context) error {
	var lr openapi.LoginResult
	if err := f.api.call(ctx, http.MethodPost, "/api/client/auth/login", openapi.LoginRequest{Identifier: f.user, Password: f.password}, &lr, http.StatusOK); err != nil {
		return err
	}
	switch lr.State {
	case openapi.Authenticated:
		if f.handover == "" {
			return nil
		}
		// The MFA policy does not demand a factor of this admin; the
		// handover still gives the operator TOTP, enrolled through the
		// account endpoints like the account page does (sudo first, D9).
		return f.enrollAccountTOTP(ctx)
	case openapi.MfaSetupRequired:
	default:
		return fmt.Errorf("login state %s", lr.State)
	}
	var ts openapi.TotpSetup
	if err := f.api.call(ctx, http.MethodPost, "/api/client/auth/setup/totp", nil, &ts, http.StatusOK); err != nil {
		return err
	}
	code, err := f.keepTOTP(ts)
	if err != nil {
		return err
	}
	var done openapi.SetupCompleted
	if err := f.api.call(ctx, http.MethodPost, "/api/client/auth/setup/totp/confirm", openapi.MfaCodeVerify{Code: &code}, &done, http.StatusOK); err != nil {
		return err
	}
	f.keepRecovery(&done.RecoveryCodes)
	return nil
}

// enrollAccountTOTP enrolls TOTP for the signed-in admin through the
// account endpoints (TASK-0250 handover).
func (f *flow) enrollAccountTOTP(ctx context.Context) error {
	if err := f.sudo(ctx); err != nil {
		return err
	}
	var ts openapi.TotpSetup
	if err := f.api.call(ctx, http.MethodPost, "/api/client/account/mfa/totp/setup", nil, &ts, http.StatusOK); err != nil {
		return err
	}
	code, err := f.keepTOTP(ts)
	if err != nil {
		return err
	}
	var done openapi.FactorEnrolled
	if err := f.api.call(ctx, http.MethodPost, "/api/client/account/mfa/totp/confirm", openapi.MfaCodeVerify{Code: &code}, &done, http.StatusOK); err != nil {
		return err
	}
	f.keepRecovery(done.RecoveryCodes)
	return nil
}

// keepTOTP keeps the enrollment's secret and URI (redacted from every log)
// and returns the current code.
func (f *flow) keepTOTP(ts openapi.TotpSetup) (string, error) {
	if ts.Secret == nil {
		return "", errors.New("TOTP setup returned no secret")
	}
	f.totpSecret = *ts.Secret
	f.vm.secret(f.totpSecret)
	if ts.OtpauthUri != nil {
		f.otpauthURI = *ts.OtpauthUri
	}
	return totp(*ts.Secret, time.Now())
}

// keepRecovery keeps the recovery codes shown once (redacted from logs).
func (f *flow) keepRecovery(rc *openapi.RecoveryCodes) {
	if rc == nil || rc.Codes == nil {
		return
	}
	f.recovery = *rc.Codes
	for _, c := range f.recovery {
		f.vm.secret(c)
	}
}

// sudo enters sudo mode with the password (the update operations need it).
func (f *flow) sudo(ctx context.Context) error {
	return f.api.call(ctx, http.MethodPost, "/api/client/auth/sudo",
		openapi.SudoRequest{Method: openapi.SudoRequestMethodPassword, Password: &f.password}, nil, http.StatusOK)
}

// node creates the node and runs node.sh --local with the one-time token
// in a 0600 file (D22).
func (f *flow) node(ctx context.Context) error {
	var nc openapi.NodeCreated
	if err := f.api.call(ctx, http.MethodPost, "/api/application/nodes",
		openapi.NodeCreateRequest{Name: "fresh-vm", PublicUrl: f.panelHostURL(8443)}, &nc, http.StatusCreated); err != nil {
		return err
	}
	f.nodeID = nc.Node.Id
	overview, err := f.overview(ctx)
	if err != nil {
		return err
	}
	// The one-time token reaches the guest only inside the script on ssh's
	// stdin and lands in a 0600 file (D22); it is never formatted or logged.
	command, err := f.nodeInstallCommand(ctx, nc.Enrollment, nc.Node.PublicUrl, overview.Current)
	if err != nil {
		return err
	}
	script := "set -eu\numask 077\ncat > /root/halvo-node-token <<'TOKEN'\n" + nc.Enrollment.Token + "\nTOKEN\n" + command + "\nrm -f /root/halvo-node-token\n"
	out, err := f.vm.must(ctx, "node.sh (UI command)", script, 20*time.Minute)
	if err != nil {
		return err
	}
	f.recordPhases(out)
	started := time.Now()
	err = f.waitNode(ctx, f.versions[0], 5*time.Minute)
	f.report.step("node online on the installed version", time.Since(started), err)
	fmt.Printf("    node online check took %s\n", time.Since(started).Round(time.Second))
	return err
}

// panelHostURL is https://<the panel's host>:port.
func (f *flow) panelHostURL(port int) string {
	u, err := url.Parse(f.panelURL)
	if err != nil {
		return f.panelURL
	}
	return fmt.Sprintf("https://%s:%d", u.Hostname(), port)
}

func (f *flow) overview(ctx context.Context) (openapi.UpdateOverview, error) {
	var ov openapi.UpdateOverview
	err := f.api.call(ctx, http.MethodGet, "/api/application/updates", nil, &ov, http.StatusOK)
	return ov, err
}

// waitNode waits until the node is online on version.
func (f *flow) waitNode(ctx context.Context, version string, limit time.Duration) error {
	var last string
	err := poll(ctx, limit, func() (bool, error) {
		ov, err := f.overview(ctx)
		if err != nil {
			return retry(&last, err)
		}
		for _, n := range ov.Nodes {
			if n.NodeId == f.nodeID {
				v := ""
				if n.Version != nil {
					v = *n.Version
				}
				last = fmt.Sprintf("online=%t version=%s", n.Online, v)
				return n.Online && strings.TrimPrefix(v, "v") == version, nil
			}
		}
		last = "node not listed"
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("node %s on %s: %w (last: %s)", f.nodeID, version, err, last)
	}
	return nil
}

// egg adds the run's signed egg index, checks that it is signed, imports
// Paper through the SPEC-0002 preview and confirms it with the EULA edit of
// the online suite (SPEC-0002 AC-41).
func (f *flow) egg(ctx context.Context) error {
	var src openapi.EggIndexSource
	if err := f.api.call(ctx, http.MethodPost, "/api/application/egg-index/sources",
		openapi.EggIndexSourceCreate{Name: "fresh-vm", Url: f.origin + "/eggs/index.json"}, &src, http.StatusCreated); err != nil {
		return err
	}
	var list openapi.IndexEggList
	if err := f.api.call(ctx, http.MethodGet, "/api/application/egg-index/eggs?source_id="+url.QueryEscape(src.Id), nil, &list, http.StatusOK); err != nil {
		return err
	}
	i := slices.IndexFunc(list.Data, func(e openapi.IndexEgg) bool { return e.Id == "paper" })
	if i < 0 {
		var srcs openapi.EggIndexSourceList
		_ = f.api.call(ctx, http.MethodGet, "/api/application/egg-index/sources", nil, &srcs, http.StatusOK)
		return fmt.Errorf("paper is not listed (%d entries; sources %+v)", len(list.Data), srcs)
	}
	if !list.Data[i].Signed {
		return errors.New("the run's egg index is not shown as signed")
	}
	var preview openapi.EggImportPreview
	if err := f.api.call(ctx, http.MethodPost, "/api/application/egg-index/eggs/paper/import",
		openapi.IndexEggImport{SourceId: src.Id}, &preview, http.StatusCreated); err != nil {
		return err
	}
	if preview.Definition == nil || preview.ErrorCount != 0 {
		return fmt.Errorf("paper preview: %d errors, definition %t", preview.ErrorCount, preview.Definition != nil)
	}
	def := *preview.Definition
	def.Variables = append(def.Variables, openapi.EggVariable{
		Name: "Minecraft EULA", EnvName: "MINECRAFT_EULA", Default: "false", UserAccess: openapi.EggVariableAccessWrite,
		Rules: openapi.EggVariableRules{Type: openapi.EggVariableRulesTypeBoolean, Required: true, Patterns: []string{}, Values: []string{},
			TrueValue: ptr("true"), FalseValue: ptr("false")},
	})
	// Paper's first start remaps the server once (about 1-3 min) and
	// generates the world; the importer's default startup timeout is for a
	// warm server. The admin raises it in the preview, as an operator would.
	if def.StartupTimeoutSeconds < paperStartupTimeout {
		def.StartupTimeoutSeconds = paperStartupTimeout
	}
	def.ConfigFiles = append(def.ConfigFiles, openapi.EggConfigFile{
		Path: "eula.txt", Parser: openapi.EggConfigFileParserProperties, Create: true,
		Edits: []openapi.EggConfigEdit{{Key: "eula", Type: openapi.EggConfigEditTypeAuto, Value: openapi.Template("{{var.MINECRAFT_EULA}}")}},
	})
	var egg openapi.EggRecord
	if err := f.api.call(ctx, http.MethodPost, "/api/application/egg-imports/"+preview.Id+"/confirm",
		openapi.EggImportConfirmRequest{Definition: &def}, &egg, http.StatusOK, http.StatusCreated); err != nil {
		return err
	}
	f.report.notef("Paper imported from the signed local index (egg %s)", egg.Id)
	return f.server(ctx, egg.Id)
}

func (f *flow) server(ctx context.Context, eggID string) error {
	vars := []openapi.ServerVariableInput{
		{EnvName: "MINECRAFT_VERSION", Value: paperVersion},
		{EnvName: "BUILD_NUMBER", Value: "latest"},
		{EnvName: "MINECRAFT_EULA", Value: "true"},
	}
	node := f.nodeID
	egg := eggID
	// The first Hello seeds the node's game ports (TASK-0211): after the one
	// command the node is ready for its first server without a manual
	// allocation step (ADR-0021). Automatic selection takes Paper's port
	// from that seeded range, just as the UI does.
	var free openapi.AllocationList
	if err := f.api.call(ctx, http.MethodGet, "/api/application/nodes/"+node+"/allocations?port=25565&assigned=false",
		nil, &free, http.StatusOK); err != nil {
		return err
	}
	if len(free.Data) != 1 {
		return fmt.Errorf("the fresh node has %d free seeded allocations on port 25565, want 1", len(free.Data))
	}
	var allocations openapi.ServerAllocationSelection
	if err := allocations.FromServerAllocationAuto(openapi.ServerAllocationAuto{Auto: openapi.AutoAllocationRequest{
		Ip: ptr(free.Data[0].Ip), PortStart: ptr(25565), PortEnd: ptr(25565),
	}}); err != nil {
		return err
	}
	var s openapi.Server
	if err := f.api.call(ctx, http.MethodPost, "/api/application/servers", openapi.ServerCreateRequest{
		Allocations: &allocations, ContainerPort: ptr(25565),
		Name: "paper", Egg: openapi.EggEggId, EggId: &egg, NodeId: &node,
		// The guest has 4 vCPUs; Paper's first start (patching, world
		// generation) uses them all.
		Limits:    openapi.ServerLimits{MemoryMib: 2048, CpuPercent: f.serverCPU, DiskMib: 8192},
		Variables: &vars,
	}, &s, http.StatusCreated); err != nil {
		return err
	}
	f.serverID = s.Id
	f.report.mark("Paper server created", time.Since(f.start))
	return nil
}

func (f *flow) adminServer(ctx context.Context) (openapi.AdminServer, error) {
	var s openapi.AdminServer
	err := f.api.call(ctx, http.MethodGet, "/api/application/servers/"+f.serverID, nil, &s, http.StatusOK)
	return s, err
}

func (f *flow) runtimeState(ctx context.Context) (string, error) {
	var s openapi.Server
	if err := f.api.call(ctx, http.MethodGet, "/api/client/servers/"+f.serverID, nil, &s, http.StatusOK); err != nil {
		return "", err
	}
	return string(s.RuntimeState), nil
}

// paper waits for the install, starts the server and waits for running.
func (f *flow) paper(ctx context.Context) error {
	var last openapi.AdminServer
	err := poll(ctx, 8*time.Minute, func() (bool, error) {
		s, err := f.adminServer(ctx)
		if err != nil {
			return retry(nil, err)
		}
		last = s
		if s.Server.Provisioning == openapi.ServerProvisioningFailed {
			return false, fmt.Errorf("provisioning failed: %v", s.Server.ProvisioningErrorType)
		}
		st := s.Install.State
		if s.Server.Provisioning == openapi.ServerProvisioningReady && (st == openapi.InstallStateFailed || st == openapi.InstallStateSkipped) {
			return false, fmt.Errorf("install %s (exit %v): %s", st, s.Install.ExitCode, strings.Join(s.Install.LogTail, "\n"))
		}
		return s.Server.Provisioning == openapi.ServerProvisioningReady && st == openapi.InstallStateSucceeded, nil
	})
	if err != nil {
		return fmt.Errorf("install: %w (provisioning %s, install %s)", err, last.Server.Provisioning, last.Install.State)
	}
	f.report.mark("Paper installed", time.Since(f.start))
	if last.Install.StartedAt != nil && last.Install.FinishedAt != nil {
		f.report.step("Paper installer (Paper download and properties)", last.Install.FinishedAt.Sub(*last.Install.StartedAt), nil)
	}
	if err := f.api.call(ctx, http.MethodPost, "/api/client/servers/"+f.serverID+"/power",
		openapi.PowerRequest{Action: openapi.PowerRequestActionStart}, nil, http.StatusAccepted); err != nil {
		return err
	}
	f.report.mark("Paper start requested", time.Since(f.start))
	panel, err := url.Parse(f.panelURL)
	if err != nil || panel.Hostname() == "" {
		return errors.New("the guest's public address is missing")
	}
	connect := "timeout -k 1s 1s bash -c 'exec 3<>\"/dev/tcp/$1/25565\"' -- " + shellQuote(panel.Hostname()) + "\n"
	if err := poll(ctx, 16*time.Minute, func() (bool, error) {
		res, err := f.vm.run(ctx, "Paper TCP connect", connect, 30*time.Second)
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return false, nil
		}
		return res.Code == 0 && err == nil, err
	}); err != nil {
		return err
	}
	f.report.timed = time.Since(f.start)
	f.report.mark("Paper TCP accepted", f.report.timed)
	// Keep the TCP endpoint's timestamp while also completing world
	// generation before the update/rollback workload assertions.
	if err := f.waitRunning(ctx, 16*time.Minute); err != nil {
		return err
	}
	f.report.mark("Paper world generation and startup complete", time.Since(f.start))
	at, err := f.containerStartedAt(ctx)
	if err != nil {
		return err
	}
	f.containerAt = at
	return nil
}

func (f *flow) waitRunning(ctx context.Context, limit time.Duration) error {
	var last string
	err := poll(ctx, limit, func() (bool, error) {
		st, err := f.runtimeState(ctx)
		if err != nil {
			return retry(&last, err)
		}
		last = st
		return st == string(openapi.ServerRuntimeStateRunning), nil
	})
	if err != nil {
		return fmt.Errorf("server running: %w (last: %s)", err, last)
	}
	return nil
}

// containerStartedAt is Docker's StartedAt of the Paper container: equal
// before and after a daemon update proves the container was not restarted
// (SPEC-0012 D16).
func (f *flow) containerStartedAt(ctx context.Context) (string, error) {
	out, err := f.vm.must(ctx, "container start time", nodeDocker+`set -eu
ids=$(docker ps -q --no-trunc)
[ -n "$ids" ] || { echo "no running container" >&2; exit 1; }
for id in $ids; do docker inspect -f '{{.Name}} {{.State.StartedAt}}' "$id"; done | sort
`, time.Minute)
	return strings.TrimSpace(out), err
}

// paperUntouched checks that Paper still runs in the same container.
func (f *flow) paperUntouched(ctx context.Context, what string) error {
	if err := f.waitRunning(ctx, 2*time.Minute); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	at, err := f.containerStartedAt(ctx)
	if err != nil {
		return err
	}
	if at != f.containerAt {
		return fmt.Errorf("%s: the containers changed:\nbefore %s\nafter  %s", what, f.containerAt, at)
	}
	return nil
}

// dbLogins checks D43 on the fresh install: halvo_owner owns, halvo is
// the runtime login without CREATEROLE and without ADMIN on
// halvo_activity_owner (SPEC-0008 D62).
func (f *flow) dbLogins(ctx context.Context) error {
	out, err := f.vm.must(ctx, "database logins", `set -eu
cd /
runuser -u postgres -- psql -X -At -v ON_ERROR_STOP=1 -d postgres <<'SQL'
SELECT 'login ' || rolname || ' createrole=' || rolcreaterole || ' super=' || rolsuper
  FROM pg_roles WHERE rolcanlogin AND rolname IN ('halvo', 'halvo_owner') ORDER BY rolname;
SELECT 'admin_on_activity_owner=' || pg_has_role('halvo', 'halvo_activity_owner', 'MEMBER WITH ADMIN OPTION');
SQL
`, time.Minute)
	if err != nil {
		return err
	}
	want := []string{
		"login halvo createrole=false super=false",
		"login halvo_owner createrole=true super=false",
		"admin_on_activity_owner=false",
	}
	got := strings.Split(strings.TrimSpace(out), "\n")
	if !slices.Equal(got, want) {
		return fmt.Errorf("database logins:\n got %q\nwant %q", got, want)
	}
	f.report.notef("two logins: %s", strings.Join(got, "; "))
	return nil
}

// check runs the index check and waits until the panel shows want as the
// available release.
func (f *flow) check(ctx context.Context, want string) error {
	if err := f.api.call(ctx, http.MethodPost, "/api/application/updates/check", nil, nil, http.StatusAccepted); err != nil {
		if status, _ := problemCode(err); status != http.StatusTooManyRequests {
			return err
		}
	}
	var last string
	err := poll(ctx, 3*time.Minute, func() (bool, error) {
		ov, err := f.overview(ctx)
		if err != nil {
			return retry(&last, err)
		}
		last = fmt.Sprintf("index %+v", ov.Index)
		if ov.Available != nil {
			last += " available " + ov.Available.Version
		}
		if ov.Available == nil || ov.Available.Version != want {
			// One check per minute (429): ask again while waiting.
			_ = f.api.call(ctx, http.MethodPost, "/api/application/updates/check", nil, nil, http.StatusAccepted)
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("available %s: %w (last: %s)", want, err, last)
	}
	return nil
}

// waitRun waits until the run ends and returns it.
func (f *flow) waitRun(ctx context.Context, id string, limit time.Duration) (openapi.UpdateRun, error) {
	var run openapi.UpdateRun
	err := poll(ctx, limit, func() (bool, error) {
		var r openapi.UpdateRun
		// The panel restarts during its own update: errors are retried.
		if err := f.api.call(ctx, http.MethodGet, "/api/application/updates/runs/"+id, nil, &r, http.StatusOK); err != nil {
			return retry(nil, err)
		}
		run = r
		switch r.State {
		case openapi.UpdateRunRequested, openapi.UpdateRunRunning:
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		step := "-"
		if run.Step != nil {
			step = string(*run.Step)
		}
		return run, fmt.Errorf("run %s: %w (last state %s step %s)", id, err, run.State, step)
	}
	return run, nil
}

func runSummary(r openapi.UpdateRun) string {
	s := fmt.Sprintf("%s %s → %s: %s", r.Target, deref(r.FromVersion), r.ToVersion, r.State)
	if r.FailedStep != nil {
		s += ", failed step " + string(*r.FailedStep)
	}
	if r.ErrorCode != nil {
		s += ", " + *r.ErrorCode
	}
	return s
}

func deref(s *string) string {
	if s == nil {
		return "-"
	}
	return *s
}

func (f *flow) startPanel(ctx context.Context, version string) (openapi.UpdateRun, error) {
	if err := f.sudo(ctx); err != nil {
		return openapi.UpdateRun{}, err
	}
	var run openapi.UpdateRun
	err := f.api.call(ctx, http.MethodPost, "/api/application/updates/panel",
		openapi.PanelUpdateRequest{Version: version}, &run, http.StatusAccepted)
	return run, err
}

func (f *flow) startNode(ctx context.Context, version string) (openapi.UpdateRun, error) {
	if err := f.sudo(ctx); err != nil {
		return openapi.UpdateRun{}, err
	}
	var runs openapi.UpdateRunList
	err := f.api.call(ctx, http.MethodPost, "/api/application/updates/nodes",
		openapi.NodeUpdateRequest{NodeIds: []openapi.NodeID{f.nodeID}, Version: version}, &runs, http.StatusAccepted)
	if err != nil {
		return openapi.UpdateRun{}, err
	}
	if len(runs.Data) != 1 {
		return openapi.UpdateRun{}, fmt.Errorf("%d node runs", len(runs.Data))
	}
	return runs.Data[0], nil
}

// panelVersion is the installed panel version as the panel reports it.
func (f *flow) panelVersion(ctx context.Context) (string, error) {
	var last, v string
	err := poll(ctx, 3*time.Minute, func() (bool, error) {
		ov, err := f.overview(ctx)
		if err != nil {
			return retry(&last, err)
		}
		v = strings.TrimPrefix(ov.Current.Version, "v")
		return !ov.Maintenance, nil
	})
	if err != nil {
		return "", fmt.Errorf("panel version: %w (last: %s)", err, last)
	}
	return v, nil
}

func (f *flow) panelUpdate(ctx context.Context) error {
	if err := f.phase("update"); err != nil {
		return err
	}
	if err := f.refuseInstallerUpgrade(ctx); err != nil {
		return err
	}
	if err := f.check(ctx, f.versions[1]); err != nil {
		return err
	}
	// TASK-0291: the check asked the root helper to pre-stage the release.
	if err := f.waitPrestaged(ctx, "panel package "+f.versions[1], "/var/lib/halvo-update/private/cache/"+f.versions[1]+".deb", "halvo-update.service", f.prestageRequired); err != nil {
		return err
	}
	run, err := f.startPanel(ctx, f.versions[1])
	if err != nil {
		return err
	}
	if run, err = f.waitRun(ctx, run.Id, 15*time.Minute); err != nil {
		return err
	}
	f.report.notef("%s", runSummary(run))
	f.notePanelTimeline(ctx, run)
	if run.State != openapi.UpdateRunSucceeded {
		return fmt.Errorf("panel update: %s (%s)", runSummary(run), deref(run.Detail))
	}
	v, err := f.panelVersion(ctx)
	if err != nil {
		return err
	}
	if v != f.versions[1] {
		return fmt.Errorf("panel reports %s after the update to %s", v, f.versions[1])
	}
	return f.paperUntouched(ctx, "after the panel update")
}

// TASK-0515 AC-03: the installer refuses the signed newer release before
// applying it. The panel and PostgreSQL keep the same systemd invocations.
func (f *flow) refuseInstallerUpgrade(ctx context.Context) error {
	const snapshot = `set -eu
dpkg-query -W -f='${Version}\n' halvo postgresql-18
systemctl show --property=InvocationID halvo.service postgresql@18-main.service`
	before, err := f.vm.must(ctx, "installer rerun: state before", snapshot, time.Minute)
	if err != nil {
		return err
	}
	res, err := f.vm.run(ctx, "installer rerun against newer release", f.installCmd(f.origin+"/rel"), 10*time.Minute)
	if err != nil {
		return err
	}
	if res.Code == 0 || !strings.Contains(res.Out, "differs from requested "+f.versions[1]) || !strings.Contains(res.Out, "halvo update apply") {
		return fmt.Errorf("installer upgrade to %s: exit %d:\n%s", f.versions[1], res.Code, tail(f.vm.clean(res.Out), 20))
	}
	after, err := f.vm.must(ctx, "installer rerun: state after", snapshot, time.Minute)
	if err != nil {
		return err
	}
	if before != after {
		return errors.New("the refused installer rerun changed a package version or restarted a service")
	}
	return nil
}

func (f *flow) nodeUpdate(ctx context.Context) error {
	if err := f.waitPrestaged(ctx, "daemon package "+f.versions[1], "/var/lib/halvod/cache/"+f.versions[1]+".deb", "", f.prestageRequired); err != nil {
		return err
	}
	run, err := f.startNode(ctx, f.versions[1])
	if err != nil {
		return err
	}
	if run, err = f.waitRun(ctx, run.Id, 15*time.Minute); err != nil {
		return err
	}
	f.report.notef("%s", runSummary(run))
	f.noteDaemonTimeline(ctx, run)
	if run.State != openapi.UpdateRunSucceeded {
		return fmt.Errorf("daemon update: %s (%s)", runSummary(run), deref(run.Detail))
	}
	if err := f.waitNode(ctx, f.versions[1], 5*time.Minute); err != nil {
		return err
	}
	return f.paperUntouched(ctx, "after the daemon update")
}

// downgrades: the panel refuses an older version (only `halvo update
// rollback` downgrades, D12), the installer refuses it, and a daemon run to
// it does not change the node.
func (f *flow) downgrades(ctx context.Context) error {
	old := f.versions[0]
	_, err := f.startPanel(ctx, old)
	if status, code := problemCode(err); status != http.StatusUnprocessableEntity || code != "validation_failed" {
		return fmt.Errorf("panel downgrade to %s: want 422 validation_failed, got %w", old, err)
	}
	f.report.notef("panel downgrade to %s: 422 validation_failed", old)
	res, err := f.vm.run(ctx, "installer downgrade", f.installCmd(f.origin+"/rel", "--version", old), 10*time.Minute)
	if err != nil {
		return err
	}
	if res.Code == 0 || !strings.Contains(res.Out, "sudo halvo update rollback") {
		return fmt.Errorf("installer downgrade to %s: exit %d:\n%s", old, res.Code, tail(f.vm.clean(res.Out), 20))
	}
	f.report.notef("installer downgrade to %s: exit %d, refused", old, res.Code)
	run, err := f.startNode(ctx, old)
	switch status, code := problemCode(err); {
	case err == nil:
		if run, err = f.waitRun(ctx, run.Id, 10*time.Minute); err != nil {
			return err
		}
		if run.State == openapi.UpdateRunSucceeded {
			return fmt.Errorf("daemon downgrade to %s succeeded", old)
		}
		f.report.notef("daemon downgrade to %s: %s", old, runSummary(run))
	case status == http.StatusUnprocessableEntity || status == http.StatusConflict:
		f.report.notef("daemon downgrade to %s: %d %s", old, status, code)
	default:
		return err
	}
	if err := f.waitNode(ctx, f.versions[1], 5*time.Minute); err != nil {
		return err
	}
	if v, err := f.panelVersion(ctx); err != nil {
		return err
	} else if v != f.versions[1] {
		return fmt.Errorf("panel version after the downgrade attempts: %s, want %s", v, f.versions[1])
	}
	return f.paperUntouched(ctx, "after the downgrade attempts")
}

// panelRollback: the broken release's panel never becomes healthy, the
// helper restores the previous package and the panel serves again on the
// previous version (D12).
func (f *flow) panelRollback(ctx context.Context) error {
	if err := f.phase("broken"); err != nil {
		return err
	}
	if err := f.check(ctx, f.versions[2]); err != nil {
		return err
	}
	run, err := f.startPanel(ctx, f.versions[2])
	if err != nil {
		return err
	}
	if run, err = f.waitRun(ctx, run.Id, 20*time.Minute); err != nil {
		return err
	}
	f.report.notef("%s", runSummary(run))
	f.notePanelTimeline(ctx, run)
	if run.State != openapi.UpdateRunRolledBack {
		return fmt.Errorf("broken panel update: want rolled_back, got %s (%s)", runSummary(run), deref(run.Detail))
	}
	v, err := f.panelVersion(ctx)
	if err != nil {
		return err
	}
	if v != f.versions[1] {
		return fmt.Errorf("panel reports %s after the rollback, want %s", v, f.versions[1])
	}
	out, err := f.vm.must(ctx, "panel package after rollback", "dpkg-query -W -f='${Version}' halvo", time.Minute)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != f.versions[1] {
		return fmt.Errorf("halvo package %q after the rollback, want %s", out, f.versions[1])
	}
	return f.paperUntouched(ctx, "after the panel rollback")
}

// nodeRollback: the broken halvod fails `doctor --quick`, the updater (the
// known-good binary, D34) reinstalls the previous package; Paper's
// container keeps running throughout (D16).
func (f *flow) nodeRollback(ctx context.Context) error {
	run, err := f.startNode(ctx, f.versions[2])
	if err != nil {
		return err
	}
	if run, err = f.waitRun(ctx, run.Id, 20*time.Minute); err != nil {
		return err
	}
	f.report.notef("%s", runSummary(run))
	f.noteDaemonTimeline(ctx, run)
	if run.State != openapi.UpdateRunRolledBack {
		return fmt.Errorf("broken daemon update: want rolled_back, got %s (%s)", runSummary(run), deref(run.Detail))
	}
	if err := f.waitNode(ctx, f.versions[1], 5*time.Minute); err != nil {
		return err
	}
	return f.paperUntouched(ctx, "after the daemon rollback")
}

// retry notes a transient error (the panel restarts during its own update,
// NodeLink reconnects) and keeps polling.
func retry(last *string, err error) (bool, error) {
	if last != nil {
		*last = err.Error()
	}
	return false, nil
}

// poll calls fn every 2 s until it returns true, an error, or limit passes.
func poll(ctx context.Context, limit time.Duration, fn func() (bool, error)) error {
	deadline := time.Now().Add(limit)
	for {
		ok, err := fn()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s", limit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// report is the run's Markdown summary (the job summary in CI, the PR
// evidence for D47(4)).
type report struct {
	path                      string
	started                   time.Time
	timed                     time.Duration
	panel                     time.Duration
	panelBudget, paperCeiling time.Duration
	lines                     []string
	// remote marks a run against an existing host (fresh-vm.sh remote).
	remote bool
	// title replaces the scenario heading and its install limits (the
	// update mode, TASK-0276, installs nothing).
	title string
}

func (r *report) step(name string, d time.Duration, err error) {
	res := "ok"
	if err != nil {
		res = "FAILED: " + strings.ReplaceAll(err.Error(), "\n", " ")
		if len(res) > 600 {
			res = res[:600] + "…"
		}
	}
	r.lines = append(r.lines, fmt.Sprintf("| %s | %s | %s |", name, d.Round(time.Second), res))
}

// The milestone names release:check criterion 6 requires in a report.
const (
	milestonePanelUsable    = "panel usable"
	milestonePaperReachable = "Paper reachable"
)

func (r *report) mark(what string, d time.Duration) {
	r.lines = append(r.lines, fmt.Sprintf("| ↳ %s | %s | |", what, d.Round(time.Second)))
	fmt.Printf("    %s after %s\n", what, d.Round(time.Second))
}

func (r *report) notef(format string, args ...any) {
	s := fmt.Sprintf(format, args...)
	r.lines = append(r.lines, fmt.Sprintf("| ↳ %s | | |", strings.ReplaceAll(s, "|", "\\|")))
	fmt.Printf("    %s\n", s)
}

func (r *report) write(runErr error) error {
	var b strings.Builder
	switch {
	case r.title != "":
		b.WriteString(r.title + "\n\nTest-signed pre-RC build with the persistent test key; not RC evidence.\n\n")
	case r.remote:
		b.WriteString("## SPEC-0012 remote-host run (test/install/fresh-vm.sh remote)\n\n")
		b.WriteString("Test-signed pre-RC run on an existing host: not the RC-INSTALL-BUDGET record, which needs the rc.1 artifacts. ")
	default:
		b.WriteString("## SPEC-0012 nested-VM regression (test/install/fresh-vm.sh)\n\n")
	}
	if r.title == "" {
		b.WriteString("The panel has a hard 120-second gate; Paper has a 900-second regression ceiling. The 300-second Paper target is not a release blocker. RC VPS measurement remains pending (SPEC-0012 D60, SPEC-0015 RC plan, checklist RC-INSTALL-BUDGET).\n\n")
	}
	if r.panel > 0 {
		fmt.Fprintf(&b, "**Command → usable panel: %s** (budget %s, SPEC-0012 D60)\n\n", r.panel.Round(time.Second), r.panelBudget)
	}
	if r.timed > 0 {
		target, ceiling := "met", "met"
		if r.timed > paperTarget {
			target = "MISSED"
		}
		if r.timed > r.paperCeiling {
			ceiling = "EXCEEDED"
		}
		kind := "nested regression ceiling"
		if r.remote {
			kind = "regression ceiling of the nested run"
		}
		fmt.Fprintf(&b, "**Command → Paper TCP connected: %s** (RC VPS target %s: %s; %s %s: %s, SPEC-0012 D60)\n\n", r.timed.Round(time.Second), paperTarget, target, kind, r.paperCeiling, ceiling)
	}
	if runErr != nil {
		fmt.Fprintf(&b, "**Result: failed**\n\n")
	} else {
		fmt.Fprintf(&b, "**Result: passed** in %s\n\n", time.Since(r.started).Round(time.Second))
	}
	b.WriteString("| Step | Time | Result |\n|---|---|---|\n")
	for _, l := range r.lines {
		b.WriteString(l + "\n")
	}
	return os.WriteFile(r.path, []byte(b.String()), 0o644) //nolint:gosec // the run's report
}

// randomPassword is the root admin's password of one run (SPEC-0001
// rules: 15–256 code points).
func randomPassword() string {
	var b [24]byte
	if _, err := io.ReadFull(randReader, b[:]); err != nil {
		panic(err)
	}
	return fmt.Sprintf("fresh-vm-%x", b)
}
