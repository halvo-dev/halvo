package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// A run's throwaway key lives in one directory: seed (hex, 0600), id (hex)
// and key.pub (the minisign public key file `release testkeys` reads).
const (
	seedFile = "seed"
	idFile   = "id"
	pubFile  = "key.pub"
)

func runKeygen(args []string) error {
	fs := newFlags("keygen")
	dir := fs.String("dir", "", "key directory (created 0700)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("keygen: -dir is required")
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		return err
	}
	var seed [32]byte
	var id [8]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return err
	}
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*dir, seedFile), []byte(hex.EncodeToString(seed[:])), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*dir, idFile), []byte(hex.EncodeToString(id[:])), 0o600); err != nil {
		return err
	}
	k := releasetest.NewKeyFromSeed(seed, id)
	return os.WriteFile(filepath.Join(*dir, pubFile), []byte(k.PublicKeyFile()), 0o644) //nolint:gosec // public key
}

// loadKey reads the key of keygen.
func loadKey(dir string) (*releasetest.Key, error) {
	read := func(name string, n int) ([]byte, error) {
		data, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // the run's own key directory
		if err != nil {
			return nil, err
		}
		b, err := hex.DecodeString(strings.TrimSpace(string(data)))
		if err != nil || len(b) != n {
			return nil, fmt.Errorf("%s: want %d hex bytes", name, n)
		}
		return b, nil
	}
	s, err := read(seedFile, 32)
	if err != nil {
		return nil, err
	}
	i, err := read(idFile, 8)
	if err != nil {
		return nil, err
	}
	return releasetest.NewKeyFromSeed([32]byte(s), [8]byte(i)), nil
}

// signFile writes path.sigs with one prehashed minisign signature and checks
// it with the release verifier (the code every client runs), so a format
// slip fails here and not in the VM.
func signFile(k *releasetest.Key, path string) error {
	data, err := os.ReadFile(path) //nolint:gosec // a file of the run's layout
	if err != nil {
		return err
	}
	tc := fmt.Sprintf("timestamp:%d\tfile:%s\thashed", time.Now().Unix(), filepath.Base(path))
	sigs := releasetest.Sigs(k.Entry(data, tc))
	v, err := release.NewVerifier([]release.PublicKey{k.PublicKey()})
	if err != nil {
		return err
	}
	if _, err := v.VerifySigned(data, sigs, len(data)); err != nil {
		return fmt.Errorf("%s: own signature does not verify: %w", path, err)
	}
	return os.WriteFile(path+".sigs", sigs, 0o644) //nolint:gosec // public release layout
}

func runSign(args []string) error {
	fs := newFlags("sign")
	keyDir := fs.String("key", "", "key directory of keygen")
	if err := fs.Parse(args); err != nil {
		return err
	}
	k, err := loadKey(*keyDir)
	if err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("sign: no files")
	}
	for _, f := range fs.Args() {
		if err := signFile(k, f); err != nil {
			return err
		}
	}
	return nil
}

// listFlag collects repeated flags.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

func parseTime(name, v string) (time.Time, error) {
	if d, err := time.ParseDuration(v); err == nil {
		return time.Now().UTC().Add(d).Truncate(time.Second), nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("-%s: an RFC 3339 time or a duration from now: %w", name, err)
	}
	return t.UTC(), nil
}

func sha256File(path string) (string, error) {
	data, err := os.ReadFile(path) //nolint:gosec // a file of the run's layout
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // public release layout
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644) //nolint:gosec // public release layout
}

// runChannel writes channels/<channel>.json (D2) listing the given
// manifests and signs it. -release VERSION=MANIFEST is repeatable.
func runChannel(args []string) error {
	fs := newFlags("channel")
	keyDir := fs.String("key", "", "key directory of keygen")
	out := fs.String("out", "", "index file")
	channel := fs.String("channel", "stable", "channel")
	latest := fs.String("latest", "", "latest version")
	issued := fs.String("issued", "0s", "issued_at (RFC 3339 or a duration from now)")
	expires := fs.String("expires", "720h", "expires_at (RFC 3339 or a duration from now)")
	var rels listFlag
	fs.Var(&rels, "release", "VERSION=MANIFEST (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	k, err := loadKey(*keyDir)
	if err != nil {
		return err
	}
	idx := release.ChannelIndex{Schema: 1, Channel: *channel, Latest: *latest}
	if idx.IssuedAt, err = parseTime("issued", *issued); err != nil {
		return err
	}
	if idx.ExpiresAt, err = parseTime("expires", *expires); err != nil {
		return err
	}
	for _, r := range rels {
		v, path, ok := strings.Cut(r, "=")
		if !ok {
			return fmt.Errorf("-release %q: want VERSION=MANIFEST", r)
		}
		sum, err := sha256File(path)
		if err != nil {
			return err
		}
		idx.Releases = append(idx.Releases, release.IndexRelease{Version: v, ManifestSHA256: sum})
	}
	if err := writeJSON(*out, idx); err != nil {
		return err
	}
	data, err := os.ReadFile(*out)
	if err != nil {
		return err
	}
	if _, err := release.ParseChannelIndex(data); err != nil {
		return fmt.Errorf("%s: %w", *out, err)
	}
	return signFile(k, *out)
}

// eggIndex is the D24 egg index document (internal/panel/eggindex).
type eggIndex struct {
	Schema    int        `json:"schema"`
	Eggs      []eggEntry `json:"eggs"`
	IssuedAt  time.Time  `json:"issued_at"`
	ExpiresAt time.Time  `json:"expires_at"`
}

type eggEntry struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	EggURL      string   `json:"egg_url"`
	SHA256      string   `json:"sha256"`
	Format      string   `json:"format"`
}

// runEggIndex writes and signs an egg index with one entry per
// -egg ID=FILE=URL=FORMAT=NAME.
func runEggIndex(args []string) error {
	fs := newFlags("eggindex")
	keyDir := fs.String("key", "", "key directory of keygen")
	out := fs.String("out", "", "index file")
	issued := fs.String("issued", "0s", "issued_at")
	expires := fs.String("expires", "720h", "expires_at")
	var eggs listFlag
	fs.Var(&eggs, "egg", "ID=FILE=URL=FORMAT=NAME (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	k, err := loadKey(*keyDir)
	if err != nil {
		return err
	}
	doc := eggIndex{Schema: 1}
	if doc.IssuedAt, err = parseTime("issued", *issued); err != nil {
		return err
	}
	if doc.ExpiresAt, err = parseTime("expires", *expires); err != nil {
		return err
	}
	for _, e := range eggs {
		p := strings.SplitN(e, "=", 5)
		if len(p) != 5 {
			return fmt.Errorf("-egg %q: want ID=FILE=URL=FORMAT=NAME", e)
		}
		sum, err := sha256File(p[1])
		if err != nil {
			return err
		}
		doc.Eggs = append(doc.Eggs, eggEntry{ID: p[0], Name: p[4], Description: "Fresh-VM test entry (SPEC-0012 D25).",
			Tags: []string{"minecraft"}, EggURL: p[2], SHA256: sum, Format: p[3]})
	}
	if err := writeJSON(*out, doc); err != nil {
		return err
	}
	return signFile(k, *out)
}

// randReader is the run's randomness (keys, the admin password).
var randReader = rand.Reader
