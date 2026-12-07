//go:build !linux

package migrate

import "errors"

func renameExchange(string, string) error {
	return errors.New("migrate: RENAME_EXCHANGE is Linux-only")
}
