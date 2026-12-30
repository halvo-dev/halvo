//go:build !linux && !darwin

package connlimit

// sendQueue is not known here: a slow client can lose the end of an answer with
// HTTP/2 when its address needs the place.
func sendQueue(int) int { return 0 }
