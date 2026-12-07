// Command checkjvm verifies the JVM contract on both supported production
// architectures against pinned yolks platform manifests (TASK-0030 AC-03).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"time"

	"github.com/halvo/halvo/gen/egg"
)

// Every Docker option and platform manifest is a literal allowlisted value;
// generated JVM flags follow the image boundary and never become Docker options.
func imageCommand(ctx context.Context, platform string, major int) *exec.Cmd {
	switch platform {
	case "linux/arm64":
		switch major {
		case 8:
			return exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--platform=linux/arm64", "--entrypoint=java", "ghcr.io/pterodactyl/yolks@sha256:bfc01371d02ee6bc3f92f97294d25884349a978f4bb92b5e4b78982dc34a1eec", "-Xms256M", "-Xmx256M", "-XX:ActiveProcessorCount=2")
		case 11:
			return exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--platform=linux/arm64", "--entrypoint=java", "ghcr.io/pterodactyl/yolks@sha256:fb41c81ac57ee5635ed20667d414bce421460cb0c246e9359c804c3fe7556fe8", "-Xms256M", "-Xmx256M", "-XX:ActiveProcessorCount=2")
		case 17:
			return exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--platform=linux/arm64", "--entrypoint=java", "ghcr.io/pterodactyl/yolks@sha256:b8240edeb231e1fde0a7b625b86b75285cb3692f1f94952b4223bd3c2b215dc8", "-Xms256M", "-Xmx256M", "-XX:ActiveProcessorCount=2")
		case 21:
			return exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--platform=linux/arm64", "--entrypoint=java", "ghcr.io/pterodactyl/yolks@sha256:ec84abbafc18f2820897759b43698e5f819d28c5f75c7d930477775d6bd08bb3", "-Xms256M", "-Xmx256M", "-XX:ActiveProcessorCount=2")
		case 25:
			return exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--platform=linux/arm64", "--entrypoint=java", "ghcr.io/pterodactyl/yolks@sha256:ff8bdfe23c7ab880ffd48f5b9bd2c48323524e780c2109c88a9d3449e9568063", "-Xms256M", "-Xmx256M", "-XX:ActiveProcessorCount=2")
		}
	case "linux/amd64":
		switch major {
		case 8:
			return exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--platform=linux/amd64", "--entrypoint=java", "ghcr.io/pterodactyl/yolks@sha256:555e574c770bddd34dfbbc91590230073ab641afd9bf27b9d81638a7db5c1297", "-Xms256M", "-Xmx256M", "-XX:ActiveProcessorCount=2")
		case 11:
			return exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--platform=linux/amd64", "--entrypoint=java", "ghcr.io/pterodactyl/yolks@sha256:fd9cabce35d05d3a46da48049fb52f043e3754669eb44c82198c9226d0e5b548", "-Xms256M", "-Xmx256M", "-XX:ActiveProcessorCount=2")
		case 17:
			return exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--platform=linux/amd64", "--entrypoint=java", "ghcr.io/pterodactyl/yolks@sha256:4b47f7b7adb8f86c816a8b5bfddc22881ba0ba04df82729bb69822591228a225", "-Xms256M", "-Xmx256M", "-XX:ActiveProcessorCount=2")
		case 21:
			return exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--platform=linux/amd64", "--entrypoint=java", "ghcr.io/pterodactyl/yolks@sha256:b63c9cc6062f8f9163842a7b41110f95d33c4e2d7ebe7c5050d99606bb16abc1", "-Xms256M", "-Xmx256M", "-XX:ActiveProcessorCount=2")
		case 25:
			return exec.CommandContext(ctx, "docker", "run", "--rm", "--network=none", "--platform=linux/amd64", "--entrypoint=java", "ghcr.io/pterodactyl/yolks@sha256:cbb5fd5e44966588da94e5d1ac65e8a5e737a4ac0d23fc267ab547aa10ef7731", "-Xms256M", "-Xmx256M", "-XX:ActiveProcessorCount=2")
		}
	}
	panic("unsupported Java image or platform")
}

func smokeCommand(ctx context.Context, platform string, major int, profile egg.JVMProfile, variant egg.JVMVariant, data egg.JVMProfileData) *exec.Cmd {
	cmd := imageCommand(ctx, platform, major)
	heap := 256
	if profile.ID == "g1-aikar-large" {
		heap = data.Selection.G1Large.MinHeapMiB
	}
	// D82: the large G1 profile is meaningful only above its selection threshold.
	cmd.Args[7] = fmt.Sprintf("-Xms%dM", heap)
	cmd.Args[8] = fmt.Sprintf("-Xmx%dM", heap)
	cmd.Args = append(cmd.Args, variant.Flags...)
	cmd.Args = append(cmd.Args, "-version")
	return cmd
}

func main() {
	platform := flag.String("platform", "linux/arm64", "JVM image platform: linux/arm64 or linux/amd64")
	flag.Parse()
	if err := run(*platform); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(platform string) error {
	if platform != "linux/arm64" && platform != "linux/amd64" {
		return fmt.Errorf("unsupported platform %q", platform)
	}
	rejected := regexp.MustCompile("(?i)unrecognized|obsolete|ignor(ed|ing)|deprecated")
	failed := false
	covered := map[string]bool{}
	profiles := egg.JVMProfiles()
	for _, major := range []int{8, 11, 17, 21, 25} {
		for _, profile := range profiles.Profiles {
			for i, variant := range profile.Variants {
				if major < variant.JavaMajor.Min || major > variant.JavaMajor.Max {
					continue
				}
				key := fmt.Sprintf("%s/%d", profile.ID, i)
				covered[key] = true
				// Sequential: the D82 large-profile pre-touch commits 12 GiB per case.
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
				cmd := smokeCommand(ctx, platform, major, profile, variant, profiles)
				out, err := cmd.CombinedOutput()
				cancel()
				fmt.Printf("%s Java %d %s variant %d, %s %s, %s\n%s", platform, major, profile.ID, i, cmd.Args[7], cmd.Args[8], cmd.Args[6], out)
				if err != nil || rejected.Match(out) {
					fmt.Printf("FAIL: %v\n", err)
					failed = true
				} else {
					fmt.Println("PASS")
				}
			}
		}
	}
	for _, profile := range profiles.Profiles {
		for i := range profile.Variants {
			if !covered[fmt.Sprintf("%s/%d", profile.ID, i)] {
				return fmt.Errorf("unverified variant %s/%d", profile.ID, i)
			}
		}
	}
	if failed {
		return fmt.Errorf("JVM profile compatibility failed on %s", platform)
	}
	return nil
}
