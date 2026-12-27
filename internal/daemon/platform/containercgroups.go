package platform

import (
	"context"
	"fmt"
	"time"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/shared/backoff"
)

const (
	// cgroupStartTimeout bounds what the running containers may delay the
	// start of halvod.
	cgroupStartTimeout = 10 * time.Second
	cgroupRetryMin     = time.Minute
	cgroupRetryMax     = 10 * time.Minute
)

// containerCgroups looks after the cgroups of the containers that run when
// halvod starts. The runtime does it for every container it starts itself.
type containerCgroups struct {
	// own is docker.Runtime.OwnRunning, the short part of seal.
	own func(context.Context) error
	// seal is docker.Runtime.SealRunning, which logs a failure once.
	seal func(context.Context) error
	// again is docker.Runtime.SealLeft.
	again <-chan struct{}
	left  bool
}

// start does what is short before the first command. No server waits for the
// rest, which can take long.
func (c *containerCgroups) start(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, cgroupStartTimeout)
	defer cancel()
	c.left = c.own(ctx) != nil
}

// run does the rest at once, and repeats it with growing pauses until nothing
// is left. After that it waits for a start that leaves something.
func (c *containerCgroups) run(ctx context.Context) {
	c.left = c.left && c.seal(ctx) != nil
	for {
		if !c.left {
			select {
			case <-ctx.Done():
				return
			case <-c.again:
				c.left = true
			}
		}
		for pause := backoff.New(cgroupRetryMin, cgroupRetryMax); c.left; {
			if !backoff.Wait(ctx, pause.Next()) {
				return
			}
			c.left = c.seal(ctx) != nil
		}
	}
}

// containerCgroupsCheck is the doctor's view of the running containers.
func containerCgroupsCheck(ctx context.Context, unsealed func(context.Context) (int, error)) doctor.Check {
	check := doctor.Check{ID: "container_cgroups", Status: doctor.OK, Detail: "the cgroup of every running container belongs to root"}
	n, err := unsealed(ctx)
	switch {
	case n > 0:
		check.Status = doctor.Warning
		check.Detail = fmt.Sprintf("running containers whose cgroup does not belong to root: %d", n)
		check.Fix = "restart halvod.service; if the warning stays, restart the servers of this node"
	case err != nil:
		check.Status = doctor.Warning
		check.Detail = "the cgroups of the running containers cannot be checked: " + err.Error()
		check.Fix = "run halvod doctor as root on the host, not in a container"
	}
	return check
}
