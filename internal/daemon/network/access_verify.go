package network

import (
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
)

// verifyAccessListing checks exact match expressions and verdicts, not just
// rule counts: a broadened address, port, protocol or hook must fail closed.
func verifyAccessListing(canonical string, c Config, access []netip.AddrPort) error {
	if len(access) == 0 {
		return nil
	}
	var expected []string
	for _, ap := range access {
		family := "ip"
		if ap.Addr().Is6() {
			family = "ip6"
		}
		expr := []any{nftMatch(map[string]any{"meta": map[string]any{"key": "iifname"}}, c.Bridge), nftMatch(map[string]any{"payload": map[string]any{"protocol": family, "field": "daddr"}}, ap.Addr().String()), nftMatch(map[string]any{"payload": map[string]any{"protocol": "tcp", "field": "dport"}}, ap.Port()), map[string]any{"accept": nil}}
		encoded, _ := json.Marshal(expr)
		expected = append(expected, string(encoded))
	}
	var actual []string
	jump := false
	inputIndex := 0
	for _, line := range strings.Split(canonical, "\n") {
		if chain, ok := strings.CutPrefix(line, "chain "); ok {
			var value map[string]json.RawMessage
			if json.Unmarshal([]byte(chain), &value) != nil {
				return ErrUnavailable
			}
			var name string
			_ = json.Unmarshal(value["name"], &name)
			if name == "database_access" && (value["hook"] != nil || value["policy"] != nil || value["type"] != nil) {
				return ErrUnavailable
			}
		}
		raw, ok := strings.CutPrefix(line, "rule ")
		if !ok {
			continue
		}
		var rule struct {
			Chain string          `json:"chain"`
			Expr  json.RawMessage `json:"expr"`
		}
		if json.Unmarshal([]byte(raw), &rule) != nil {
			return ErrUnavailable
		}
		var expr any
		if json.Unmarshal(rule.Expr, &expr) != nil {
			return ErrUnavailable
		}
		encoded, _ := json.Marshal(expr)
		if rule.Chain == "database_access" {
			actual = append(actual, string(encoded))
		}
		if rule.Chain == "input" {
			want, _ := json.Marshal([]any{nftMatch(map[string]any{"meta": map[string]any{"key": "iifname"}}, c.Bridge), map[string]any{"jump": map[string]any{"target": "database_access"}}})
			if string(encoded) == string(want) && inputIndex == 2 {
				jump = true
			}
			inputIndex++
		}
	}
	if !jump || !slices.Equal(expected, actual) {
		return ErrUnavailable
	}
	return nil
}

func nftMatch(left any, right any) any {
	return map[string]any{"match": map[string]any{"op": "==", "left": left, "right": right}}
}
