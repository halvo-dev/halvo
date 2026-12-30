//go:build linux && !halvo_e2e

package replay_test

import (
	"crypto/sha256"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

// serveFiles starts the File API as a node has it: with TLS, on an address
// other than the loopback one, which the panel refuses.
func serveFiles(t testing.TB, h http.Handler) (address string, pin []byte) {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addresses {
		prefix, err := netip.ParsePrefix(a.String())
		if err != nil || !prefix.Addr().Is4() || !prefix.Addr().IsGlobalUnicast() {
			continue
		}
		listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(prefix.Addr().String(), "0"))
		if err != nil {
			t.Fatal(err)
		}
		s := httptest.NewUnstartedServer(h)
		_ = s.Listener.Close()
		s.Listener = listener
		s.StartTLS()
		t.Cleanup(s.Close)
		sum := sha256.Sum256(s.Certificate().RawSubjectPublicKeyInfo)
		return s.URL, sum[:]
	}
	t.Fatal("the replay needs an address besides the loopback one")
	return "", nil
}
