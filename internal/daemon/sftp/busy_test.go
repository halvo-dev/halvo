//go:build linux || darwin

package sftp

import (
	"errors"
	"fmt"
	"testing"

	"github.com/pkg/sftp"

	"github.com/halvo/halvo/internal/daemon/fs"
)

func TestFSStatusServerBusy(t *testing.T) {
	for _, err := range []error{fs.ErrBusy, fmt.Errorf("private host detail: %w", fs.ErrBusy)} {
		got := fsStatus(err)
		if got.Error() != "server_busy" || !errors.Is(got, sftp.ErrSSHFxFailure) {
			t.Fatalf("busy status: %v", got)
		}
	}
	// Degraded accounting also matches ErrBusy, but keeps its more specific status.
	got := fsStatus(errors.Join(fs.ErrUsageUnknown, fs.ErrBusy))
	if got.Error() != "disk usage unknown" {
		t.Fatal(got)
	}
}
