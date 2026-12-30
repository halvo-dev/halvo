package connlimit

import "golang.org/x/sys/unix"

// sendQueue is how many bytes of a TCP socket the other side has not confirmed.
func sendQueue(fd int) int {
	n, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_NWRITE)
	if err != nil {
		return 0
	}
	return n
}
