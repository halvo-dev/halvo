package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/shared/release"
)

// signOptions are the inputs of `eggcatalog sign`.
type signOptions struct {
	Dir       string // the tree to sign (the normal user's build, read only)
	Sigs      string // where index.json.sigs goes ("" = <Dir>/index.json.sigs)
	Reference string // the downloaded, provenance-checked CI artifact
	PubKey    string // the catalog public key file (halvo-catalog-1.pub)
	SecKey    string // the catalog secret key file on the offline image
	Minisign  string
	BaseURL   string
	Yes       bool
	Now       func() time.Time
	Stdin     io.Reader
	Stdout    io.Writer
	// trustAnyTool skips the signing-context and ownership checks (tests
	// run a fake minisign from a temporary directory); hashing stays.
	trustAnyTool bool
}

// maxPublicKeyFile bounds the public key file.
const maxPublicKeyFile = 4 << 10

// sigsDoc and sigsEntry are "<file>.sigs" (SPEC-0012 D1), as the verifier
// reads it.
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

// sign signs Dir/index.json into a ".sigs" document (Sigs) with the catalog key,
// as the dedicated signing user. Before the key is touched it checks the
// signing context and pins minisign (the safeguards of `release sign`),
// verifies both trees with the panel's checks, requires Dir to list
// exactly the entries and egg files of the reference (only the dates may
// differ) and shows a summary. minisign signs a private copy of the
// in-memory index bytes; the result must be a prehashed signature by the
// given key and must verify through the panel's catalog checker.
func sign(ctx context.Context, o signOptions) error {
	if o.Dir == "" || o.Reference == "" || o.PubKey == "" || o.SecKey == "" {
		return errors.New("sign: -dir, -reference, -pubkey and -seckey are required")
	}
	out := o.Sigs
	if out == "" {
		out = filepath.Join(o.Dir, sigsName)
	}
	// Every run signs into a new path (review S3): a ".sigs" document left
	// from an earlier run is never overwritten or mistaken for this one.
	if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("sign: %s already exists: sign into a new, empty directory or a new -sigs path", out)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Stdout == nil {
		o.Stdout = io.Discard
	}
	if err := checkLoaderEnv(os.Environ()); err != nil {
		return err
	}
	if !o.trustAnyTool {
		if err := checkSigningContext(os.Getenv("PATH")); err != nil {
			return err
		}
	}
	tool, err := pinTool(o.Minisign, o.trustAnyTool)
	if err != nil {
		return err
	}
	pub, err := loadCatalogKey(o.PubKey, o.Stdout)
	if err != nil {
		return err
	}
	ref, err := verifyTree(treeCheck{Dir: o.Reference, BaseURL: o.BaseURL})
	if err != nil {
		return fmt.Errorf("sign: reference %s: %w", o.Reference, err)
	}
	tree, err := verifyTree(treeCheck{Dir: o.Dir, BaseURL: o.BaseURL})
	if err != nil {
		return fmt.Errorf("sign: %s: %w", o.Dir, err)
	}
	if err := compareTrees(tree, ref); err != nil {
		return fmt.Errorf("sign: %s differs from the reference %s beyond issued_at and expires_at: %w", o.Dir, o.Reference, err)
	}
	now := o.Now()
	idx := tree.Index
	if !now.Before(idx.ExpiresAt) {
		return fmt.Errorf("sign: the index expired at %s: build it again with a new -issued-at", idx.ExpiresAt.Format(time.RFC3339))
	}
	if idx.IssuedAt.After(now.Add(eggindex.MaxFutureSkew)) {
		return fmt.Errorf("sign: issued_at %s is more than 24 h ahead of this clock", idx.IssuedAt.Format(time.RFC3339))
	}
	if err := confirmSign(o, idx, pub); err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "halvo-eggcatalog-sign-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }() // MkdirTemp creates it 0700
	msg := filepath.Join(work, indexName)
	if err := os.WriteFile(msg, tree.IndexBytes, 0o600); err != nil {
		return err
	}
	minisig := msg + ".minisig"
	tc := "halvo egg catalog issued_at=" + idx.IssuedAt.UTC().Format(time.RFC3339)
	if err := tool.run(ctx, []string{"-S", "-s", o.SecKey, "-m", msg, "-x", minisig, "-t", tc}, o.Stdin, o.Stdout); err != nil {
		return err
	}
	if after, err := readLimited(msg, eggindex.MaxIndexBytes); err != nil || string(after) != string(tree.IndexBytes) {
		return errors.New("sign: index.json changed while it was signed: refusing")
	}
	sigs, err := sigsFromMinisig(minisig, pub)
	if err != nil {
		return err
	}
	if now, err := readLimited(filepath.Join(o.Dir, indexName), eggindex.MaxIndexBytes); err != nil || string(now) != string(tree.IndexBytes) {
		return fmt.Errorf("sign: %s changed since it was verified: refusing", filepath.Join(o.Dir, indexName))
	}
	if err := writeNew(out, sigs); err != nil {
		return err
	}
	check, err := eggindex.NewCatalogChecker(pub)
	if err != nil {
		return err
	}
	if _, err := verifyTree(treeCheck{Dir: o.Dir, BaseURL: o.BaseURL, Check: check, Now: o.Now(), SigsPath: out}); err != nil {
		_ = os.Remove(out)
		return fmt.Errorf("sign: the new signature does not verify: %w", err)
	}
	_, _ = fmt.Fprintf(o.Stdout, "signed %s with catalog key %s: %s\nNext, as your normal user: copy it to %s, run eggcatalog assets -dir %s -out <dir>, then upload (docs/release/egg-catalog.md)\n",
		indexName, pub.KeyID(), out, filepath.Join(o.Dir, sigsName), o.Dir)
	return nil
}

