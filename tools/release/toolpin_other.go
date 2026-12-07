//go:build !unix

package main

import "errors"

// checkTrustedEntry: release sign runs on macOS or Linux only.
func checkTrustedEntry(string) error {
	return errors.New("sign: only macOS and Linux can check tool ownership")
}
