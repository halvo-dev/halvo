package link

import (
	"crypto/x509"
	"os"
	"os/exec"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Keep the review's real-RPC regression in a fresh process: crypto/x509
// caches roots, and SetFallbackRoots may only be called once per process.
func TestReviewPinnedLinkRejectsSystemTrustedReplacement(t *testing.T) {
	const child = "HALVO_TEST_SYSTEM_TRUSTED_REPLACEMENT"
	if os.Getenv(child) != "1" {
		// Use the fixed Go tool command rather than a runtime-supplied
		// executable path; this also keeps G204 enabled for subprocesses.
		cmd := exec.CommandContext(t.Context(), "go", "test", "-p", "2", "-count=1", "-run=^TestReviewPinnedLinkRejectsSystemTrustedReplacement$", ".")
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fresh-process pin regression: %v\n%s", err, out)
		}
		return
	}
	s := tlsLinkPanel(t)
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	t.Setenv("GODEBUG", "x509usefallbackroots=1")
	x509.SetFallbackRoots(roots)
	state, key := pinnedState(t, s.URL, otherCertificate(t))
	state.PanelFingerprint = enroll.FormatFingerprint(enroll.CertificateFingerprint(state.PanelCertificate))
	unpinnedState := state
	unpinnedState.PanelCertificate = nil
	unpinnedState.PanelFingerprint = ""
	unpinned, err := New(unpinnedState, key, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unpinned.Close()
	if _, err := unpinned.GetSpec(t.Context(), ids.New(ids.Server)); connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Fatalf("replacement fixture must be system-trusted without a pin: %v", err)
	}
	c, err := New(state, key, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.GetSpec(t.Context(), ids.New(ids.Server))
	if connect.CodeOf(err) == connect.CodeUnimplemented {
		t.Fatal("PIN BYPASS: a different certificate trusted by the system roots reached the RPC handler")
	}
	if enroll.PresentedCertificate(err) == nil || !Transient(err) {
		t.Fatalf("expected a retryable certificate refusal: %v", err)
	}
	for _, want := range []string{state.PanelFingerprint, enroll.FormatFingerprint(enroll.CertificateFingerprint(s.Certificate())), "halvod enroll --force --panel " + s.URL + " --fingerprint", "--token-file <file>"} {
		if !strings.Contains(c.pinChanged(err), want) {
			t.Fatalf("pin change message lacks %q: %s", want, c.pinChanged(err))
		}
	}
}
