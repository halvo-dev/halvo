package platform

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// HostReport is the result of the host requirement checks of SPEC-0002 D47
// at `halvod run` start. Missing nft does not stop the daemon: it refuses
// the affected commands. SPEC-0004 removed the loop-device requirements.
type HostReport struct {
	NFT bool
}

// hostCheck is one requirement with its fix.
type hostCheck struct {
	ok        bool
	item, fix string
}

func logChecks(logger *slog.Logger, checks []hostCheck) bool {
	all := true
	for _, c := range checks {
		if !c.ok {
			all = false
			logger.Error("host requirement missing", "requirement", c.item, "fix", c.fix)
		}
	}
	return all
}

// MinDockerVersion is the oldest Docker Engine halvod runs on. D47 sets
// Docker 29; T-C02 raises it to 29.4.3, the first release whose default
// seccomp, AppArmor and SELinux profiles block CVE-2026-31431 ("Copy Fail",
// AF_ALG) on unpatched kernels (docs/architecture/threat-model.md T-C02;
// Docker Blog, "Mitigating CVE-2026-31431 (Copy Fail) in Docker Engine",
// 2026-05-27, updated 2026-06-02: "You are not exposed if you are running
// Docker Engine v29.4.3 or later").
const MinDockerVersion = "29.4.3"

var (
	dockerVersion = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(.*)$`)
	minDocker     = [3]int{29, 4, 3}
)

// RequireDocker fails when Docker is older than MinDockerVersion (D47,
// T-C02). A pre-release of the minimum itself (29.4.3-rc.1) is older.
func RequireDocker(version string) error {
	m := dockerVersion.FindStringSubmatch(version)
	if m == nil {
		return fmt.Errorf("halvod: cannot read the Docker version %q; Docker %s or newer is required", version, MinDockerVersion)
	}
	var got [3]int
	for i := range got {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return fmt.Errorf("halvod: cannot read the Docker version %q; Docker %s or newer is required", version, MinDockerVersion)
		}
		got[i] = n
	}
	older := false
	for i := range got {
		if got[i] != minDocker[i] {
			older = got[i] < minDocker[i]
			break
		}
		if i == len(got)-1 {
			older = strings.HasPrefix(m[4], "-")
		}
	}
	if older {
		return fmt.Errorf("halvod: Docker %s is too old; install Docker %s or newer (older releases do not block CVE-2026-31431 \"Copy Fail\" in their default seccomp and AppArmor profiles)", version, MinDockerVersion)
	}
	return nil
}

// interfaceHere fails unless halvod's network namespace has the interface. The
// test of the whole daemon replaces it: its Docker has no interfaces.
var interfaceHere = func(name string) error {
	_, err := net.InterfaceByName(name)
	return err
}

// HostRoutes lists the host's IPv4 and IPv6 routes (overlap check of D14),
// without default routes and the ones of the interface except.
func HostRoutes(except string) ([]netip.Prefix, error) { return hostRoutes("/proc/net", except) }

func hostRoutes(dir, except string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	if f, err := os.Open(filepath.Join(dir, "route")); err == nil { //nolint:gosec // the kernel's files
		s := bufio.NewScanner(f)
		for s.Scan() {
			fields := strings.Fields(s.Text())
			if len(fields) < 8 || fields[0] == "Iface" || fields[0] == except {
				continue
			}
			dst, e1 := hex.DecodeString(fields[1])
			mask, e2 := hex.DecodeString(fields[7])
			if e1 != nil || e2 != nil || len(dst) != 4 || len(mask) != 4 {
				continue
			}
			bits := 0
			for _, b := range mask {
				for ; b != 0; b >>= 1 {
					bits += int(b & 1)
				}
			}
			if bits == 0 {
				continue
			}
			addr := netip.AddrFrom4([4]byte{dst[3], dst[2], dst[1], dst[0]})
			out = append(out, netip.PrefixFrom(addr, bits).Masked())
		}
		_ = f.Close()
	}
	if f, err := os.Open(filepath.Join(dir, "ipv6_route")); err == nil { //nolint:gosec // the kernel's files
		s := bufio.NewScanner(f)
		for s.Scan() {
			fields := strings.Fields(s.Text())
			if len(fields) < 10 || fields[9] == except {
				continue
			}
			dst, e1 := hex.DecodeString(fields[0])
			bits, e2 := strconv.ParseInt(fields[1], 16, 32)
			if e1 != nil || e2 != nil || len(dst) != 16 || bits == 0 {
				continue
			}
			addr := netip.AddrFrom16([16]byte(dst))
			if addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsLoopback() {
				continue
			}
			out = append(out, netip.PrefixFrom(addr, int(bits)).Masked())
		}
		_ = f.Close()
	}
	return out, nil
}
