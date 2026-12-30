package network

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// This file chooses the subnets of a new halvo network where the operator set
// none and a default is in use (TASK-0710). The choice belongs to the node: it is
// saved before Docker creates the network, and once the network existed it stays,
// also after a restart, for another MTU and after somebody removed the network.
// An existing network never moves: one in another range of the lists, made by an
// earlier version or for a setting that is gone, becomes the choice. A subnet of
// the operator is never replaced.

// The ranges for a new network, the default first. Docker gives the next compose
// project a range of its default pools, 172.17.0.0 to 172.31.255.255 and
// 192.168.0.0/16, so the others are outside of them. They also avoid what hosters
// and other software on a node often use, such as 10.0.0.0/16, 10.88.0.0/13 and
// 10.128.0.0/9. The second one is outside of 10.0.0.0/8, which many VPNs route as
// a whole. A /20 has four times the addresses that a Linux bridge has ports.
var (
	rangesIPv4 = prefixes(DefaultIPv4, "172.16.208.0/20", "10.71.208.0/20", "10.77.208.0/20", "10.83.208.0/20")
	rangesIPv6 = prefixes(DefaultIPv6, "fd48:616c:766f:1::/64", "fd48:616c:766f:2::/64")
)

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, p := range list {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}

// ChosenSubnet is a subnet that halvod chose, or the zero value. It is Confirmed
// once Docker had a network with it; before, the next check chooses again.
type ChosenSubnet struct {
	Subnet    netip.Prefix
	Confirmed bool
}

// SubnetChoice is what the node keeps. A family with a setting is not in use.
type SubnetChoice struct{ IPv4, IPv6 ChosenSubnet }

// SubnetState is what `halvod doctor` says about the subnets.
type SubnetState struct {
	// Chosen are the subnets of the network that are not the default, although
	// the operator set none.
	Chosen []netip.Prefix
	// Fix says how to get past a refusal because of the subnets.
	Fix string
}

// SubnetError refuses the halvo network because of its subnets.
type SubnetError struct {
	Problem, Fix string
	cause        error // what Docker said, if it refused
}

func (e *SubnetError) Error() string { return "network: " + e.Problem + "; " + e.Fix }

func (e *SubnetError) Unwrap() error { return e.cause }

// family is one of the two subnets of c.
type family struct {
	setting string
	ranges  []netip.Prefix
	// free: neither the operator nor an earlier network decided.
	free   bool
	subnet *netip.Prefix
	choice *ChosenSubnet // nil with a setting of the operator
}

func (g *Guard) families(c *Config) []family {
	v4 := family{setting: c.SettingIPv4, ranges: rangesIPv4, subnet: &c.IPv4}
	v6 := family{setting: c.SettingIPv6, ranges: rangesIPv6, subnet: &c.IPv6}
	if g.ChooseIPv4 {
		v4.choice, v4.free = &g.choice.IPv4, !g.choice.IPv4.Confirmed
	}
	if g.ChooseIPv6 {
		v6.choice, v6.free = &g.choice.IPv6, !g.choice.IPv6.Confirmed
	}
	return []family{v4, v6}
}

// LoadSubnets takes over the choice that the node kept and what the network has
// now. It comes before Start and before the egress rules of running containers.
func (g *Guard) LoadSubnets(ctx context.Context, kept SubnetChoice) error {
	unlock, err := g.lockNetwork(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	g.choice = kept
	config := g.config()
	for _, f := range g.families(&config) {
		if f.choice != nil && f.choice.Subnet.IsValid() {
			*f.subnet = f.choice.Subnet
		}
	}
	subnets := config
	subnets.PanelAddrs = nil // an invalid one refuses the rules, not the daemon
	if err = subnets.Validate(); err != nil {
		return err
	}
	g.setSubnets(config)
	if n, err := g.look(ctx); err == nil && n != nil { // else Start says why
		if config = g.adoptSubnets(n); n.verify(config) == nil {
			g.setSubnets(config)
		}
	}
	return nil
}

// Subnets are the subnets of the halvo network, as of now.
func (g *Guard) Subnets() (ipv4, ipv6 netip.Prefix) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.Config.IPv4, g.Config.IPv6
}

// SubnetState is the state as of the last report to OnBridge.
func (g *Guard) SubnetState() SubnetState {
	g.mu.Lock()
	defer g.mu.Unlock()
	return SubnetState{Chosen: slices.Clone(g.subnets.Chosen), Fix: g.subnets.Fix}
}

// setSubnets makes the subnets of c the ones of the node. With other ones the
// guard is not verified until refresh knows their gateway, and a failure of the
// MTU with the former ones says nothing.
func (g *Guard) setSubnets(c Config) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Config.IPv4 == c.IPv4 && g.Config.IPv6 == c.IPv6 {
		return
	}
	g.Config.IPv4, g.Config.IPv6 = c.IPv4, c.IPv6
	g.verified, g.mtuFailed = false, mtuFailure{}
	g.notifyLocked()
}

