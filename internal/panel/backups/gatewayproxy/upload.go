package gatewayproxy

import (
	"context"
	"net/http"
	"time"
)

const (
	// D108: each complete 60-second window must transfer at least 64 KiB/s.
	// The same window bounds a blocked read; a six-hour context caps total work.
	uploadWindow         = time.Minute
	uploadBytesPerSecond = 64 << 10
	uploadMaxDuration    = 6 * time.Hour
	uploadMaxBytes       = 256 << 20
)

func guardUpload(w http.ResponseWriter, r *http.Request, body *countBody, deadline time.Time) (*http.Request, func()) {
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	r = r.WithContext(ctx)
	controller := http.NewResponseController(w)
	body.readDeadline = func() {
		next := time.Now().Add(uploadWindow)
		if next.After(deadline) {
			next = deadline
		}
		_ = controller.SetReadDeadline(next)
	}
	body.readDeadline()
	stop, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		ticker := time.NewTicker(uploadWindow)
		defer ticker.Stop()
		var previous int64
		checkedAt := time.Now()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
			case <-ticker.C:
				n := body.progress.Load()
				now := time.Now()
				// Include scheduling delays rather than counting a delayed tick
				// as only 60 seconds of elapsed transfer time.
				minimum := int64(now.Sub(checkedAt)/time.Millisecond) * uploadBytesPerSecond / 1000
				if n-previous >= minimum {
					previous = n
					checkedAt = now
					body.readDeadline()
					continue
				}
			}
			// Deadline first: net/http Body.Close may otherwise wait for the
			// blocked Read it needs to interrupt. Cancellation also stops the
			// upstream RoundTrip; Close covers body readers without deadlines.
			_ = controller.SetReadDeadline(time.Now())
			cancel()
			_ = body.Close()
			return
		}
	}()
	return r, func() {
		close(stop)
		<-ended
		cancel()
		_ = controller.SetReadDeadline(time.Time{})
	}
}
