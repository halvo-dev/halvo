package platform

import (
	"strings"
	"testing"
)

// kitArgs is the command line that dockerd-rootless.sh gives RootlessKit.
const kitArgs = "rootlesskit --state-dir=/run/user/995/dockerd-rootless --net=slirp4netns --mtu=65520 --slirp4netns-sandbox=auto --slirp4netns-seccomp=auto --disable-host-loopback --port-driver=builtin --copy-up=/etc --copy-up=/run --propagation=rslave --detach-netns /usr/bin/dockerd-rootless.sh"

// Only a RootlessKit that says it keeps containers from 127.0.0.1, with the
// drivers Halvo knows, meets the conditions. What it hands to dockerd does not
// count, and neither does an option in a form that halvod cannot read.
//
// Task: TASK-0585 AC-02
func TestAttackRootlessKitConditions(t *testing.T) {
	for name, tc := range map[string]struct {
		from, to string
		want     string // part of the refusal, "" for none
	}{
		"as Docker starts it":      {},
		"slirp4netns for ports":    {from: "--port-driver=builtin", to: "--port-driver=slirp4netns"},
		"option with a value":      {from: "--disable-host-loopback", to: "--disable-host-loopback=true"},
		"without the option":       {from: "--disable-host-loopback ", want: "--disable-host-loopback"},
		"option off":               {from: "--disable-host-loopback", to: "--disable-host-loopback=false", want: "--disable-host-loopback"},
		"turned off again":         {from: "--disable-host-loopback", to: "--disable-host-loopback --disable-host-loopback=false", want: "--disable-host-loopback"},
		"option of dockerd":        {from: "--disable-host-loopback", to: "/usr/bin/dockerd-rootless.sh --disable-host-loopback", want: "--disable-host-loopback"},
		"another form":             {from: "--disable-host-loopback", to: "-disable-host-loopback", want: "--disable-host-loopback"},
		"pasta":                    {from: "--net=slirp4netns", to: "--net=pasta", want: "slirp4netns"},
		"the network of the host":  {from: "--net=slirp4netns", to: "--net=host", want: "slirp4netns"},
		"no network driver":        {from: "--net=slirp4netns ", want: "slirp4netns"},
		"another port driver":      {from: "--port-driver=builtin", to: "--port-driver=implicit", want: "port driver"},
		"no state directory":       {from: "--state-dir=/run/user/995/dockerd-rootless ", want: "state directory"},
		"state directory with ..":  {from: "/run/user/995/dockerd-rootless ", to: "/run/user/995/../../x ", want: "state directory"},
		"relative state directory": {from: "/run/user/995/dockerd-rootless ", to: "run ", want: "state directory"},
	} {
		t.Run(name, func(t *testing.T) {
			line := kitArgs
			if tc.from != "" {
				line = strings.Replace(kitArgs, tc.from, tc.to, 1)
				if line == kitArgs {
					t.Fatal("the test changes nothing")
				}
			}
			err := parseRootlessKit(strings.Fields(line)).condition()
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v, want %q", err, tc.want)
			}
		})
	}
	if k := parseRootlessKit(strings.Fields(kitArgs)); !k.DetachNetns || k.StateDir != "/run/user/995/dockerd-rootless" {
		t.Errorf("%+v", k)
	}
	if err := parseRootlessKit(nil).condition(); err == nil {
		t.Error("a process without a command line passes")
	}
}
