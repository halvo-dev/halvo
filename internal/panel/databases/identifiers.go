package databases

import (
	"crypto/rand"
	"encoding/base32"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/halvo/halvo/internal/shared/secret"
)

func identifier(v string, max int) bool {
	if len(v) < 1 || len(v) > max {
		return false
	}
	for _, c := range v {
		if c != '_' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// ValidateRemote implements D46, including the MySQL-only CIDR capability.
func ValidateRemote(remote string, f Fingerprint) error {
	if remote == "%" {
		return nil
	}
	if len(remote) > 255 {
		return invalid("/remote")
	}
	if a, err := netip.ParseAddr(remote); err == nil && a.Zone() == "" && !a.Is4In6() {
		return nil
	}
	address, mask, ok := strings.Cut(remote, "/")
	a, err := netip.ParseAddr(address)
	if !ok || err != nil || !a.Is4() {
		return invalid("/remote")
	}
	if m, err := netip.ParseAddr(mask); err == nil && m.Is4() {
		bytes := m.As4()
		_, bits := net.IPMask(bytes[:]).Size()
		if bits == 32 {
			return nil
		}
		return invalid("/remote")
	}
	n, err := strconv.Atoi(mask)
	v := versionPattern.FindStringSubmatch(f.Version)
	if err != nil || n < 0 || n > 32 || strconv.Itoa(n) != mask || f.Engine != "mysql" || v == nil {
		return invalid("/remote")
	}
	major, _ := strconv.Atoi(v[1])
	minor, _ := strconv.Atoi(v[2])
	patch, _ := strconv.Atoi(v[3])
	if major == 8 && minor == 0 && patch < 23 {
		return invalid("/remote")
	}
	return nil
}

// canonicalRemote returns the account host spelling the engines compare
// against a client's address: IP literals in RFC 5952 form (D76), so an
// accepted "2001:0DB8:0:0::A" is stored as "2001:db8::a". Validated IPv4
// netmask and CIDR forms are already canonical (netip refuses leading zeros).
func canonicalRemote(remote string) string {
	if a, err := netip.ParseAddr(remote); err == nil {
		return a.String()
	}
	return remote
}

func randomSuffix() string {
	b := make([]byte, 7)
	_, _ = rand.Read(b) // crypto/rand.Read cannot fail on supported Go platforms.
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))[:10]
}

func newPassword() secret.Secret {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	password := make([]byte, 32)
	for n := 0; n < len(password); {
		var batch [32]byte
		_, _ = rand.Read(batch[:]) // crypto/rand.Read cannot fail on supported Go platforms.
		for _, v := range batch {
			if v >= 248 {
				continue
			}
			password[n] = alphabet[int(v)%len(alphabet)]
			n++
			if n == len(password) {
				break
			}
		}
	}
	return secret.FromBytes(password)
}
