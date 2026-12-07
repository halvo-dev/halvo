package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	openapi "github.com/halvo/halvo/gen/openapi"
)

// The update mode of a remote host (TASK-0276, fresh-vm.sh update): the
// host keeps its install, its users, its node certificate and the running
// Paper server; a newer build signed with the same persistent test key is
// served through the tunnel, and the panel and the daemon update through
// the normal API, as an operator updates in place. The login comes from
// the host's handover file of the earlier remote run; it is read over ssh
// into memory only, registered for redaction and never printed.

// handoverLogin is what the update mode needs from the handover file.
type handoverLogin struct {
	panelURL, fingerprint, user, password, totpSecret string
}

var (
	handoverPanel       = regexp.MustCompile(`(?m)^Panel:\s+(\S+)$`)
	handoverFingerprint = regexp.MustCompile(`(?m)^Certificate:.*fingerprint\s+(\S+)$`)
	handoverUser        = regexp.MustCompile(`(?m)^Username:\s+(\S+)$`)
	handoverPassword    = regexp.MustCompile(`(?m)^Password:\s+(\S+)$`)
	handoverTOTP        = regexp.MustCompile(`(?m)^TOTP secret:\s+(\S+)`)
)

// parseHandover reads the file handoverText writes. Errors never quote it.
func parseHandover(text string) (handoverLogin, error) {
	get := func(re *regexp.Regexp) string {
		if m := re.FindStringSubmatch(text); m != nil {
			return m[1]
		}
		return ""
	}
	h := handoverLogin{
		panelURL:    get(handoverPanel),
		fingerprint: get(handoverFingerprint),
		user:        get(handoverUser),
		password:    get(handoverPassword),
		totpSecret:  get(handoverTOTP),
	}
	var missing []string
	for name, v := range map[string]string{"certificate fingerprint": h.fingerprint, "username": h.user, "password": h.password, "TOTP secret": h.totpSecret} {
		if v == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return h, fmt.Errorf("handover file: no %s", strings.Join(missing, ", "))
	}
	return h, nil
}

// readHandover fetches the handover file over ssh. The output goes to
// memory only: never to the command log.
func readHandover(ctx context.Context, ssh, path string) (handoverLogin, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, ssh)
	cmd.Stdin = strings.NewReader("set -eu\ntest \"$(stat -c %a " + shellQuote(path) + ")\" = 600\ncat " + shellQuote(path) + "\n")
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		// stderr comes from stat/cat only; stdout (the secrets) is dropped.
		return handoverLogin{}, fmt.Errorf("read %s (must exist with mode 0600): %w: %s", path, err, tail(errb.String(), 5))
	}
	return parseHandover(out.String())
}

// signIn logs in with password and TOTP (mfa_pending) on a fresh client.
func signIn(ctx context.Context, panel string, h handoverLogin) (*api, error) {
	a, err := newAPI(panel, h.fingerprint)
	if err != nil {
		return nil, err
	}
	var lr openapi.LoginResult
	if err := a.call(ctx, http.MethodPost, "/api/client/auth/login", openapi.LoginRequest{Identifier: h.user, Password: h.password}, &lr, http.StatusOK); err != nil {
		return nil, err
	}
	switch lr.State {
	case openapi.Authenticated:
		return a, nil
	case openapi.MfaPending:
	default:
		return nil, fmt.Errorf("login state %s", lr.State)
	}
	code, err := totp(h.totpSecret, time.Now())
	if err != nil {
		return nil, err
	}
	var res openapi.LoginResult
	if err := a.call(ctx, http.MethodPost, "/api/client/auth/mfa/totp", openapi.MfaCodeVerify{Code: &code}, &res, http.StatusOK); err != nil {
		return nil, err
	}
	if res.State != openapi.Authenticated {
		return nil, fmt.Errorf("state after TOTP: %s", res.State)
	}
	return a, nil
}

// waitNextTOTPStep returns at the start of the next 30-second TOTP step,
// so a second sign-in never reuses a code the panel already accepted.
func waitNextTOTPStep(ctx context.Context) error {
	now := time.Now()
	next := now.Truncate(30 * time.Second).Add(30*time.Second + time.Second)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(next.Sub(now)):
		return nil
	}
}

