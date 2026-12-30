package identity

import (
	"crypto/sha1" //nolint:gosec // the form of these IDs is fixed by the other panels and RFC 9562 (D15); nothing is protected by them
	"encoding/base32"
	"encoding/hex"
	"slices"

	"github.com/halvo/halvo/internal/shared/ids"
)

// nestNamespace is the UUIDv5 of halvo.dev in the DNS namespace of RFC 9562.
// It never changes, or every nest would get another UUID.
var nestNamespace = ids.UUID{0x7b, 0x54, 0xd8, 0x16, 0x89, 0xf7, 0x59, 0x53, 0x8f, 0xf5, 0x3b, 0x42, 0x63, 0x9f, 0xcc, 0x3b}

// ServerIdentifier returns the identifier with which the other panels name a
// server in real-time events: serv_ and its UUID in base32 (D15).
func ServerIdentifier(nativeID string) (string, error) {
	u, err := bytesOf(nativeID)
	if err != nil {
		return "", err
	}
	return "serv_" + base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding).EncodeToString(u[:]), nil
}

// ActivityID returns the ID of an entry of the activity log: the SHA-1 of the
// native ID (D15). It is a form, not a secret: a native ID can be guessed from
// it.
func ActivityID(nativeID string) string {
	sum := sha1.Sum([]byte(nativeID)) //nolint:gosec // see the import
	return hex.EncodeToString(sum[:])
}

// NestUUID returns the UUID of a nest: the UUIDv5 of its tag (D15).
func NestUUID(tag string) string {
	sum := sha1.Sum(slices.Concat(nestNamespace[:], []byte(tag))) //nolint:gosec // see the import
	u := ids.UUID(sum[:16])
	u[6] = u[6]&0x0f | 0x50
	u[8] = u[8]&0x3f | 0x80
	return format(u)
}
