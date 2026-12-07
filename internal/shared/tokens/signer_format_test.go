package tokens

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestSignersNeverFormatTheirKey is part of the B1 regression (security
// review of TASK-0012): a signer printed for diagnostics must not reveal the
// private key in any byte rendering.
func TestSignersNeverFormatTheirKey(t *testing.T) {
	f := newFixture(t)
	ds, err := NewDataPathSigner(f.kid, f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	ns, err := NewNodeAssertionSigner(f.nodeID, f.nodeKey)
	if err != nil {
		t.Fatal(err)
	}
	type holder struct {
		data *DataPathSigner
		node NodeAssertionSigner
	}
	values := []any{ds, *ds, ns, *ns, holder{ds, *ns}, &holder{ds, *ns}}
	for _, key := range [][]byte{f.panelKey.RevealBytes(), f.nodeKey.RevealBytes()} {
		seed := key[:32]
		forms := []string{
			strings.Trim(fmt.Sprintf("%d", seed), "[]"),
			fmt.Sprintf("%x", seed),
			fmt.Sprintf("%X", seed),
			strings.Trim(fmt.Sprintf("%#v", seed)[len("[]byte{"):], "}"),
			string(seed),
		}
		for _, v := range values {
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%X", "%d", "%q"} {
				outs := []string{fmt.Sprintf(verb, v), fmt.Errorf(verb+": %w", v, errors.New("x")).Error()}
				for _, out := range outs {
					for _, form := range forms {
						if strings.Contains(out, form) {
							t.Fatalf("%T with %s leaks the key: %s", v, verb, out)
						}
					}
				}
			}
		}
	}
}
