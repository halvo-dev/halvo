package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func Prepare(ctx context.Context, root string, executor Executor) error {
	p, _ := GetProfile("validation")
	return PrepareProfile(ctx, root, p, executor)
}

func PrepareProfile(ctx context.Context, root string, p Profile, executor Executor) error {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return errors.New("benchmark fixture lock targets a native Linux amd64 host")
	}
	lock, err := LoadLock(filepath.Join(root, "artifacts.lock"))
	if err != nil {
		return err
	}
	lock.Artifacts = ProfileArtifacts(lock.Artifacts, p)
	dir := filepath.Join(root, "downloads")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	for _, a := range lock.Artifacts {
		if a.Image != "" {
			if _, err = executor.Output(ctx, "docker", "pull", "--", a.Image); err != nil {
				return err
			}
		} else if err = Download(ctx, DownloadClient(), a, dir); err != nil {
			return err
		}
	}
	if p.Name != "smoke" {
		wings, err := os.Open(filepath.Clean(filepath.Join(dir, "wings")))
		if err != nil {
			return err
		}
		// Change the verified file's mode through its descriptor; avoid a path race.
		err = wings.Chmod(0500)
		_ = wings.Close()
		if err != nil {
			return err
		}
	}
	images := map[string]string{}
	for _, a := range lock.Artifacts {
		images[a.ID] = a.Image
	}
	build := filepath.Join(root, "plugin", "build")
	if err = os.MkdirAll(build, 0750); err != nil {
		return err
	}
	// The image has no network during compilation; all inputs have already been verified.
	prefix := []string{"run", "--rm", "--network", "none", "--label", Label + "=prepare", "--mount", "type=bind,src=" + root + ",dst=/bench", images["jdk"]}
	classpath := "/bench/downloads/paper-api:/bench/downloads/spark-api:/bench/downloads/adventure-api:/bench/downloads/adventure-key:/bench/downloads/examination-api"
	if _, err = executor.Output(ctx, "docker", append(append([]string{}, prefix...), "javac", "-encoding", "UTF-8", "-proc:none", "-cp", classpath, "-d", "/bench/plugin/build", "/bench/plugin/src/HalvoBenchProbe.java")...); err != nil {
		return fmt.Errorf("compile probe: %w", err)
	}
	if _, err = executor.Output(ctx, "docker", append(append([]string{}, prefix...), "jar", "--create", "--file", "/bench/plugin/build/HalvoBenchProbe.jar", "-C", "/bench/plugin/build", "dev", "-C", "/bench/plugin", "plugin.yml")...); err != nil {
		return err
	}
	// License identifiers come from each installed package's copyright metadata, not guesses.
	inventoryScript := `dpkg-query -W -f='${Package}\t${Version}\n' | while IFS="$(printf '\t')" read -r pkg version; do license=$(sed -n 's/^License: *//p' "/usr/share/doc/$pkg/copyright" 2>/dev/null | sort -u | tr '\n' ','); if [ -z "$license" ]; then license="see:/usr/share/doc/$pkg/copyright"; fi; printf '%s\t%s\t%s\n' "$pkg" "$version" "$license"; done`
	inventory, err := executor.Output(ctx, "docker", append(append([]string{}, prefix...), "sh", "-c", inventoryScript)...)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(inventory))) == 0 {
		return errors.New("empty JDK package inventory")
	}
	return os.WriteFile(filepath.Join(dir, "jdk-packages.tsv"), inventory, 0600)
}
