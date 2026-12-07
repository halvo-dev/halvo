package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/halvo/halvo/internal/shared/release"
)

// Install scripts are small; bound reads before signature verification (S-07).
const maxScriptBytes = 1 << 20

// verifyScriptSignatures checks both published formats with the same verifier
// and keys as the index, including the prehash and trusted-comment signature.
func verifyScriptSignatures(keys []release.PublicKey, dir string, m *release.Manifest) error {
	v, err := release.NewVerifier(keys)
	if err != nil {
		return err
	}
	for _, a := range m.Artifacts {
		if a.Kind != release.KindScript {
			continue
		}
		p := filepath.Join(dir, a.URL)
		if err := verifyScriptSignature(v, p); err != nil {
			return fmt.Errorf("script %s: %w", a.Name, err)
		}
	}
	return nil
}

func verifyScriptSignature(v *release.Verifier, p string) error {
	data, err := readLimitedFile(p, maxScriptBytes)
	if err != nil {
		return err
	}
	sigs, err := readLimitedFile(p+".sigs", release.MaxSigsBytes)
	if err != nil {
		return err
	}
	if _, err := v.VerifySigned(data, sigs, maxScriptBytes); err != nil {
		return err
	}
	raw, err := readLimitedFile(p+".minisig", release.MaxMinisigBytes)
	if err != nil {
		return err
	}
	sig, err := release.ParseMinisig(raw)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	doc, err := json.Marshal(sigsDoc{Signatures: []sigsEntry{{
		Alg: release.AlgMinisignEd25519, KeyID: sig.KeyID.String(), Signature: lines[1],
		TrustedComment: sig.TrustedComment, GlobalSignature: lines[3],
	}}})
	if err != nil {
		return err
	}
	_, err = v.VerifySigned(data, doc, maxScriptBytes)
	return err
}
