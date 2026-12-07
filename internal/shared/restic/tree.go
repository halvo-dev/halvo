package restic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
)

// decodeTreeNodes frames individual nodes before allocation. Sampling may skip
// oversized nodes; strict CatTree retains the public decoder's original bounds.
// Both modes hash the complete bounded tree, so accepted metadata remains
// content-addressed. No more than one 64-KiB node is buffered at a time.
func decodeTreeNodes(ctx context.Context, rd io.Reader, sampling bool, fn func(Node) error) (string, error) {
	h := sha256.New()
	d := NewArrayDecoder(io.TeeReader(rd, h), ArrayLimits{Context: ctx})
	d.enclosed = true
	if sampling {
		d.skipLarge = true
		d.elements = MaxLines
	}
	for _, token := range []string{"{", `"nodes"`, ":"} {
		for i, want := range []byte(token) {
			var got byte
			var e error
			if i == 0 {
				got, e = d.r.nonspace()
			} else {
				got, e = d.r.read()
			}
			if e != nil {
				return "", jsonReadError(e)
			}
			if got != want {
				return "", ErrJSON
			}
		}
	}
	for {
		var node Node
		e := d.Decode(&node)
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return "", e
		}
		if d.skipped {
			continue
		}
		if e = fn(node); e != nil {
			return "", e
		}
	}
	b, e := d.r.nonspace()
	if e != nil {
		return "", jsonReadError(e)
	}
	if b != '}' {
		return "", ErrJSON
	}
	if _, e = d.r.nonspace(); !errors.Is(e, io.EOF) {
		if e != nil {
			return "", e
		}
		return "", ErrJSON
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
