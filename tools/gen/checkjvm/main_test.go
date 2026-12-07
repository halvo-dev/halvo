package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/egg"
)

func TestSmokeCommandPlatformsAndHeap(t *testing.T) {
	data := egg.JVMProfiles()
	for _, platform := range []string{"linux/arm64", "linux/amd64"} {
		for _, major := range []int{8, 11, 17, 21, 25} {
			for _, profile := range data.Profiles {
				for _, variant := range profile.Variants {
					if major < variant.JavaMajor.Min || major > variant.JavaMajor.Max {
						continue
					}
					cmd := smokeCommand(context.Background(), platform, major, profile, variant, data)
					if cmd.Args[4] != "--platform="+platform || !strings.HasPrefix(cmd.Args[6], "ghcr.io/pterodactyl/yolks@sha256:") || cmd.Args[len(cmd.Args)-1] != "-version" || !slices.Contains(cmd.Args, "--network=none") {
						t.Fatalf("unsafe smoke command: %v", cmd.Args)
					}
					want := "256M"
					if profile.ID == "g1-aikar-large" {
						want = "12288M"
						if !slices.Contains(cmd.Args, "-XX:SurvivorRatio=32") {
							t.Fatal("D82 lost the normative survivor ratio")
						}
					}
					if cmd.Args[7] != "-Xms"+want || cmd.Args[8] != "-Xmx"+want {
						t.Fatalf("D82 heap: %v", cmd.Args)
					}
					if imageCommand(context.Background(), "linux/arm64", major).Args[6] == imageCommand(context.Background(), "linux/amd64", major).Args[6] {
						t.Fatal("platform manifests must be pinned separately")
					}
				}
			}
		}
	}
}
