package http_test

import "crypto/ed25519"

type edPub = ed25519.PublicKey

func ed(b []byte) ed25519.PublicKey { return ed25519.PublicKey(b) }
