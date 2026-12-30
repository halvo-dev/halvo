package platform

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// rootlessKit is what the command line of RootlessKit says about the network
// of a rootless Docker (T-C13).
type rootlessKit struct {
	StateDir    string
	Net         string // the driver of the traffic out of the namespace
	PortDriver  string // the driver of the published ports
	DetachNetns bool   // the containers' namespace is not the one of dockerd
	NoLoopback  bool   // --disable-host-loopback
}

// parseRootlessKit reads the options before the command that RootlessKit runs.
// It knows only the forms --name and --name=value: an option in another form
// counts as not set, which condition then refuses.
func parseRootlessKit(argv []string) rootlessKit {
	k := rootlessKit{}
	if len(argv) == 0 {
		return k
	}
	for _, arg := range argv[1:] {
		option, ok := strings.CutPrefix(arg, "--")
		if !ok || option == "" {
			break
		}
		name, value, given := strings.Cut(option, "=")
		on := !given || value == "true"
		switch name {
		case "state-dir":
			k.StateDir = value
		case "net":
			k.Net = value
		case "port-driver":
			k.PortDriver = value
		case "detach-netns":
			k.DetachNetns = on
		case "disable-host-loopback":
			k.NoLoopback = on
		}
	}
	return k
}

// condition reports what keeps servers from being isolated behind this
// RootlessKit. Only slirp4netns is accepted: pasta did not keep to
// --disable-host-loopback before Docker 29.8, and Halvo tests no other driver.
func (k rootlessKit) condition() error {
	switch {
	case !k.NoLoopback:
		return errors.New("RootlessKit runs without --disable-host-loopback, so servers would reach the services on 127.0.0.1 of this machine; remove DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK from the settings of the rootless Docker")
	case k.Net != "slirp4netns":
		return fmt.Errorf("RootlessKit uses the network driver %q; Halvo needs slirp4netns: install it and set DOCKERD_ROOTLESS_ROOTLESSKIT_NET=slirp4netns", k.Net)
	case k.PortDriver != "builtin" && k.PortDriver != "slirp4netns":
		return fmt.Errorf("RootlessKit uses the port driver %q; Halvo needs builtin or slirp4netns", k.PortDriver)
	case !filepath.IsAbs(k.StateDir) || filepath.Clean(k.StateDir) != k.StateDir:
		return errors.New("the state directory of RootlessKit is unknown")
	}
	return nil
}
