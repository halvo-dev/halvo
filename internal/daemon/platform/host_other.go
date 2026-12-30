//go:build !linux

package platform

import (
	"context"
	"errors"
	"log/slog"
)

// CheckHost reports every Linux requirement as missing on other systems
// (development only): project quotas and the firewall are unavailable.
func CheckHost(_ context.Context, logger *slog.Logger) HostReport {
	logChecks(logger, []hostCheck{{false, "Linux host (project quotas, nftables)", "run halvod on a supported Linux host (Ubuntu 24.04/26.04, Debian 12/13)"}})
	return HostReport{}
}

// useOf reports nothing on other systems: there is no mount table to assign
// the directories to (hostMountinfo).
func useOf(string) (directoryUse, error) { return directoryUse{}, errors.ErrUnsupported }

func useOnHost(string) func(string) (directoryUse, error) { return useOf }
