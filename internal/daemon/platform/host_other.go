//go:build !linux

package platform

import (
	"context"
	"log/slog"
)

// CheckHost reports every Linux requirement as missing on other systems
// (development only): project quotas and the firewall are unavailable.
func CheckHost(_ context.Context, logger *slog.Logger) HostReport {
	logChecks(logger, []hostCheck{{false, "Linux host (project quotas, nftables)", "run halvod on a supported Linux host (Ubuntu 24.04/26.04, Debian 12/13)"}})
	return HostReport{}
}
