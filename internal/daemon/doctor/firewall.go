package doctor

import (
	"strconv"
	"strings"
)

// FirewallFacts are the observations of the firewall check (audit J-10).
type FirewallFacts struct {
	// Manager is "ufw" or "firewalld" when one is active, "" otherwise.
	Manager string
	// Ports are halvod's inbound TCP ports (data path, SFTP) in order;
	// loopback listeners are left out.
	Ports []int
	// Allowed are the ports the manager allows.
	Allowed map[int]bool
	// Unknown is true when the manager's rules could not be read.
	Unknown bool
}

// Firewall reports whether an active ufw or firewalld allows halvod's
// ports. It only reads; the fix prints the exact allow commands.
func Firewall(f FirewallFacts) Check {
	c := Check{ID: "firewall", Status: OK}
	switch {
	case f.Manager == "":
		c.Detail = "no active ufw or firewalld"
		return c
	case len(f.Ports) == 0:
		c.Detail = f.Manager + " is active; halvod listens on loopback only"
		return c
	}
	var missing []int
	for _, p := range f.Ports {
		if f.Unknown || !f.Allowed[p] {
			missing = append(missing, p)
		}
	}
	switch {
	case len(missing) == 0:
		c.Detail = f.Manager + " is active and allows " + portList(f.Ports)
		if f.Manager == "ufw" {
			c.Detail += "; game ports published by Docker bypass ufw"
		}
		return c
	case f.Unknown:
		c.Detail = f.Manager + " is active; its rules could not be read (run halvod doctor as root)"
	default:
		c.Detail = f.Manager + " is active and does not allow " + portList(missing) + ": the console, file manager and SFTP fail from outside"
	}
	c.Status, c.Fix = Warning, "allow halvod's ports: "+FirewallCommands(f.Manager, missing)
	c.FirewallManager, c.FirewallBlockedPorts = f.Manager, missing
	return c
}

// FirewallCommands is the shell line that allows ports in manager.
func FirewallCommands(manager string, ports []int) string {
	var cmds []string
	switch manager {
	case "ufw":
		for _, p := range ports {
			cmds = append(cmds, "sudo ufw allow "+strconv.Itoa(p)+"/tcp")
		}
	case "firewalld":
		args := ""
		for _, p := range ports {
			args += " --add-port=" + strconv.Itoa(p) + "/tcp"
		}
		// Permanent and runtime, without --reload.
		cmds = []string{"sudo firewall-cmd --permanent" + args, "sudo firewall-cmd" + args}
	}
	return strings.Join(cmds, " && ")
}

func portList(ports []int) string {
	s := make([]string, len(ports))
	for i, p := range ports {
		s[i] = strconv.Itoa(p) + "/tcp"
	}
	return strings.Join(s, ", ")
}

// UFWEnabled reports ENABLED=yes in /etc/ufw/ufw.conf.
func UFWEnabled(conf string) bool {
	return confValue(conf, "ENABLED") == "yes"
}

// UFWAcceptsInput reports DEFAULT_INPUT_POLICY="ACCEPT" in /etc/default/ufw:
// ufw then blocks no inbound port.
func UFWAcceptsInput(defaults string) bool {
	return confValue(defaults, "DEFAULT_INPUT_POLICY") == "ACCEPT"
}

func confValue(text, key string) string {
	v := ""
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, key+"="); ok {
			v = strings.Trim(rest, `"'`)
		}
	}
	return v
}

// UFWAllowed returns the ports of ports that an inbound allow or limit rule
// for TCP admits, read from the "### tuple ###" comments ufw keeps in
// user.rules and user6.rules. The check reads allow rules only: a deny rule
// ordered before an allow rule is not detected.
func UFWAllowed(rules []string, ports []int) map[int]bool {
	out := map[int]bool{}
	for _, text := range rules {
		for line := range strings.Lines(text) {
			rest, ok := strings.CutPrefix(strings.TrimSpace(line), "### tuple ### ")
			if !ok {
				continue
			}
			f := strings.Fields(rest)
			if len(f) < 7 || (f[0] != "allow" && f[0] != "limit") || (f[1] != "tcp" && f[1] != "any") || !inbound(f[6:]) {
				continue
			}
			for _, p := range ports {
				if portMatches(f[2], p) {
					out[p] = true
				}
			}
		}
	}
	return out
}

func inbound(fields []string) bool {
	for _, f := range fields {
		if f == "in" || strings.HasPrefix(f, "in_") {
			return true
		}
	}
	return false
}

// portMatches reports whether ufw's dport field ("any", "22", "80,443",
// "8000:9000" or a list of these) covers port.
func portMatches(field string, port int) bool {
	if field == "any" {
		return true
	}
	for item := range strings.SplitSeq(field, ",") {
		lo, hi, isRange := strings.Cut(item, ":")
		if !isRange {
			hi = lo
		}
		l, err1 := strconv.Atoi(lo)
		h, err2 := strconv.Atoi(hi)
		if err1 == nil && err2 == nil && l <= port && port <= h {
			return true
		}
	}
	return false
}
