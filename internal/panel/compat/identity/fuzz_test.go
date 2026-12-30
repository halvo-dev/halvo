package identity_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/shared/ids"
)

// FuzzReferences: whatever text stands for an entity in a path, it is read as
// one number, one native ID or none, and what is read writes the same text
// again. A native ID that comes out is a valid one of its kind.
//
// Task: TASK-0527 AC-06, AC-07 (D13, D15, D36, S-07)
func FuzzReferences(f *testing.F) {
	id := ids.New(ids.Server)
	uuid, err := identity.UUID(id)
	if err != nil {
		f.Fatal(err)
	}
	for _, text := range []string{uuid, strings.ToUpper(uuid), strings.ReplaceAll(uuid, "-", ""), uuid[:8], id, "7", "007", "-1", "+1", "9223372036854775808", "ffffffff-ffff-ffff-ffff-ffffffffffff",
		"00000000-0000-0000-0000-000000000000", "/server/" + uuid + "/files", "/admin/servers/view/7", "/admin/servers/7/edit", "admin/users/view/7/", "/admin/servers/view/../users", "//"} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if n, ok := identity.Number(text); ok && (n < 1 || strconv.FormatInt(n, 10) != text) {
			t.Fatalf("%q is the number %d", text, n)
		}
		for _, prefix := range []ids.Prefix{ids.Server, ids.User, ids.Backup} {
			native, ok := identity.Native(prefix, text)
			if !ok {
				if native != "" && ids.Valid(prefix, native) {
					t.Fatalf("%q is refused as %s", text, native)
				}
				continue
			}
			again, err := identity.UUID(native)
			if err != nil || !ids.Valid(prefix, native) || again != strings.ToLower(text) {
				t.Fatalf("%q is %s, which is %q (%v)", text, native, again, err)
			}
			if short, err := identity.ServerIdentifier(native); err != nil || len(short) != len("serv_")+26 {
				t.Fatalf("%q: %q (%v)", text, short, err)
			}
		}
		kind, page, reference := identity.LinkOf(text)
		switch page {
		case "":
			if kind != "" || reference != "" {
				t.Fatalf("%q: %q %q", text, kind, reference)
			}
		case "/servers/", "/admin/servers/", "/admin/users/":
			if strings.Contains(reference, "/") || !strings.Contains(text, reference) {
				t.Fatalf("%q: %q", text, reference)
			}
		default:
			t.Fatalf("%q leads to %q", text, page)
		}
	})
}
