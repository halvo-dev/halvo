package identity_test

import (
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Task: TASK-0527 AC-06 (D15)
func TestUUID(t *testing.T) {
	// The UUIDv7 example of RFC 9562, appendix A.6.
	const id, uuid = "srv_01fwhe4ydgfk1shh6w1g60eecf", "017f22e2-79b0-7cc3-98c4-dc0c0c07398f"
	if got, err := identity.UUID(id); err != nil || got != uuid {
		t.Errorf("UUID of %s: %s (%v), want %s", id, got, err, uuid)
	}
	for _, text := range []string{uuid, strings.ToUpper(uuid)} {
		if got, ok := identity.Native(ids.Server, text); !ok || got != id {
			t.Errorf("native ID of %s: %s", text, got)
		}
	}
	for _, p := range ids.Prefixes() {
		for range 50 {
			native := ids.New(p)
			text, err := identity.UUID(native)
			back, ok := identity.Native(p, text)
			if err != nil || !ok || back != native {
				t.Fatalf("%s became %s and %s (%v)", native, text, back, err)
			}
		}
	}
	for _, text := range []string{"", "-", uuid[1:], uuid + "0", strings.ReplaceAll(uuid, "-", ""), " " + uuid, "g" + uuid[1:], "{" + uuid + "}",
		"017f22e279b0-7cc3-98c4-dc0c-0c07398f", "00000000-0000-0000-0000-000000000000", "017f22e2-79b0-4cc3-98c4-dc0c0c07398f", id} {
		if got, ok := identity.Native(ids.Server, text); ok {
			t.Errorf("%q is %s", text, got)
		}
	}
	for _, native := range []string{"", "srv_", "srv", "xxx_01fwhe4ydgfk1shh6w1g60eecf", id + "0"} {
		if got, err := identity.UUID(native); err == nil {
			t.Errorf("%q has the UUID %s", native, got)
		}
	}
}
