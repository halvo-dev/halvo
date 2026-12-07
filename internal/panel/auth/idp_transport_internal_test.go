package auth

import (
	"net/http"
	"testing"
)

type closeCounter struct {
	http.RoundTripper
	closed int
}

func (c *closeCounter) CloseIdleConnections() { c.closed++ }

// TASK-0228 (PANEL-07): the JSON depth wrapper forwards
// CloseIdleConnections to the guarded transport, and idpClients.Close
// reaches both clients' transports.
func TestDepthTransportForwardsCloseIdle(t *testing.T) {
	main, jwks := &closeCounter{}, &closeCounter{}
	c := idpClients{main: jsonBounded(&http.Client{Transport: main}), jwks: jsonBounded(&http.Client{Transport: jwks})}
	c.Close()
	if main.closed != 1 || jwks.closed != 1 {
		t.Fatalf("closed main %d, jwks %d times, want once each", main.closed, jwks.closed)
	}
	// A transport without the method is left alone.
	jsonBounded(&http.Client{Transport: http.RoundTripper(nil)}).CloseIdleConnections()
	idpClients{}.Close()
}
