//go:build linux && halvo_root

package docker

import (
	"context"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

// removeLabeled removes every container that carries the label filter (a key
// or key=value) through removeContainer; a failed listing is reported too.
func removeLabeled(t testing.TB, c *client.Client, label string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	list, err := c.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", label)})
	if err != nil {
		t.Errorf("test cleanup: list containers labeled %s: %v", label, err)
		return
	}
	for _, item := range list.Items {
		removeContainer(t, c, item.ID)
	}
}
