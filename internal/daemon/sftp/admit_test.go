//go:build linux || darwin

package sftp

import (
	"testing"
	"testing/synctest"
)

// TASK-0022 review S1: a revocation whose Close lands between Check and the
// slot insertion (paused hook) must not leave the session in s.sessions or
// its node, IP and (user, server) slots taken; Unregister runs once.
func TestRevocationDuringAdmitReleasesSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.srv.afterCheck = func(ss *session) {
			// A revocation (raise-then-scan) closes the session right after
			// Check, before admit takes the slots.
			h.authz.revoke(ss.info.UserID, ss.info.AuthVersion+1)
			<-ss.done
		}
		for i := 0; i < 5; i++ {
			h.panel.av = uint64(i + 1)
			if c, err := h.connect("192.0.2.70", clientConfig(h.username(), testPassword)); err == nil {
				_ = c.Close()
			}
			synctest.Wait()
		}
		h.srv.mu.Lock()
		sessions, ip, us := len(h.srv.sessions), len(h.srv.slotsIP), len(h.srv.slotsUS)
		h.srv.mu.Unlock()
		if sessions != 0 || ip != 0 || us != 0 || h.roots.held() != 0 || h.authz.count() != 0 {
			t.Fatalf("leaked: %d sessions, %d IP slots, %d (user, server) slots, %d roots, %d registrations", sessions, ip, us, h.roots.held(), h.authz.count())
		}
		// The user's slots are free: a fresh login is admitted.
		h.srv.afterCheck = nil
		h.panel.av = 10
		c, err := h.connect("192.0.2.70", clientConfig(h.username(), testPassword))
		must(t, err)
		_ = c.Close()
	})
}
