package auth_test

import (
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/idptest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TASK-0228 (PANEL-07): every external login flow builds its own policy
// clients (the per-request SSRF snapshot) and closes their idle
// connections when the flow ends. Closed response bodies alone leave
// keep-alive connections open until the 90 s idle timeout.
func TestIdPFlowsCloseIdleConnections(t *testing.T) {
	for _, kind := range []string{auth.KindOIDC, auth.KindDiscord, auth.KindSteam} {
		t.Run(kind, func(t *testing.T) {
			w := newIdpWorld(t)
			var idp string
			switch kind {
			case auth.KindSteam:
				idp = w.provider(kind, nil)
				w.linkVia(w.p.CreateUser("steamer", false), idp)
			default:
				idp = w.provider(kind, func(in *auth.ProviderInput) { in.CreateUsers = auth.Some(true) })
				w.idp.SetUser(idptest.User{Subject: "80351110224678912", Email: kind + "@example.com", EmailVerified: true, Name: "Gamer", Username: "gamer"})
			}
			// linkVia ran a flow of its own; start from a clean slate.
			paneltest.Eventually(t, 5*time.Second, "connections of the setup closed", func() bool { return w.idp.OpenConns() == 0 })
			// The start (OIDC discovery) alone, then a whole flow.
			loc := w.start(idp)
			paneltest.Eventually(t, 5*time.Second, "connections of the flow start closed", func() bool { return w.idp.OpenConns() == 0 })
			if _, err := w.callback(idp, w.approve(loc), secret.Secret{}); err != nil {
				t.Fatalf("%s login: %v", kind, err)
			}
			if w.idp.TotalHits() == 0 {
				t.Fatal("the flow never reached the provider")
			}
			paneltest.Eventually(t, 5*time.Second, "connections of the callback closed", func() bool { return w.idp.OpenConns() == 0 })
		})
	}
}
