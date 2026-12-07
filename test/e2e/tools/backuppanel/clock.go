package main

import (
	"errors"
	"strconv"
	"sync/atomic"
	"time"
)

// serversClock is the servers service's clock in the fixture panel: the
// wall clock plus an offset the harness sets through the control socket
// (SPEC-0011 D24, TASK-0110). It lets the transfer suite reach CommitGiveUp
// (24 h) without waiting: the offset moves only the servers service
// (transfers, command delivery and expiry, node online checks there),
// never sessions, tokens of other services, River or NodeLink. Every other
// suite leaves it at zero, which is clock.System.
type serversClock struct{ offset atomic.Int64 }

func (c *serversClock) Now() time.Time {
	return time.Now().Add(time.Duration(c.offset.Load()))
}

// maxServersClockOffset bounds the offset to what the suite needs.
const maxServersClockOffset = 30 * 24 * time.Hour

// parseServersClockOffset reads a whole number of seconds, 0 to 30 days.
func parseServersClockOffset(s string) (time.Duration, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || time.Duration(n)*time.Second > maxServersClockOffset {
		return 0, errors.New("servers clock offset must be 0 to 2592000 seconds")
	}
	return time.Duration(n) * time.Second, nil
}