// loadCatalogKey reads the catalog public key. A release key is refused
// (separate trust roots); once the built-in catalog slots are filled the
// key must be one of them, so panels accept the signature.
func loadCatalogKey(path string, w io.Writer) (release.PublicKey, error) {
	data, err := readLimited(path, maxPublicKeyFile)
	if err != nil {
		return release.PublicKey{}, err
	}
	pub, err := release.ParsePublicKey(string(data))
	if err != nil {
		return release.PublicKey{}, fmt.Errorf("%s: %w", path, err)
	}
	for _, k := range release.BuiltinKeys {
		if !k.IsZero() && k == pub {
			return release.PublicKey{}, fmt.Errorf("%s is the release key %s: the egg catalog is signed with its own catalog key only", path, pub.KeyID())
		}
	}
	ids := release.CatalogKeyIDs()
	if ids == [2]string{} {
		_, _ = fmt.Fprintf(w, "note: the built-in catalog key slots are empty; panels refuse the default catalog until a release ships with key %s\n", pub.KeyID())
		return pub, nil
	}
	if ids[0] != pub.KeyID().String() && ids[1] != pub.KeyID().String() {
		return release.PublicKey{}, fmt.Errorf("%s: key %s is not a built-in catalog key (%s): panels would refuse the signature", path, pub.KeyID(), strings.Join(ids[:], ", "))
	}
	return pub, nil
}

// confirmSign shows what will be signed and waits for "sign" unless -yes.
func confirmSign(o signOptions, idx *eggindex.Index, pub release.PublicKey) error {
	_, _ = fmt.Fprintf(o.Stdout, "egg catalog %s: %d eggs, identical to the reference %s apart from the dates\n", o.Dir, len(idx.Eggs), o.Reference)
	_, _ = fmt.Fprintf(o.Stdout, "issued_at %s, expires_at %s (re-sign before then)\n", idx.IssuedAt.Format(time.RFC3339), idx.ExpiresAt.Format(time.RFC3339))
	for _, e := range idx.Eggs {
		_, _ = fmt.Fprintf(o.Stdout, "  %s  %s\n", e.SHA256, e.ID)
	}
	_, _ = fmt.Fprintf(o.Stdout, "catalog key %s will sign index.json into index.json.sigs\n", pub.KeyID())
	if o.Yes {
		return nil
	}
	_, _ = fmt.Fprintf(o.Stdout, "Type sign to continue: ")
	line, err := bufio.NewReader(o.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if strings.TrimSpace(line) != "sign" {
		return errors.New("sign: not confirmed")
	}
	return nil
}

// sigsFromMinisig turns minisign's .minisig into the D1 ".sigs" document
// after checking that it is a prehashed signature by pub.
func sigsFromMinisig(path string, pub release.PublicKey) ([]byte, error) {
	raw, err := readLimited(path, release.MaxMinisigBytes)
	if err != nil {
		return nil, err
	}
	sig, err := release.ParseMinisig(raw)
	if err != nil {
		return nil, fmt.Errorf("minisign output: %w", err)
	}
	if sig.Algorithm != "ED" {
		return nil, errors.New("sign: minisign wrote a legacy (non-prehashed) signature")
	}
	if sig.KeyID != pub.KeyID() {
		return nil, fmt.Errorf("sign: the secret key's ID %s is not the catalog key %s", sig.KeyID, pub.KeyID())
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	doc := sigsDoc{Signatures: []sigsEntry{{Alg: release.AlgMinisignEd25519, KeyID: sig.KeyID.String(), Signature: lines[1],
		TrustedComment: strings.TrimPrefix(lines[2], "trusted comment: "), GlobalSignature: lines[3]}}}
	enc, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(enc, '\n'), nil
}

// writeNew writes data to a file that must not exist yet.
func writeNew(name string, data []byte) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // public signature document
	if err != nil {
		return fmt.Errorf("sign: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
