package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

func TestNewestRelease(t *testing.T) {
	t.Parallel()
	published := func(tags ...string) []githubRelease {
		var r []githubRelease
		for _, tag := range tags {
			r = append(r, githubRelease{TagName: tag})
		}
		return r
	}
	for _, tc := range []struct {
		name, version string
		releases      []githubRelease
		want, fail    bool
	}{
		{"first release", "1.0.0-beta.1", nil, true, false},
		{"other tags do not count", "1.0.0-beta.1", published("channels", "eggs"), true, false},
		{"next beta", "1.0.0-beta.2", published("channels", "v1.0.0-beta.1"), true, false},
		{"repeated run of the same version", "1.0.0-beta.2", published("v1.0.0-beta.1", "v1.0.0-beta.2"), true, false},
		{"stable after its betas", "1.0.0", published("v1.0.0-beta.10", "v1.0.0-rc.1"), true, false},
		{"stable backport below a newer beta", "1.0.1", published("v1.0.0", "v1.1.0-beta.1"), false, false},
		{"older beta after stable", "1.0.0-rc.2", published("v1.0.0"), false, false},
		{"a newer draft does not count", "1.0.0", []githubRelease{{TagName: "v1.1.0", IsDraft: true}}, true, false},
		{"unknown version tag", "1.0.0", published("vnext"), false, true},
		{"invalid version", "1.0", nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := newestRelease(tc.version, tc.releases)
			if got != tc.want || (err != nil) != tc.fail {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}

// signedScripts writes both scripts with their signatures into a directory.
func signedScripts(t *testing.T, k *releasetest.Key, text string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range channelScripts {
		data := []byte(text + name)
		p := filepath.Join(dir, name)
		writeFile(t, p, string(data))
		writeFile(t, p+".sigs", string(k.Sign(data)))
		writeFile(t, p+".minisig", string(releasetest.Minisig(k.Entry(data, "halvo "+name))))
	}
	return dir
}

// The published assets are the verified files: the upload names every script
// with both signatures, and the readback refuses anything else.
func TestUploadScripts(t *testing.T) {
	t.Parallel()
	k := releasetest.NewKey(t)
	v, err := release.NewVerifier([]release.PublicKey{k.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	dir, older := signedScripts(t, k, "new "), signedScripts(t, k, "old ")
	if err := verifyChannelScripts(v, dir); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, name := range channelScripts {
		want = append(want, channelScriptFiles(name)...)
	}
	for _, tc := range []struct {
		name string
		// served is what GitHub answers to the readback; nil: what was uploaded.
		served  string
		damage  string
		failOn  string
		wantErr string
	}{
		{name: "uploaded and read back"},
		{name: "upload fails", failOn: "upload", wantErr: "upload install.sh"},
		{name: "readback fails", failOn: "download", wantErr: "readback"},
		{name: "correctly signed but older scripts", served: older, wantErr: "differs"},
		{name: "damaged script", damage: "node.sh", wantErr: "script node.sh"},
		{name: "damaged signature", damage: "install.sh.minisig", wantErr: "script install.sh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := map[string][]byte{}
			g := &ghPublication{repo: "halvo-dev/halvo", work: t.TempDir()}
			g.run = func(_ context.Context, args ...string) ([]byte, error) {
				if args[1] == tc.failOn {
					return nil, errors.New("offline")
				}
				switch args[1] {
				case "upload":
					for _, p := range args[slices.Index(args, "--")+1:] {
						data, err := readLimitedFile(p, maxScriptBytes)
						if err != nil {
							return nil, err
						}
						assets[filepath.Base(p)] = data
					}
				case "download":
					for i, a := range args {
						if a != "--pattern" {
							continue
						}
						data := assets[args[i+1]]
						if tc.served != "" {
							var err error
							if data, err = readLimitedFile(filepath.Join(tc.served, args[i+1]), maxScriptBytes); err != nil {
								return nil, err
							}
						}
						if args[i+1] == tc.damage {
							data = []byte("damaged")
						}
						writeFile(t, filepath.Join(args[slices.Index(args, "--dir")+1], args[i+1]), string(data))
					}
				}
				return nil, nil
			}
			err := g.UploadScripts(t.Context(), v, dir, io.Discard)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range want {
				if len(assets[f]) == 0 {
					t.Errorf("%s was not uploaded", f)
				}
			}
			if len(assets) != len(want) {
				t.Errorf("uploaded %d files, want %d", len(assets), len(want))
			}
		})
	}
}

func TestVerifyChannelScriptsRefuses(t *testing.T) {
	t.Parallel()
	k, other := releasetest.NewKey(t), releasetest.NewKey(t)
	v, err := release.NewVerifier([]release.PublicKey{k.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyChannelScripts(v, signedScripts(t, other, "x")); err == nil {
		t.Error("scripts of a foreign key accepted")
	}
	dir := signedScripts(t, k, "x")
	if err := os.Remove(filepath.Join(dir, "node.sh.minisig")); err != nil {
		t.Fatal(err)
	}
	if err := verifyChannelScripts(v, dir); err == nil {
		t.Error("missing signature accepted")
	}
}
