package platform

import (
	"context"
	"net/netip"

	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/store"
)

// The flags for the subnets of the halvo network, and their names in an environment.
const (
	flagIPv4 = "bridge-ipv4-subnet"
	flagIPv6 = "bridge-ipv6-subnet"
)

var settingIPv4, settingIPv6 = config.EnvKey(flagIPv4), config.EnvKey(flagIPv6)

// operatorSet reports a flag that the command line or the environment sets, also
// to its default.
func operatorSet(c config.Config, flag string) bool {
	s, _ := c.Setting(flag)
	return s.Source != config.SourceDefault
}

// loadSubnets lets guard choose the subnets that the operator did not set, and
// gives it the choice that this node keeps in db (TASK-0710).
func loadSubnets(ctx context.Context, c config.Config, db *store.Store, guard *network.Guard) error {
	guard.ChooseIPv4, guard.ChooseIPv6 = !operatorSet(c, flagIPv4), !operatorSet(c, flagIPv6)
	guard.SaveSubnets = func(ctx context.Context, s network.SubnetChoice) error {
		return db.SetBridgeSubnets(ctx, store.BridgeSubnets{IPv4: store.BridgeSubnet(s.IPv4), IPv6: store.BridgeSubnet(s.IPv6)})
	}
	kept, err := db.BridgeSubnets(ctx)
	if err != nil {
		return err
	}
	return guard.LoadSubnets(ctx, network.SubnetChoice{IPv4: network.ChosenSubnet(kept.IPv4), IPv6: network.ChosenSubnet(kept.IPv6)})
}

// withSubnets is live with the subnets that the halvo network has.
func withSubnets(live func() liveSettings, subnets func() (ipv4, ipv6 netip.Prefix)) func() liveSettings {
	return func() liveSettings {
		s := live()
		s.BridgeIPv4, s.BridgeIPv6 = subnets()
		return s
	}
}
