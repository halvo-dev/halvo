package docker

import (
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// testPolicy trusts exactly the given local images.
func testPolicy(images ...string) runtime.Policy {
	p, err := runtime.NewPolicy(images, nil)
	if err != nil {
		panic(err)
	}
	return p
}
