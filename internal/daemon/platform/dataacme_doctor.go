package platform

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"path/filepath"
	"time"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// acmeListenFix is what an operator does about an HTTP-01 address that is
// taken (SPEC-0017 D12), in the log and in the doctor's fix line.
const acmeListenFix = "stop the program on that port, or let your web server forward /.well-known/acme-challenge/ to a loopback address and set it with --tls-acme-http-listen (HALVOD_TLS_ACME_HTTP_LISTEN); then restart halvod.service"

// acmeHTTPCheck is the doctor's view of a data path validated by HTTP-01
// (SPEC-0017 D12): it reads why the last order of the running halvod failed
// and how long the current certificate lasts. ok is false on a node that
// does not use HTTP-01.
func acmeHTTPCheck(c config.Config, now time.Time) (check doctor.Check, ok bool) {
	if c.TLSACMEDomain == "" || c.TLSACMEChallenge != config.ChallengeHTTP01 {
		return doctor.Check{}, false
	}
	check = doctor.Check{ID: "acme_http01", Status: doctor.OK, Detail: "HTTP-01 for " + c.TLSACMEDomain + " on " + c.TLSACMEHTTPListen + ", open only during an order"}
	var st acmeRetryState
	data, err := readLimited(acmeRetryPath(c.TLSACMEDir, c.TLSACMEDomain))
	if err != nil || len(data) > maxRetryFile || json.Unmarshal([]byte(data), &st) != nil || st.Problem == "" {
		return check, true
	}
	switch st.Problem {
	case acmeListenBusy:
		check.Detail, check.Fix = "the last order for "+c.TLSACMEDomain+" was not started: "+c.TLSACMEHTTPListen+" is in use by another program", acmeListenFix
	case acmeListenError:
		check.Detail, check.Fix = "the last order for "+c.TLSACMEDomain+" was not started: "+c.TLSACMEHTTPListen+" cannot be opened (see journalctl -u halvod.service)", "set --tls-acme-http-listen to an address of this node, then restart halvod.service"
	default:
		check.Detail = "the last order for " + c.TLSACMEDomain + " failed (see journalctl -u halvod.service)"
		check.Fix = "make http://" + c.TLSACMEDomain + "/ reach " + c.TLSACMEHTTPListen + " of this node from the Internet on port 80 (DNS, firewall, web server in front)"
		if st.NotBefore.After(now) {
			check.Fix += "; the next order is at " + st.NotBefore.UTC().Format(time.RFC3339)
		}
	}
	if until, valid := cachedCertificate(c.TLSACMEDir, c.TLSACMEDomain, now); valid {
		check.Status = doctor.Warning
		check.Detail += "; the current certificate stays in use until " + until.UTC().Format(time.RFC3339)
	} else {
		check.Status = doctor.Failed
		check.Detail += "; the node has no valid certificate, so browsers cannot connect to it"
	}
	return check, true
}

// cachedCertificate is the end of the cached certificate's validity.
func cachedCertificate(dir, domain string, now time.Time) (time.Time, bool) {
	data, err := readLimited(filepath.Join(dir, domain+".crt"))
	if err != nil {
		return time.Time{}, false
	}
	block, _ := pem.Decode([]byte(data))
	if block == nil {
		return time.Time{}, false
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil || leaf.VerifyHostname(domain) != nil || !now.Before(leaf.NotAfter) {
		return time.Time{}, false
	}
	return leaf.NotAfter, true
}
