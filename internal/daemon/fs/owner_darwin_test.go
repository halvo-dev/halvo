//go:build darwin

package fs

import (
	"context"
	"strings"
	"testing"
)

// On macOS (development) an owner other than the process's IDs cannot be
// applied: writes fail with ErrUnsupported and publish nothing.
func TestForeignOwnerUnsupportedOnDarwin(t *testing.T) {
	owner := testOwner()
	r, dir := fixture(t, Config{Options: Options{Owner: Owner{UID: owner.UID + 1, GID: owner.GID}}})
	wantError(t, r.Create(context.Background(), "x", strings.NewReader("x"), 1, 0), ErrUnsupported)
	wantError(t, r.Mkdir(context.Background(), "d", 0), ErrUnsupported)
	assertNoTemps(t, dir)
}
