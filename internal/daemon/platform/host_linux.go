//go:build linux

package platform

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
)

// CheckHost runs the host checks that do not stop the daemon: root and nft
// (SPEC-0002 D14). SPEC-0004 D10 removed the loop-device, discard, mkfs and
// --volume-dir checks with the loop volumes; the storage facts are the
// doctor checks (§ 13). Each failure is logged with its fix.
func CheckHost(_ context.Context, logger *slog.Logger) HostReport {
	_, nftErr := exec.LookPath("nft")
	checks := []hostCheck{
		{os.Geteuid() == 0, "halvod runs as root", "run halvod as root (the one-command installer sets up the service)"},
		{nftErr == nil, "nftables (nft)", "install nftables"},
	}
	logChecks(logger, checks)
	return HostReport{NFT: nftErr == nil}
}
