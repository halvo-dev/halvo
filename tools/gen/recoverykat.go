package main

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

// Only contract fixtures use fixed entropy; no production recovery code lives
// here. RFC 9180's labeled HKDF makes the fixture independently reproducible.
func katExtract(suite, label string, salt, ikm []byte) ([]byte, error) {
	return hkdf.Extract(sha256.New, append([]byte("HPKE-v1"+suite+label), ikm...), salt)
}
func katExpand(suite, label string, prk, info []byte, n int) ([]byte, error) {
	if n < 0 || n > 65535 {
		return nil, fmt.Errorf("invalid HPKE expansion length")
	}
	var prefix [2]byte
	binary.BigEndian.PutUint16(prefix[:], uint16(n))
	return hkdf.Expand(sha256.New, prk, string(append(append(prefix[:], []byte("HPKE-v1"+suite+label)...), info...)), n)
}

const katKEMSuite = "KEM\x00\x20"
const katSuite = "HPKE\x00\x20\x00\x01\x00\x03"

var regexpRepositoryID = regexp.MustCompile(`^brp_[0-9a-z]{26}$`)
var regexpFingerprint = regexp.MustCompile(`^[0-9a-f]{32}$`)

func katKey(ikm []byte) (*ecdh.PrivateKey, error) {
	prk, err := katExtract(katKEMSuite, "dkp_prk", nil, ikm)
	if err != nil {
		return nil, err
	}
	sk, err := katExpand(katKEMSuite, "sk", prk, nil, 32)
	if err != nil {
		return nil, err
	}
	return ecdh.X25519().NewPrivateKey(sk)
}

func katSeal(recipient *ecdh.PublicKey, ephemeral, plaintext, aad []byte) ([]byte, []byte, error) {
	e, err := katKey(ephemeral)
	if err != nil {
		return nil, nil, err
	}
	enc := e.PublicKey().Bytes()
	dh, err := e.ECDH(recipient)
	if err != nil {
		return nil, nil, err
	}
	prk, err := katExtract(katKEMSuite, "eae_prk", nil, dh)
	if err != nil {
		return nil, nil, err
	}
	shared, err := katExpand(katKEMSuite, "shared_secret", prk, append(append([]byte{}, enc...), recipient.Bytes()...), 32)
	if err != nil {
		return nil, nil, err
	}
	pskID, err := katExtract(katSuite, "psk_id_hash", nil, nil)
	if err != nil {
		return nil, nil, err
	}
	infoHash, err := katExtract(katSuite, "info_hash", nil, []byte("halvo restic recovery v1"))
	if err != nil {
		return nil, nil, err
	}
	context := append(append([]byte{0}, pskID...), infoHash...)
	secret, err := katExtract(katSuite, "secret", shared, nil)
	if err != nil {
		return nil, nil, err
	}
	key, err := katExpand(katSuite, "key", secret, context, 32)
	if err != nil {
		return nil, nil, err
	}
	nonce, err := katExpand(katSuite, "base_nonce", secret, context, 12)
	if err != nil {
		return nil, nil, err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, nil, err
	}
	return enc, aead.Seal(nil, nonce, plaintext, aad), nil
}

type recoveryKAT struct {
	Format      string          `json:"format"`
	Secret      string          `json:"secret_hex"`
	Words       []string        `json:"words"`
	IKM         string          `json:"ikm_hex"`
	PublicKey   string          `json:"public_key_hex"`
	Fingerprint string          `json:"fingerprint"`
	Ephemeral   string          `json:"ephemeral_ikm_hex"`
	Password    string          `json:"password"`
	File        json.RawMessage `json:"file"`
}

