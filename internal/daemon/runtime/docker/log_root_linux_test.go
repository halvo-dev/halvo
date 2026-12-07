//go:build linux && halvo_root

package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"golang.org/x/sys/unix"
)

// SPEC-0001 log rotation and the disk admission reserve, against the real
// Docker storage. The local log driver's files belong to root, so the test
// is in the halvo_root suite.
// AC: SPEC-0001 AC-28
func TestLinuxDockerLogRotationAndAdmissionReserve(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	r := testDocker(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	probe := func(context.Context) (uint64, error) {
		var stat unix.Statfs_t
		if err := unix.Statfs(r.RootDir, &stat); err != nil {
			return 0, err
		}
		if stat.Bsize <= 0 || stat.Bsize > 1<<20 {
			return 0, errors.New("invalid filesystem block size")
		}
		return stat.Bavail * uint64(stat.Bsize), nil
	}
	initial, err := probe(ctx)
	if err != nil {
		t.Fatal("Docker storage filesystem must be accessible for the reserve test:", err)
	}
	admission := runtime.NewAdmission(probe, 1<<30, 30<<20)
	if initial < (1<<30)+3*(110<<20) {
		t.Fatal("insufficient Docker disk space for three-container reserve test")
	}
	var wg sync.WaitGroup
	failures := make(chan error, 3)
	for i := 0; i < 3; i++ {
		spec := dockerSpec()
		if _, err = admission.Acquire(ctx, spec.GetServerId()); err != nil {
			t.Fatal(err)
		}
		c, a := managed(t, r, spec)
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			_, _ = io.Copy(io.Discard, &spaceCheckedReader{ReadCloser: a, probe: probe})
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = a.Close(); <-drained }()
			if e := a.Input(ctx, "flood 200"); e != nil {
				failures <- e
				return
			}
			if e := a.Input(ctx, "stop"); e != nil {
				failures <- e
				return
			}
			if _, e := r.Wait(ctx, c.ID); e != nil {
				failures <- e
				return
			}
			size, e := localLogBytes(r.RootDir, c.ID)
			if e != nil {
				failures <- e
				return
			}
			if size < 10<<20 {
				failures <- fmt.Errorf("flood did not exercise log rotation: %d bytes", size)
				return
			}
			if size > 40<<20 {
				failures <- fmt.Errorf("logs exceed 30 MiB plus one segment: %d", size)
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err = range failures {
		t.Error(err)
	}
	free, err := probe(ctx)
	if err != nil || free < 1<<30 {
		t.Fatal("disk reserve violated", free, err)
	}
}

type spaceCheckedReader struct {
	io.ReadCloser
	probe func(context.Context) (uint64, error)
	bytes int
}

func (r *spaceCheckedReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.bytes += n
	if r.bytes >= 4<<20 {
		r.bytes = 0
		free, probeErr := r.probe(context.Background())
		if probeErr != nil {
			return n, probeErr
		}
		if free < 1<<30 {
			return n, errors.New("reserve breached during flood")
		}
	}
	return n, err
}
