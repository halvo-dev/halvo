package clientip

import (
	"bufio"
	_ "embed"
	"fmt"
	"net/netip"
	"strings"
)

//go:embed cloudflare_ranges.txt
var cloudflareRanges string

// CloudflareRanges returns the Cloudflare edge ranges bundled with the release;
// they are never fetched at runtime (ADR-0002).
func CloudflareRanges() []netip.Prefix { return bundledRanges }

var bundledRanges = mustRanges(cloudflareRanges)

func mustRanges(s string) []netip.Prefix {
	var out []netip.Prefix
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p, err := netip.ParsePrefix(line)
		if err != nil {
			panic(fmt.Sprintf("clientip: bundled Cloudflare range %q: %v", line, err))
		}
		out = append(out, p.Masked())
	}
	return out
}