// adoptSubnets takes a range of the lists from the network n, unless a setting
// decided: servers may run in it, whatever the node kept. The caller holds the
// network lock and verifies n with the result before it calls setSubnets.
func (g *Guard) adoptSubnets(n *NetworkInfo) Config {
	config := g.config()
	has := []netip.Prefix{n.IPv4, n.IPv6}
	for i, f := range g.families(&config) {
		if f.choice != nil && slices.Contains(f.ranges, has[i]) {
			*f.subnet = has[i]
		}
	}
	return config
}

// chooseSubnets decides on the subnets for a network that is missing and saves
// them. A subnet that is decided already is only checked. Ranges that Docker
// refused together are not tried again before the others. passed names the
// defaults that are in use. The caller holds the network lock.
func (g *Guard) chooseSubnets(ctx context.Context) (config Config, passed []string, err error) {
	config = g.config()
	families := g.families(&config)
	free := slices.ContainsFunc(families, func(f family) bool { return f.free })
	if free {
		// The panel can be behind the default route, so no route tells of it.
		g.mu.Lock()
		known := g.PanelKnown
		g.mu.Unlock()
		if !known {
			if err = g.resolve(ctx); err != nil {
				return config, nil, err
			}
		}
	}
	taken, err := g.taken(ctx, "")
	if err != nil {
		return config, nil, err
	}
	forNew := slices.Clone(taken)
	for _, a := range g.config().PanelAddrs {
		a = a.Unmap()
		forNew = append(forNew, use{netip.PrefixFrom(a, a.BitLen()), "the address " + a.String() + " of the panel"})
	}
	var refused refusal
	var ranges [2][]netip.Prefix // that are left for each family
	var used [2][]string
	for i, f := range families {
		if !f.free {
			if f.choice != nil { // not what a network that is gone had
				*f.subnet = f.choice.Subnet
			}
			refused.check(f, taken)
			ranges[i] = []netip.Prefix{*f.subnet}
			continue
		}
		for _, r := range f.ranges {
			if by := overlap(r, forNew); by == "" {
				ranges[i] = append(ranges[i], r)
			} else {
				used[i] = append(used[i], r.String()+" overlaps "+by)
			}
		}
		if len(ranges[i]) == 0 {
			refused.add(f.setting, "no range for the halvo network is free: "+strings.Join(used[i], ", "))
		}
	}
	if err = refused.err(); err != nil {
		return config, nil, err
	}
	next, ok := nextSubnets(ranges, g.refused)
	if !ok { // from the start again: Docker may have changed its mind
		g.refused = nil
		next, _ = nextSubnets(ranges, nil)
	}
	for i, f := range families {
		*f.subnet = next[i]
		switch {
		case !f.free || next[i] == f.ranges[0]:
		case !slices.Contains(ranges[i], f.ranges[0]):
			passed = append(passed, used[i][0])
		default:
			passed = append(passed, "Docker refuses "+f.ranges[0].String())
		}
	}
	g.setSubnets(config)
	if !free {
		return config, passed, nil
	}
	for _, f := range families {
		if f.free {
			f.choice.Subnet = *f.subnet
		}
	}
	return config, passed, g.saveSubnets(ctx)
}

// nextSubnets returns the first pair of ranges that is not in refused: the first
// of both families, then those with the fewest steps away from them, because
// Docker does not say which of the two it refuses.
func nextSubnets(ranges [2][]netip.Prefix, refused [][2]netip.Prefix) (next [2]netip.Prefix, ok bool) {
	for steps := range len(ranges[0]) + len(ranges[1]) {
		for v6 := range min(steps+1, len(ranges[1])) {
			v4 := steps - v6
			if v4 >= len(ranges[0]) {
				continue
			}
			next = [2]netip.Prefix{ranges[0][v4], ranges[1][v6]}
			if !slices.Contains(refused, next) {
				return next, true
			}
		}
	}
	return [2]netip.Prefix{}, false
}

// poolOverlaps reports that Docker refused a subnet because it is in use. halvod
// looks for that itself before, but cannot see everything that Docker sees.
func poolOverlaps(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "overlap")
}

// creationRefused explains why Docker did not create the network with the subnets
// of config. After an overlap the next check takes other ranges, if it is free
// to; for any other reason it tries the same ones again. The caller holds the
// network lock.
func (g *Guard) creationRefused(config Config, err error) error {
	if interrupted(err) {
		return err
	}
	free := slices.ContainsFunc(g.families(&config), func(f family) bool { return f.free })
	again := "goes on with the same subnets"
	switch {
	case poolOverlaps(err) && free:
		g.refused = append(g.refused, [2]netip.Prefix{config.IPv4, config.IPv6})
		again = "tries the next range"
	case !poolOverlaps(err) && !free:
		return err // the subnets were good before
	}
	// Docker does not say which of the two it refuses.
	return &SubnetError{cause: err, Problem: "Docker does not create the halvo network with " + config.IPv4.String() + " and " + config.IPv6.String() + ": " + err.Error(),
		Fix: "remove the cause; halvod " + again + " within 10 seconds. Or set " + config.SettingIPv4 + " and " + config.SettingIPv6 + " to a range that is free and restart halvod"}
}

