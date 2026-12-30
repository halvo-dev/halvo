package telemetry

import (
	"bufio"
	"io"
	"os"
	"strings"
)

// OSFamily reads the family of the distribution from an os-release file: the
// first name of ID_LIKE, else ID (debian for Ubuntu and Debian); "" if it is not one of osFamilies.
func OSFamily(path string) string {
	f, err := os.Open(path) //nolint:gosec // a fixed system path
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	id, family := "", ""
	for lines := bufio.NewScanner(io.LimitReader(f, 64<<10)); lines.Scan(); {
		key, value, _ := strings.Cut(lines.Text(), "=")
		value, _, _ = strings.Cut(strings.Trim(value, `"'`), " ")
		switch key {
		case "ID":
			id = value
		case "ID_LIKE":
			family = value
		}
	}
	if family == "" {
		family = id
	}
	return oneOf(osFamilies, family)
}
