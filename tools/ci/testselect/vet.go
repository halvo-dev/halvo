package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strings"
)

// vetSet is one way to compile the repository: a platform and a list of build
// tags. Arch is amd64 if it is empty.
type vetSet struct {
	OS, Tags, Arch string
}

func (s vetSet) arch() string { return cmp.Or(s.Arch, "amd64") }

// vetSets are what `testselect vet` compiles, tests included. A test behind a
// tag runs in few jobs or by hand only, and golangci-lint sees few tags, so
// without this a file could stop compiling unnoticed (TASK-0705).
//
// TestEveryGoFileIsCompiled fails for a file that no set compiles, and
// TestTagsInUseAreVetted for a list of tags that a job or a script uses and
// that is missing here.
var vetSets = []vetSet{
	{OS: "linux"},
	{OS: "linux", Tags: "halvo_root"},
	{OS: "linux", Tags: "halvo_restic"},
	{OS: "linux", Tags: "halvo_root,halvo_restic"},
	{OS: "linux", Tags: "halvo_root,halvo_restic,halvo_systemd"},
	{OS: "linux", Tags: "halvo_systemd"},
	{OS: "linux", Tags: "halvo_rootless"},
	{OS: "linux", Tags: "halvo_dbhost"},
	{OS: "linux", Tags: "halvo_acme"},
	{OS: "linux", Tags: "halvo_e2e"},
	{OS: "linux", Tags: "halvo_testkeys,halvo_e2e"},
	{OS: "linux", Tags: "halvo_gitoracle"},
	{OS: "linux", Tags: "halvo_freshvm"},
	{OS: "linux", Tags: "halvo_evidence"},
	// Halvo ships arm64 as well; the filters of the backup sandbox have files of
	// their own for it, also in the tests.
	{OS: "linux", Tags: "halvo_root,halvo_restic", Arch: "arm64"},
	// Development on macOS.
	{OS: "darwin"},
}

// vet compiles every set, also after one that failed.
func vet() error {
	var failed []string
	for _, s := range vetSets {
		args := []string{"vet", "./..."}
		if s.Tags != "" {
			args = []string{"vet", "-tags", s.Tags, "./..."}
		}
		fmt.Printf("+ GOOS=%s GOARCH=%s go %s\n", s.OS, s.arch(), strings.Join(args, " "))
		c, err := command("go", args...)
		if err != nil {
			return err
		}
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		c.Env = append(os.Environ(), "GOOS="+s.OS, "GOARCH="+s.arch())
		if err := c.Run(); err != nil {
			failed = append(failed, fmt.Sprintf("GOOS=%s, GOARCH=%s, tags %q: %v", s.OS, s.arch(), s.Tags, err))
		}
	}
	if len(failed) > 0 {
		return errors.New("go vet failed:\n" + strings.Join(failed, "\n"))
	}
	return nil
}
