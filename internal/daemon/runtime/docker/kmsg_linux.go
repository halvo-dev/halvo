//go:build linux

package docker

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// kmsgRecordsMax, kmsgBytesMax and kmsgTimeMax bound one scan (S-07).
const (
	kmsgRecordsMax = 200_000
	kmsgBytesMax   = 64 << 20
	kmsgTimeMax    = 2 * time.Second
)

var kmsgWarn sync.Once

// kernelOOM looks for an OOM kill of container id since started in the
// kernel log (/dev/kmsg, its own non-blocking reader from the oldest record
// still buffered). The kernel's clock is read through a probe record this
// lookup writes. An unreadable or unwritable log is logged once and is
// oomUnknown, as is a record the ring buffer has already dropped.
func kernelOOM(id string, started time.Time) oomVerdict {
	fd, err := unix.Open("/dev/kmsg", unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		kmsgUnusable(err)
		return oomUnknown
	}
	defer func() { _ = unix.Close(fd) }()
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	probe := hex.EncodeToString(nonce[:])
	before := time.Now()
	if _, err := unix.Write(fd, []byte("<6>"+probeMessage+probe+"\n")); err != nil {
		kmsgUnusable(err)
		return oomUnknown
	}
	after := time.Now()
	wrote := before.Add(after.Sub(before) / 2)
	deadline := after.Add(kmsgTimeMax)
	// CONSOLE_EXT_LOG_MAX is 8 KiB; a smaller buffer would make read fail
	// with EINVAL without advancing.
	buf := make([]byte, 2*kmsgRecordMax)
	records, total := 0, 0
	next := func() ([]byte, bool) {
		for records < kmsgRecordsMax && total < kmsgBytesMax && time.Now().Before(deadline) {
			n, err := unix.Read(fd, buf)
			switch {
			case errors.Is(err, unix.EPIPE):
				// Records were overwritten while reading; go on with the
				// oldest one still buffered.
				continue
			case err != nil || n <= 0:
				return nil, false
			}
			records++
			total += n
			return buf[:n], true
		}
		return nil, false
	}
	return matchOOM(next, id, probe, started, wrote)
}

func kmsgUnusable(err error) {
	kmsgWarn.Do(func() {
		slog.Warn("kernel log unusable; OOM exit reasons rely on Docker's OOMKilled only", "error", err)
	})
}
