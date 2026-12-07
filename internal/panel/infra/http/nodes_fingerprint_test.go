package http_test

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// fakeCert stands in for the tlsacme manager: it serves the self-signed
// certificate (fp) for every host, or an ACME one (fp "").
type fakeCert struct {
	mu    sync.Mutex
	fp    string
	hosts []string
}

func (c *fakeCert) SelfSignedFingerprintFor(host string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hosts = append(c.hosts, host)
	return c.fp
}

type pinnedEnrollment struct {
	Token            string  `json:"token"`
	Command          string  `json:"command"`
	PanelFingerprint *string `json:"panel_fingerprint"`
}

// TASK-0186 AC-01 (audit J-02): while the panel serves its self-signed
// certificate for the public URL's host, both enrollment responses carry
// its fingerprint and the halvod command pins it; with an ACME certificate
// neither does.
func TestEnrollmentPinsTheSelfSignedPanelCertificate(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	const fp = "AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89"
	cert := &fakeCert{fp: fp}
	p.App.Infra.SetPanelCertificate(cert)

	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: admin,
		Body: map[string]string{"name": "node-1", "public_url": "http://127.0.0.1:8443/"}})
	if res.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	var created struct {
		Node struct {
			ID string `json:"id"`
		} `json:"node"`
		Enrollment pinnedEnrollment `json:"enrollment"`
	}
	res.JSON(t, &created)
	e := created.Enrollment
	if e.PanelFingerprint == nil || *e.PanelFingerprint != fp {
		t.Fatalf("panel_fingerprint %v", e.PanelFingerprint)
	}
	if want := "halvod enroll --panel " + p.URL + " --fingerprint " + fp + " --token " + e.Token; e.Command != want {
		t.Fatalf("command %q, want %q", e.Command, want)
	}
	u, err := url.Parse(p.URL)
	if err != nil {
		t.Fatal(err)
	}
	cert.mu.Lock()
	if len(cert.hosts) == 0 || cert.hosts[0] != u.Hostname() {
		t.Fatalf("asked for %v, want the public URL's host %q", cert.hosts, u.Hostname())
	}
	cert.fp = ""
	cert.mu.Unlock()

	re := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + created.Node.ID + "/enrollment-token", Cookie: admin})
	if re.Status != http.StatusCreated {
		t.Fatalf("re-enroll token: %d %s", re.Status, re.Body)
	}
	if strings.Contains(string(re.Body), "panel_fingerprint") || strings.Contains(string(re.Body), "--fingerprint") {
		t.Fatalf("an ACME-served panel URL must not be pinned: %s", re.Body)
	}
	var again pinnedEnrollment
	re.JSON(t, &again)
	if want := "halvod enroll --panel " + p.URL + " --token " + again.Token; again.Command != want {
		t.Fatalf("command %q, want %q", again.Command, want)
	}
}
