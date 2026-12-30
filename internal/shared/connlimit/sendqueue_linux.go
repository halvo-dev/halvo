package connlimit

import "golang.org/x/sys/unix"

// sendQueue is how many bytes of a TCP socket the other side has not confirmed.
func sendQueue(fd int) int {
	n, err := unix.IoctlGetInt(fd, unix.SIOCOUTQ)
	if err != nil {
		return 0
	}
	return n
}