// confirmSubnets makes the subnets of a network that Docker has the ones of this
// node. Servers go on when they cannot be saved; the next check tries it again.
func (g *Guard) confirmSubnets(ctx context.Context, config Config) {
	var chosen []netip.Prefix
	for _, f := range g.families(&config) {
		if f.choice == nil {
			continue
		}
		if has := (ChosenSubnet{Subnet: *f.subnet, Confirmed: true}); *f.choice != has {
			*f.choice, g.unsaved = has, true
		}
		if *f.subnet != f.ranges[0] {
			chosen = append(chosen, *f.subnet)
		}
	}
	g.mu.Lock()
	g.subnets = SubnetState{Chosen: chosen}
	g.mu.Unlock()
	if !g.unsaved {
		return
	}
	if err := g.saveSubnets(ctx); err != nil {
		g.logger().Error("the subnets of the halvo network could not be saved; halvod tries again", "error", err.Error())
	}
}

func (g *Guard) saveSubnets(ctx context.Context) error {
	g.unsaved = true
	if g.SaveSubnets != nil {
		if err := g.SaveSubnets(ctx, g.choice); err != nil {
			return fmt.Errorf("network: saving the subnets of the halvo network: %w", err)
		}
	}
	g.unsaved = false
	return nil
}

// use is a network that is there already, and what it is.
type use struct {
	network netip.Prefix
	by      string
}

// taken lists the subnets of the other Docker networks and the host routes,
// without the routes of the interface own.
func (g *Guard) taken(ctx context.Context, own string) ([]use, error) {
	others, err := g.Docker.Subnets(ctx, NetworkName)
	if err != nil {
		return nil, err
	}
	out := make([]use, 0, len(others))
	for _, o := range others {
		out = append(out, use{o, o.String() + " of another Docker network"})
	}
	if g.Routes == nil {
		return out, nil
	}
	routes, err := g.Routes(own)
	if err != nil {
		return nil, err
	}
	for _, r := range routes {
		out = append(out, use{r, "the host route " + r.String()})
	}
	return out, nil
}

// overlap names what p overlaps, or nothing.
func overlap(p netip.Prefix, taken []use) string {
	if i := slices.IndexFunc(taken, func(u use) bool { return u.network.Overlaps(p) }); i >= 0 {
		return taken[i].by
	}
	return ""
}

// checkSubnets refuses subnets that another Docker network has or a host route
// covers. The routes of the interface own do not count.
func (g *Guard) checkSubnets(ctx context.Context, config Config, own string) error {
	taken, err := g.taken(ctx, own)
	if err != nil {
		return err
	}
	var refused refusal
	for _, f := range g.families(&config) {
		refused.check(f, taken)
	}
	return refused.err()
}

// refusal collects what is wrong with the two subnets.
type refusal struct{ problems, settings []string }

func (r *refusal) add(setting, problem string) {
	r.problems, r.settings = append(r.problems, problem), append(r.settings, setting)
}

func (r *refusal) check(f family, taken []use) {
	if by := overlap(*f.subnet, taken); by != "" {
		r.add(f.setting, f.subnet.String()+" of the halvo network overlaps "+by)
	}
}

func (r *refusal) err() error {
	if len(r.problems) == 0 {
		return nil
	}
	return &SubnetError{Problem: strings.Join(r.problems, "; "),
		Fix: "remove the cause, and halvod goes on within 10 seconds, or set " + strings.Join(r.settings, " and ") + " to a range that is free and restart halvod"}
}

// otherSubnets is the refusal of a network that differs only in its subnets.
func (n *NetworkInfo) otherSubnets(config Config) error {
	var has, wants, settings []string
	for _, f := range []struct {
		setting    string
		has, wants netip.Prefix
	}{{config.SettingIPv4, n.IPv4, config.IPv4}, {config.SettingIPv6, n.IPv6, config.IPv6}} {
		if f.has != f.wants {
			has, wants, settings = append(has, f.has.String()), append(wants, f.wants.String()), append(settings, f.setting)
		}
	}
	return &SubnetError{Problem: "an existing Docker network halvo has other settings: it has " + strings.Join(has, " and ") + ", but halvod is to use " + strings.Join(wants, " and "),
		Fix: "stop all servers of the node, run `docker network rm halvo` and wait 10 seconds, or set " + strings.Join(settings, " and ") + " to what the network has and restart halvod"}
}