func runUpdate(ctx context.Context, args []string) error {
	fs := newFlags("update")
	sshCmd := fs.String("ssh", "", "the host's ssh wrapper (vm-ssh)")
	panel := fs.String("panel", "", "the panel as this machine reaches it (default: the handover file's URL)")
	site := fs.String("site", "", "the served directory (the channel file is swapped in it)")
	phases := fs.String("phases", "", "directory with the update/ channel index")
	version := fs.String("version", "", "the release to update the panel and the daemon to")
	handover := fs.String("handover", "/root/halvo-handover.txt", "host path of the root admin's login (0600, never printed)")
	logPath := fs.String("log", "", "host command log")
	reportPath := fs.String("report", "", "Markdown report")
	conditions := fs.String("conditions", "unspecified", "recorded conditions")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *sshCmd == "" || *site == "" || *phases == "" || *version == "" || *logPath == "" || *reportPath == "" {
		return errors.New("update: -ssh, -site, -phases, -version, -log and -report are required")
	}
	logFile, err := os.Create(*logPath)
	if err != nil {
		return err
	}
	defer func() { _ = logFile.Close() }()
	h, err := readHandover(ctx, *sshCmd, *handover)
	if err != nil {
		return err
	}
	f := &flow{site: *site, phases: *phases, versions: []string{"", *version, ""}, password: h.password}
	f.vm = &vm{ssh: *sshCmd, log: logFile}
	for _, s := range []string{h.password, h.totpSecret} {
		f.vm.secret(s)
	}
	f.report = &report{path: *reportPath, started: time.Now(), title: "## In-place update of a remote host (test/install/fresh-vm.sh update)"}
	f.report.notef("Measurement conditions: %s", *conditions)
	if *panel == "" {
		*panel = h.panelURL
	}
	err = f.update(ctx, *panel, h)
	if werr := f.report.write(err); werr != nil && err == nil {
		err = werr
	}
	return err
}

// update runs the in-place update steps in order.
func (f *flow) update(ctx context.Context, panel string, h handoverLogin) error {
	target := f.versions[1]
	var from string
	steps := []flowStep{
		{"sign in with the handover login (password + TOTP)", func(ctx context.Context) error {
			a, err := signIn(ctx, panel, h)
			if err != nil {
				return err
			}
			f.api = a
			ov, err := f.overview(ctx)
			if err != nil {
				return err
			}
			if len(ov.Nodes) != 1 {
				return fmt.Errorf("%d nodes, the update mode expects one", len(ov.Nodes))
			}
			f.nodeID = ov.Nodes[0].NodeId
			var servers openapi.AdminServerList
			if err := f.api.call(ctx, http.MethodGet, "/api/application/servers", nil, &servers, http.StatusOK); err != nil {
				return err
			}
			if len(servers.Data) != 1 {
				return fmt.Errorf("%d servers, the update mode expects one (Paper)", len(servers.Data))
			}
			f.serverID = servers.Data[0].Id
			from = strings.TrimPrefix(ov.Current.Version, "v")
			f.report.notef("installed: panel %s, node %s %s", from, f.nodeID, deref(ov.Nodes[0].Version))
			if f.containerAt, err = f.containerStartedAt(ctx); err != nil {
				return err
			}
			return f.waitRunning(ctx, 2*time.Minute)
		}},
		{"panel update → " + target, f.panelUpdate},
		{"daemon update → " + target + " with Paper running", f.nodeUpdate},
		{"the handover login still signs in (new session, next TOTP step)", func(ctx context.Context) error {
			if err := waitNextTOTPStep(ctx); err != nil {
				return err
			}
			a, err := signIn(ctx, panel, h)
			if err != nil {
				return err
			}
			var ov openapi.UpdateOverview
			if err := a.call(ctx, http.MethodGet, "/api/application/updates", nil, &ov, http.StatusOK); err != nil {
				return err
			}
			f.report.notef("signed in again; panel reports %s", ov.Current.Version)
			return nil
		}},
	}
	for _, s := range steps {
		start := time.Now()
		fmt.Printf("==> %s\n", s.name)
		err := s.fn(ctx)
		f.report.step(s.name, time.Since(start), err)
		if err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	return nil
}
