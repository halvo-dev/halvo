package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The handover file of a remote run (TASK-0250): the root admin's login for
// the operator who takes the host over. It exists only on the host, 0600
// root; its contents reach the host inside the script on ssh's encrypted
// stdin and are never printed, logged or reported.

const handoverEOF = "HALVO_HANDOVER_EOF"

// handoverText is the file's contents.
func (f *flow) handoverText() (string, error) {
	if f.password == "" || f.totpSecret == "" {
		return "", errors.New("handover: the admin login is not complete (no password or TOTP secret)")
	}
	uri := f.otpauthURI
	if uri == "" {
		uri = otpauthURI("Halvo", f.user, f.totpSecret)
	}
	var b strings.Builder
	b.WriteString("Halvo panel handover (test-signed pre-RC build, test/install/fresh-vm.sh remote)\n\n")
	fmt.Fprintf(&b, "Panel:       %s/\n", strings.TrimSuffix(f.panelURL, "/"))
	if f.fingerprint != "" {
		fmt.Fprintf(&b, "Certificate: self-signed; SHA-256 fingerprint %s\n", f.fingerprint)
	}
	fmt.Fprintf(&b, "Username:    %s\n", f.user)
	fmt.Fprintf(&b, "Email:       %s\n", f.mail)
	// The file is the one destination of these values: written verbatim,
	// never through a formatter that could also reach a log (S-13).
	b.WriteString("Password:    " + f.password + "\n\n")
	b.WriteString("TOTP secret: " + f.totpSecret + " (SHA-1, 6 digits, 30 s)\n")
	fmt.Fprintf(&b, "TOTP URI:    %s\n", uri)
	if len(f.recovery) > 0 {
		b.WriteString("\nRecovery codes (each works once):\n")
		for _, c := range f.recovery {
			fmt.Fprintf(&b, "  %s\n", c)
		}
	}
	b.WriteString("\nAdd the TOTP secret or URI to an authenticator app, store the password and\n")
	b.WriteString("the recovery codes in a password manager, then delete this file.\n")
	text := b.String()
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) == handoverEOF {
			return "", errors.New("handover: the contents contain the here-document delimiter")
		}
	}
	return text, nil
}

// otpauthURI is the Key URI Format of Google Authenticator for the panel's
// TOTP (SHA-1, 6 digits, 30 s); used only when the panel returned none.
func otpauthURI(issuer, account, secret string) string {
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", "6")
	q.Set("period", "30")
	return "otpauth://totp/" + url.PathEscape(issuer+":"+account) + "?" + q.Encode()
}

// handoverScript writes text to path atomically as a 0600 root file and
// prints only its mode, owner and size.
func handoverScript(path, text string) string {
	return "set -eu\numask 077\nf=" + shellQuote(path) + "\n" +
		"install -d -m 0700 \"$(dirname \"$f\")\"\n" +
		"tmp=$(mktemp \"$f.XXXXXX\")\n" +
		"cat > \"$tmp\" <<'" + handoverEOF + "'\n" + text + handoverEOF + "\n" +
		"chown root:root \"$tmp\"\nchmod 0600 \"$tmp\"\nmv -f \"$tmp\" \"$f\"\n" +
		"stat -c '%a %U %G' \"$f\"\n"
}

func (f *flow) writeHandover(ctx context.Context) error {
	text, err := f.handoverText()
	if err != nil {
		return err
	}
	if path, local := strings.CutPrefix(f.handover, "local:"); local {
		if !filepath.IsAbs(path) {
			return errors.New("local handover requires an absolute path")
		}
		// Create beside the destination, never follow an existing symlink,
		// and keep restrictive permissions before writing any credentials.
		file, err := os.CreateTemp(filepath.Dir(path), ".halvo-handover-*")
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(file.Name()) }()
		if _, err := file.WriteString(text); err != nil {
			_ = file.Close()
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
		if err := os.Rename(file.Name(), path); err != nil {
			return err
		}
		f.report.notef("root admin's login written locally to %s (0600; never sent to the host)", path)
		return nil
	}
	out, err := f.vm.must(ctx, "handover file", handoverScript(f.handover, text), time.Minute)
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(out); got != "600 root root" {
		return fmt.Errorf("handover file %s: mode/owner %q, want 600 root root", f.handover, got)
	}
	f.report.notef("root admin's login written to %s on the host (0600 root; never printed)", f.handover)
	return nil
}
