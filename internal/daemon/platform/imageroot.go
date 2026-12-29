package platform

import (
	"fmt"
	"os"

	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// imageRestic is the only file of the image whose owner halvod checks
// (binaries.Verify); it is the default of --restic-path.
const imageRestic = "usr/lib/halvo/restic"

// PrepareImageRoot makes the Docker image start on a Docker with userns-remap
// (SPEC-0017 D14). It has to run before halvod reads its first file; outside
// the image it does nothing.
//
// Such a Docker unpacks every image shifted: what is root's in the image
// belongs to the first remapped UID, although halvod's container is in the
// host's user namespace, and halvod refuses a file or a directory below one
// that is not root's. halvod takes the directories of its own container back
// instead of trusting that UID, which is root in the containers of the servers.
func PrepareImageRoot() error {
	if os.Getenv(config.DeploymentKey) != config.DeploymentImage {
		return nil
	}
	// Not on a host with the variable set by mistake.
	if file, err := containerFile(); err != nil || file == "" {
		return err
	}
	// In a user namespace of its own the IDs are not those of the host. The
	// checks of the image name the option that is missing then.
	if !hasHostUsers() {
		return nil
	}
	if err := reclaimRoot(containerRoot, imageRestic); err != nil {
		return fmt.Errorf("halvod: Docker runs with userns-remap, so the files of this container do not belong to root, and halvod cannot change that: %w", err)
	}
	return nil
}

func hasHostUsers() bool {
	return (imageHost{proc: procRoot}).checkInitialUser() == nil
}
