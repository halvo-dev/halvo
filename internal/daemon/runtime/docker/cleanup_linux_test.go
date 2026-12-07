//go:build linux

package docker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// removeContainer force-removes a test container and waits until Docker no
// longer knows it. A failure is reported, never discarded: a labeled
// container left on the shared Docker host is an orphan (SPEC-0014 D2) to
// every later test that starts a server manager (TASK-0236).
func removeContainer(t testing.TB, c *client.Client, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var last error
	for range 5 {
		if last = removeOnce(ctx, c, id); last == nil {
			return
		}
		if ctx.Err() != nil {
			break
		}
	}
	t.Errorf("test cleanup left container %s: %v", id, last)
}

// removeOnce issues one forced removal and returns nil only once the
// container is gone. The removal waiter is registered before the remove call,
// so a removal that Docker finishes asynchronously is still observed.
func removeOnce(ctx context.Context, c *client.Client, id string) error {
	attempt, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	wait := c.ContainerWait(attempt, id, client.ContainerWaitOptions{Condition: container.WaitConditionRemoved})
	_, removeErr := c.ContainerRemove(attempt, id, client.ContainerRemoveOptions{Force: true})
	if isNotFound(removeErr) {
		removeErr = nil
	}
	// After a failed remove Docker may still be removing it (a concurrent
	// forced removal answers with a conflict); the waiter tells either way.
	var waitErr error
	select {
	case <-wait.Result:
	case waitErr = <-wait.Error:
	case <-attempt.Done():
		waitErr = attempt.Err()
	}
	if _, err := c.ContainerInspect(ctx, id, client.ContainerInspectOptions{}); !isNotFound(err) {
		return errors.Join(removeErr, waitErr, err, errors.New("container still present"))
	}
	return nil
}
