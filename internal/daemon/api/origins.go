package api

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
)

// OriginSet is the browser allowlist from authenticated NodeSettings (D58).
// The enrollment identity is always retained, and updates replace an immutable
// snapshot atomically. It authorizes no control-plane identity change.
type OriginSet struct {
	enrolled string
	current  atomic.Pointer[map[string]bool]
}

// NewOriginSet loads the durable snapshot before either data API listens.
func NewOriginSet(enrolled string, origins []string) (*OriginSet, error) {
	base, err := browserOrigin(enrolled)
	if err != nil {
		return nil, err
	}
	o := &OriginSet{enrolled: base}
	if err := o.Replace(origins); err != nil {
		return nil, err
	}
	return o, nil
}

// ValidPanelOrigins enforces the wire bounds and exact browser serialization.
func ValidPanelOrigins(origins []string) bool {
	if len(origins) > 16 {
		return false
	}
	seen := map[string]bool{}
	for _, origin := range origins {
		normalized, err := browserOrigin(origin)
		if err != nil || normalized != origin || seen[origin] {
			return false
		}
		seen[origin] = true
	}
	return true
}

// Replace is called only after the authenticated snapshot is persisted.
func (o *OriginSet) Replace(origins []string) error {
	if !ValidPanelOrigins(origins) {
		return errors.New("api: invalid panel origins")
	}
	next := map[string]bool{o.enrolled: true}
	for _, origin := range origins {
		next[origin] = true
	}
	o.current.Store(&next)
	return nil
}

// Allows compares the exact serialized request Origin, without URL rewriting.
func (o *OriginSet) Allows(origin string) bool {
	if o == nil {
		return false
	}
	p := o.current.Load()
	return p != nil && (*p)[origin]
}

func allowedOrigin(set *OriginSet, legacy, origin string) bool {
	if set != nil {
		return set.Allows(origin)
	}
	return origin == legacy
}

func browserOrigin(raw string) (string, error) {
	invalid := errors.New("api: invalid browser origin")
	if raw == "" || len(raw) > 255 || strings.ContainsAny(raw, "?#\\") {
		return "", invalid
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return "", invalid
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", invalid
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.HasSuffix(host, ".") {
		return "", invalid
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Is4In6() || ip.Zone() != "" {
			return "", invalid
		}
		host = ip.String()
	} else {
		labels := strings.Split(host, ".")
		last := labels[len(labels)-1]
		numeric := true
		for _, r := range last {
			if r < '0' || r > '9' {
				numeric = false
			}
		}
		if numeric || strings.HasPrefix(last, "0x") {
			return "", invalid
		}
		for _, label := range labels {
			if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return "", invalid
			}
			for _, r := range label {
				if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
					return "", invalid
				}
			}
		}
	}
	port := u.Port()
	if strings.HasSuffix(u.Host, ":") {
		return "", invalid
	}
	if port != "" {
		n, e := strconv.Atoi(port)
		if e != nil || n < 1 || n > 65535 {
			return "", invalid
		}
		port = strconv.Itoa(n)
		if scheme == "https" && port == "443" || scheme == "http" && port == "80" {
			port = ""
		}
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host, nil
}
