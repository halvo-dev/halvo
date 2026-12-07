package config

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
)

// CanonicalOrigin serializes an HTTP(S) authority as browsers do. Numeric
// aliases, mapped addresses and trailing dots are refused instead of being
// mistaken for DNS names (SPEC-0012 D58). Callers impose their scheme policy.
func CanonicalOrigin(raw string) (*url.URL, error) {
	invalid := errors.New("config: public URL must be an unambiguous HTTP(S) origin")
	if len(raw) > 2048 || strings.ContainsAny(raw, "?#\\") || strings.ContainsFunc(raw, unicode.IsControl) {
		return nil, invalid
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" || (u.Path != "" && u.Path != "/") || strings.HasSuffix(u.Host, ":") {
		return nil, invalid
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, invalid
	}
	host := u.Hostname()
	if strings.HasSuffix(host, ".") {
		return nil, invalid
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" || ip.Is4In6() {
			return nil, invalid
		}
		host = ip.String()
	} else {
		host, err = idna.Lookup.ToASCII(host)
		if err != nil {
			return nil, invalid
		}
		host = strings.ToLower(host)
		// WHATWG's IPv4 parser treats a numeric final label as an IP,
		// including integer, octal, hexadecimal and shortened spellings.
		last := host[strings.LastIndex(host, ".")+1:]
		numeric := last != ""
		for _, c := range last {
			numeric = numeric && c >= '0' && c <= '9'
		}
		if numeric || strings.HasPrefix(last, "0x") || strings.HasSuffix(host, ".") || len(host) > 253 {
			return nil, invalid
		}
		for _, label := range strings.Split(host, ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return nil, invalid
			}
			for _, c := range label {
				if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
					return nil, invalid
				}
			}
		}
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, invalid
		}
		port = strconv.Itoa(n)
		if u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
			port = ""
		}
	}
	u.Host = host
	if port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	}
	u.Path, u.RawPath = "", ""
	if len(u.String()) > 255 {
		return nil, invalid
	}
	return u, nil
}
