package platform

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// firewallHost is where the firewall check looks (audit J-10); tests
// replace it.
type firewallHost struct {
	UFWConf, UFWDefaults string
	UFWRules             []string
	// LookPath finds a program; Run runs it with fixed arguments and returns
	// its exit code (-1 when it could not run) and standard output.
	LookPath func(string) error
	Run      func(ctx context.Context, name string, args ...string) (int, string)
}

var hostFirewall = firewallHost{
	UFWConf:     "/etc/ufw/ufw.conf",
	UFWDefaults: "/etc/default/ufw",
	UFWRules:    []string{"/etc/ufw/user.rules", "/etc/ufw/user6.rules"},
	LookPath: func(name string) error {
		_, err := exec.LookPath(name)
		return err
	},
	Run: runFirewallTool,
}

const (
	firewallToolTimeout = 5 * time.Second
	// maxFirewallFile bounds a ufw file read (S-07).
	maxFirewallFile = 4 << 20
)

func runFirewallTool(ctx context.Context, name string, args ...string) (int, string) {
	ctx, cancel := context.WithTimeout(ctx, firewallToolTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // fixed program and arguments built from port numbers
	var out strings.Builder
	cmd.Stdout = &limitedWriter{w: &out, n: 64 << 10}
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0, out.String()
	case errors.As(err, &exitErr) && ctx.Err() == nil:
		return exitErr.ExitCode(), out.String()
	}
	return -1, ""
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		b := p[:min(len(p), l.n)]
		l.n -= len(b)
		if _, err := l.w.Write(b); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// firewallPorts are halvod's inbound TCP ports in order: the data path and
// SFTP, without loopback listeners and duplicates.
func firewallPorts(c config.Config) []int {
	var ports []int
	for _, addr := range []string{c.Listen, c.SftpListen} {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			continue
		}
		if ip, err := netip.ParseAddr(host); (err == nil && ip.Unmap().IsLoopback()) || host == "localhost" {
			continue
		}
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 || containsInt(ports, p) {
			continue
		}
		ports = append(ports, p)
	}
	return ports
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// firewallCheck is the doctor's firewall check: it reads ufw's files or
// asks firewall-cmd, and never changes either.
func firewallCheck(ctx context.Context, c config.Config, h firewallHost) doctor.Check {
	return doctor.Firewall(firewallFacts(ctx, firewallPorts(c), h))
}

// linkFirewallChecks is the firewall check of SystemInfo.checks
// (TASK-0240): only for a contract that knows NodeCheckId FIREWALL (v1.10),
// read only like the doctor's.
func linkFirewallChecks(ctx context.Context, contract string, c config.Config, h firewallHost) []doctor.Check {
	if !speaksRuntimeReports(contract) {
		return nil
	}
	return []doctor.Check{firewallCheck(ctx, c, h)}
}

func firewallFacts(ctx context.Context, ports []int, h firewallHost) doctor.FirewallFacts {
	f := doctor.FirewallFacts{Ports: ports, Allowed: map[int]bool{}}
	if conf, err := readLimited(h.UFWConf); err == nil && doctor.UFWEnabled(conf) && h.LookPath("ufw") == nil {
		f.Manager = "ufw"
		if defaults, err := readLimited(h.UFWDefaults); err == nil && doctor.UFWAcceptsInput(defaults) {
			for _, p := range ports {
				f.Allowed[p] = true
			}
			return f
		}
		var rules []string
		for _, path := range h.UFWRules {
			text, err := readLimited(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				f.Unknown = true
				return f
			}
			rules = append(rules, text)
		}
		f.Allowed = doctor.UFWAllowed(rules, ports)
		return f
	}
	if h.LookPath("firewall-cmd") != nil {
		return f
	}
	if code, out := h.Run(ctx, "firewall-cmd", "--state"); code != 0 || strings.TrimSpace(out) != "running" {
		return f
	}
	f.Manager = "firewalld"
	services := map[int]string{80: "http", 443: "https"}
	for _, p := range ports {
		code, _ := h.Run(ctx, "firewall-cmd", "--query-port="+strconv.Itoa(p)+"/tcp")
		if code != 0 && services[p] != "" {
			code, _ = h.Run(ctx, "firewall-cmd", "--query-service="+services[p])
		}
		switch code {
		case 0:
			f.Allowed[p] = true
		case 1:
		default:
			f.Unknown = true
		}
	}
	return f
}

func readLimited(path string) (string, error) {
	file, err := os.Open(path) //nolint:gosec // fixed system paths
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	b, err := io.ReadAll(io.LimitReader(file, maxFirewallFile))
	return string(b), err
}