func validateRecoveryKAT(data []byte, schema *jsonValue) error {
	var v recoveryKAT
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return err
	}
	if _, err := parseJSONTree(data, 16); err != nil {
		return err
	}
	if v.Format != "halvo.recovery-kat/v1" {
		return fmt.Errorf("unknown recovery KAT version")
	}
	secret, err := hex.DecodeString(v.Secret)
	if err != nil || len(secret) != 32 {
		return fmt.Errorf("KAT secret")
	}
	// This fixture uses BIP-39's all-zero 256-bit entropy: 23 abandon + art.
	if !bytes.Equal(secret, make([]byte, 32)) || len(v.Words) != 24 || strings.Join(v.Words, " ") != strings.Repeat("abandon ", 23)+"art" {
		return fmt.Errorf("KAT BIP-39 words")
	}
	ikm, err := hkdf.Key(sha256.New, secret, []byte("halvo-recovery-v1"), "x25519", 32)
	if err != nil {
		return err
	}
	key, err := katKey(ikm)
	if err != nil {
		return err
	}
	pub := key.PublicKey().Bytes()
	fp := sha256.Sum256(pub)
	if hex.EncodeToString(ikm) != v.IKM || hex.EncodeToString(pub) != v.PublicKey || hex.EncodeToString(fp[:16]) != v.Fingerprint {
		return fmt.Errorf("KAT derivation mismatch")
	}
	f, err := parseJSONTree(v.File, 16)
	if err != nil {
		return err
	}
	if err = validateBackupValue(schema, f, "file"); err != nil {
		return err
	}
	if len(v.File) > 4096 || f.field("recipient_fingerprint").str != v.Fingerprint {
		return fmt.Errorf("KAT recovery file bound or fingerprint")
	}
	eph, err := hex.DecodeString(v.Ephemeral)
	if err != nil || len(eph) != 32 {
		return fmt.Errorf("KAT ephemeral")
	}
	enc, ciphertext, err := katSeal(key.PublicKey(), eph, []byte(v.Password), []byte(f.field("repository_id").str))
	if err != nil {
		return err
	}
	if base64.RawURLEncoding.EncodeToString(enc) != f.field("enc").str || base64.RawURLEncoding.EncodeToString(ciphertext) != f.field("ciphertext").str {
		return fmt.Errorf("KAT encryption mismatch")
	}
	// Cross-check our deterministic reference ciphertext with Go's HPKE,
	// which has independent KEM/KDF/key schedule and AEAD implementations.
	priv, err := hpke.NewDHKEMPrivateKey(key)
	if err != nil {
		return err
	}
	r, err := hpke.NewRecipient(enc, priv, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), []byte("halvo restic recovery v1"))
	if err != nil {
		return err
	}
	plain, err := r.Open([]byte(f.field("repository_id").str), ciphertext)
	if err != nil {
		return err
	}
	if string(plain) != v.Password {
		return fmt.Errorf("KAT plaintext mismatch")
	}
	return nil
}

type repositoryPathVector struct {
	Kind           string `yaml:"kind"`
	Root           string `yaml:"root"`
	Prefix         string `yaml:"prefix"`
	GatewayURL     string `yaml:"gateway_url"`
	RepositoryID   string `yaml:"repository_id"`
	Fingerprint    string `yaml:"fingerprint"`
	RepositoryRoot string `yaml:"repository_root"`
	RestURL        string `yaml:"rest_url"`
	RecoveryFile   string `yaml:"recovery_file"`
	InstanceID     string `yaml:"instance_id"`
	CreatedAt      string `yaml:"created_at"`
	ProfileFile    string `yaml:"profile_file"`
}

var regexpInstanceID = regexp.MustCompile(`^ins_[0-9a-z]{26}$`)

// profileFileName is SPEC-0006 D118's name: instance ID and the compact UTC
// created_at with whole seconds.
func profileFileName(instance, created string) (string, bool) {
	t, err := time.Parse(time.RFC3339, created)
	if err != nil || !regexpInstanceID.MatchString(instance) || t.Format("2006-01-02T15:04:05Z") != created {
		return "", false
	}
	return instance + "." + t.Format("20060102T150405Z") + ".json", true
}

func validateRepositoryPaths(data []byte) error {
	var c struct {
		Format  string                 `yaml:"format"`
		Vectors []repositoryPathVector `yaml:"vectors"`
	}
	if err := decodeCatalog(bytes.NewReader(data), &c); err != nil {
		return err
	}
	if c.Format != "halvo.repository-paths/v1" || len(c.Vectors) < 3 || len(c.Vectors) > 100 {
		return fmt.Errorf("repository path vector count or format")
	}
	kinds := map[string]bool{}
	for _, v := range c.Vectors {
		if !regexpRepositoryID.MatchString(v.RepositoryID) || !regexpFingerprint.MatchString(v.Fingerprint) {
			return fmt.Errorf("invalid repository vector ID or fingerprint")
		}
		var root, rest string
		switch v.Kind {
		case "gateway_disk", "node_local":
			if !strings.HasPrefix(v.Root, "/") {
				return fmt.Errorf("relative repository root")
			}
			root = v.Root
		case "gateway_s3":
			root = path.Join(v.Root, v.Prefix)
		default:
			return fmt.Errorf("unknown repository kind")
		}
		if v.Kind != "node_local" {
			rest = strings.TrimRight(v.GatewayURL, "/") + "/" + v.RepositoryID + "/"
		}
		profile, ok := profileFileName(v.InstanceID, v.CreatedAt)
		if !ok || v.ProfileFile != path.Join(root, ".halvo-profile", profile) {
			return fmt.Errorf("canonical profile path mismatch for %s", v.Kind)
		}
		if v.RepositoryRoot != path.Join(root, v.RepositoryID)+"/" || v.RestURL != rest || v.RecoveryFile != path.Join(root, ".halvo-recovery", v.RepositoryID+"."+v.Fingerprint+".json") {
			return fmt.Errorf("canonical repository path mismatch for %s", v.Kind)
		}
		kinds[v.Kind] = true
	}
	if len(kinds) != 3 {
		return fmt.Errorf("repository vectors must cover every kind")
	}
	return nil
}
