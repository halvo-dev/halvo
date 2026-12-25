package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/halvo/halvo/internal/shared/release"
)

// channelScripts are the install scripts that publish-channel also keeps in
// the channels release. get.halvo.dev/channels/install.sh therefore works
// without a version, also before the first stable release: with --channel the
// script takes the newest version from the signed channel index.
var channelScripts = []string{"install.sh", "node.sh"}

// channelScriptFiles lists a script and its two signature files.
func channelScriptFiles(name string) []string {
	return []string{name, name + ".sigs", name + ".minisig"}
}

type githubRelease struct {
	TagName string
	IsDraft bool
}

// newestRelease reports whether no published version is newer than version.
// Both channels share the scripts, so a backport or an older beta must not
// put older scripts in place of newer ones. A repeated run of the same
// version uploads the same files again.
func newestRelease(version string, releases []githubRelease) (bool, error) {
	next, err := release.ParseVersion(version)
	if err != nil {
		return false, err
	}
	for _, r := range releases {
		tag, ok := strings.CutPrefix(r.TagName, "v")
		if !ok || r.IsDraft {
			continue
		}
		v, err := release.ParseVersion(tag)
		if err != nil {
			return false, fmt.Errorf("published release %q: %w", r.TagName, err)
		}
		if v.Compare(next) > 0 {
			return false, nil
		}
	}
	return true, nil
}

// verifyChannelScripts checks both signature formats of every script in dir.
func verifyChannelScripts(v *release.Verifier, dir string) error {
	for _, name := range channelScripts {
		if err := verifyScriptSignature(v, filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("script %s: %w", name, err)
		}
	}
	return nil
}

// UploadScripts replaces the scripts of the channels release with the
// verified files of dir and reads them back. GitHub cannot replace a script
// and its signatures at once; a check in between fails and works again after
// the upload.
func (g *ghPublication) UploadScripts(ctx context.Context, v *release.Verifier, dir string, stdout io.Writer) error {
	for _, name := range channelScripts {
		args := []string{"release", "upload", "channels", "--repo", g.repo, "--clobber", "--"}
		for _, f := range channelScriptFiles(name) {
			args = append(args, filepath.Join(dir, f))
		}
		if _, err := g.run(ctx, args...); err != nil {
			return fmt.Errorf("upload %s: %w", name, err)
		}
	}
	got, err := os.MkdirTemp(g.work, "scripts-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(got) }()
	args := []string{"release", "download", "channels", "--repo", g.repo, "--dir", got}
	for _, name := range channelScripts {
		for _, f := range channelScriptFiles(name) {
			args = append(args, "--pattern", f)
		}
	}
	if _, err := g.run(ctx, args...); err != nil {
		return fmt.Errorf("readback of the scripts: %w", err)
	}
	if err := verifyChannelScripts(v, got); err != nil {
		return fmt.Errorf("readback: %w", err)
	}
	for _, name := range channelScripts {
		for _, f := range channelScriptFiles(name) {
			want, err := readLimitedFile(filepath.Join(dir, f), maxScriptBytes)
			if err != nil {
				return err
			}
			have, err := readLimitedFile(filepath.Join(got, f), maxScriptBytes)
			if err != nil {
				return err
			}
			if !bytes.Equal(want, have) {
				return errors.New("readback: " + f + " differs from the verified release file")
			}
		}
	}
	_, err = fmt.Fprintln(stdout, "install.sh, node.sh: upload; readback verified")
	return err
}
