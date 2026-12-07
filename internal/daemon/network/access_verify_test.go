package network

import (
	"encoding/json"
	"net/netip"
	"testing"
)

// The fixture uses nft -j's native chain/rule/expression layout; no generated
// expectations or source-text expressions enter the production verifier.
const accessNFTJSON = `{"nftables":[
 {"table":{"family":"inet","name":"halvo","handle":1}},
 {"chain":{"family":"inet","table":"halvo","name":"input","type":"filter","hook":"input","prio":-10,"policy":"accept"}},
 {"chain":{"family":"inet","table":"halvo","name":"database_access"}},
 {"rule":{"chain":"input","expr":[{"match":{"op":"==","left":{"meta":{"key":"iifname"}},"right":"halvo0"}},{"match":{"op":"==","left":{"payload":{"protocol":"icmpv6","field":"type"}},"right":{"set":["nd-neighbor-solicit","nd-neighbor-advert"]}}},{"accept":null}]}},
 {"rule":{"chain":"input","expr":[{"match":{"op":"==","left":{"meta":{"key":"iifname"}},"right":"halvo0"}},{"match":{"op":"==","left":{"ct":{"key":"state"}},"right":"established"}},{"accept":null}]}},
 {"rule":{"chain":"input","expr":[{"match":{"op":"==","left":{"meta":{"key":"iifname"}},"right":"halvo0"}},{"jump":{"target":"database_access"}}]}},
 {"rule":{"chain":"input","expr":[{"match":{"op":"==","left":{"meta":{"key":"iifname"}},"right":"halvo0"}},{"drop":null}]}},
 {"rule":{"chain":"database_access","expr":[{"match":{"op":"==","left":{"meta":{"key":"iifname"}},"right":"halvo0"}},{"match":{"op":"==","left":{"payload":{"protocol":"ip","field":"daddr"}},"right":"10.1.0.1"}},{"match":{"op":"==","left":{"payload":{"protocol":"tcp","field":"dport"}},"right":3306}},{"accept":null}]}}
]}`

func TestAccessVerifierNativeJSONNegatives(t *testing.T) {
	for _, name := range []string{"valid", "late_jump", "hook", "policy", "type", "extra_accept", "udp", "range", "wrong_family", "source_expression"} {
		t.Run(name, func(t *testing.T) {
			var doc map[string][]map[string]any
			if err := json.Unmarshal([]byte(accessNFTJSON), &doc); err != nil {
				t.Fatal(err)
			}
			objects := doc["nftables"]
			rule := objects[7]["rule"].(map[string]any)
			expr := rule["expr"].([]any)
			switch name {
			case "late_jump":
				objects[5], objects[6] = objects[6], objects[5]
			case "hook", "policy", "type":
				objects[2]["chain"].(map[string]any)[name] = "input"
			case "extra_accept":
				doc["nftables"] = append(objects, map[string]any{"rule": map[string]any{"chain": "database_access", "expr": []any{map[string]any{"accept": nil}}}})
			case "udp":
				expr[2].(map[string]any)["match"].(map[string]any)["left"].(map[string]any)["payload"].(map[string]any)["protocol"] = "udp"
			case "range":
				expr[2].(map[string]any)["match"].(map[string]any)["right"] = map[string]any{"range": []int{1, 65535}}
			case "wrong_family":
				expr[1].(map[string]any)["match"].(map[string]any)["left"].(map[string]any)["payload"].(map[string]any)["protocol"] = "ip6"
			case "source_expression":
				rule["expr"] = `iifname "halvo0" ip daddr 10.1.0.1 tcp dport 3306 accept`
			}
			encoded, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			canonical, err := Canonical(encoded)
			if err != nil {
				t.Fatal(err)
			}
			err = verifyAccessListing(canonical, config(), []netip.AddrPort{netip.MustParseAddrPort("10.1.0.1:3306")})
			if (err == nil) != (name == "valid") {
				t.Fatalf("%s: %v", name, err)
			}
		})
	}
}
