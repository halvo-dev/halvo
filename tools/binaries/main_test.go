package main

import (
	"os"
	"testing"
)

func TestFetchCLIRejectsInvalidArguments(t *testing.T) {
	original := os.Args
	defer func() { os.Args = original }()
	for _, args := range [][]string{{"binaries"}, {"binaries", "other"}, {"binaries", "fetch", "unexpected"}, {"binaries", "fetch", "-platform", "windows/amd64"}} {
		os.Args = args
		if run() == nil {
			t.Fatal(args)
		}
	}
}
