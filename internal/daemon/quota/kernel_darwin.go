//go:build darwin

package quota

import "os"

func platform(Config) (*os.File, kernel, Report, error) { return nil, nil, Report{}, ErrUnsupported }
