package identity

import (
	"encoding/hex"
	"errors"
	"math/big"
	"strings"

	"github.com/halvo/halvo/internal/shared/ids"
)

// nativeDigits are the digits of a native ID in their order (package ids);
// math/big writes the same values as 0 to 9 and a to v.
const (
	nativeDigits = "0123456789abcdefghjkmnpqrstvwxyz"
	bigDigits    = "0123456789abcdefghijklmnopqrstuv"
)

var errNative = errors.New("compat: not a native id")

// UUID returns the UUID of a native ID: its UUIDv7 as text (D15).
func UUID(nativeID string) (string, error) {
	u, err := bytesOf(nativeID)
	if err != nil {
		return "", err
	}
	return format(u), nil
}

// Native returns the native ID with prefix p that has the UUID text; ok is
// false for anything that is not the UUID of a native ID.
func Native(p ids.Prefix, text string) (id string, ok bool) {
	compact := strings.ReplaceAll(text, "-", "")
	raw, err := hex.DecodeString(compact)
	if err != nil || len(raw) != len(ids.UUID{}) || format(ids.UUID(raw)) != strings.ToLower(text) {
		return "", false
	}
	digits := new(big.Int).SetBytes(raw).Text(32)
	id = strings.Map(func(r rune) rune { return rune(nativeDigits[strings.IndexRune(bigDigits, r)]) }, digits)
	id = string(p) + "_" + strings.Repeat("0", ids.EncodedLen-len(id)) + id
	return id, ids.Valid(p, id)
}

func bytesOf(nativeID string) (ids.UUID, error) {
	prefix, _, ok := strings.Cut(nativeID, "_")
	if !ok {
		return ids.UUID{}, errNative
	}
	return ids.Parse(ids.Prefix(prefix), nativeID)
}

func format(u ids.UUID) string {
	h := hex.EncodeToString(u[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
