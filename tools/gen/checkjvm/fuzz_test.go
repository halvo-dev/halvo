package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/egg"
)

func FuzzJVMPlatformCommand(f *testing.F) {
	// TestSmokeCommandPlatformsAndHeap covers both supported platforms; CLI
	// option-like and malformed values must be refused before Docker executes.
	for _, platform := range []string{"linux/arm64", "linux/amd64", "", "--privileged", "linux/arm64;id", "linux/arm64\x00"} {
		for selector := range uint8(5) {
			f.Add(platform, selector)
		}
	}
	f.Fuzz(func(t *testing.T, platform string, selector uint8) {
		if platform != "linux/arm64" && platform != "linux/amd64" {
			if err := run(platform); err == nil {
				t.Fatal("unapproved platform accepted")
			}
			return
		}
		data := egg.JVMProfiles()
		major := []int{8, 11, 17, 21, 25}[int(selector)%5]
		for _, profile := range data.Profiles {
			for _, variant := range profile.Variants {
				if major < variant.JavaMajor.Min || major > variant.JavaMajor.Max {
					continue
				}
				cmd := smokeCommand(context.Background(), platform, major, profile, variant, data)
				if len(cmd.Args) < 10 || !slices.Equal(cmd.Args[1:6], []string{"run", "--rm", "--network=none", "--platform=" + platform, "--entrypoint=java"}) || !strings.HasPrefix(cmd.Args[6], "ghcr.io/pterodactyl/yolks@sha256:") || len(cmd.Args[6]) != len("ghcr.io/pterodactyl/yolks@sha256:")+64 || cmd.Args[len(cmd.Args)-1] != "-version" {
					t.Fatal("unsafe Docker command structure")
				}
				want := "256M"
				if profile.ID == "g1-aikar-large" {
					want = "12288M"
				}
				if cmd.Args[7] != "-Xms"+want || cmd.Args[8] != "-Xmx"+want || cmd.Args[9] != "-XX:ActiveProcessorCount=2" || !slices.Equal(cmd.Args[10:len(cmd.Args)-1], variant.Flags) {
					t.Fatal("catalog flags or normative heap were changed")
				}
			}
		}
	})
}
