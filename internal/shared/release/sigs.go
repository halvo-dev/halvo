package release

import "fmt"

const (
	// AlgMinisignEd25519 is the only signature algorithm this verifier
	// checks. Entries with another alg (room for ML-DSA, ADR-0024) are
	// skipped, never trusted.
	AlgMinisignEd25519 = "minisign-ed25519"

	// MaxSigsBytes bounds a "<file>.sigs" document.
	MaxSigsBytes = 16 << 10
	// MaxSignatures bounds the entries of a "<file>.sigs" document.
	MaxSignatures = 8
)

// sigsDoc is "<file>.sigs" (SPEC-0012 D1):
//
//	{"signatures": [{"alg": "minisign-ed25519", "key_id": "<16 hex>",
//	  "signature": "<minisign signature line>", "trusted_comment": "<text>",
//	  "global_signature": "<minisign global signature line>"}]}
//
// signature and global_signature are the second and fourth line of a
// .minisig file; trusted_comment is the third line without its prefix.
type sigsDoc struct {
	Signatures []sigsEntry `json:"signatures"`
}

type sigsEntry struct {
	Alg             string `json:"alg"`
	KeyID           string `json:"key_id"`
	Signature       string `json:"signature"`
	TrustedComment  string `json:"trusted_comment"`
	GlobalSignature string `json:"global_signature"`
}

// ParseSignatures parses a "<file>.sigs" document and returns its minisign
// signatures. Entries with another alg are skipped; a minisign entry whose
// key_id differs from the key ID inside its signature is malformed.
func ParseSignatures(data []byte) ([]Signature, error) {
	var doc sigsDoc
	if err := decodeStrict(data, MaxSigsBytes, &doc); err != nil {
		return nil, err
	}
	if len(doc.Signatures) == 0 {
		return nil, malformed("no signatures")
	}
	if len(doc.Signatures) > MaxSignatures {
		return nil, tooLarge("more than %d signatures", MaxSignatures)
	}
	out := make([]Signature, 0, len(doc.Signatures))
	for i, e := range doc.Signatures {
		if e.Alg != AlgMinisignEd25519 {
			continue
		}
		id, err := ParseKeyID(e.KeyID)
		if err != nil {
			return nil, fmt.Errorf("signature %d: %w", i, err)
		}
		sig, err := parseSignatureParts(e.Signature, e.TrustedComment, e.GlobalSignature)
		if err != nil {
			return nil, fmt.Errorf("signature %d: %w", i, err)
		}
		if sig.KeyID != id {
			return nil, malformed("signature %d: key_id differs from the signature's key ID", i)
		}
		out = append(out, sig)
	}
	return out, nil
}
