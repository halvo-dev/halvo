//go:build unix

package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestCommandCancellationUsesAnIsolatedGroup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	input, keepOpen, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close(); _ = keepOpen.Close() }()
	// Resolve the running executable rather than trusting a spoofable argv[0].
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "go")
	cmd.Path = self
	cmd.Args = []string{self, "-test.run=^TestReleasecheckProcessHelper$"}
	cmd.Env = append(os.Environ(), "HALVO_RELEASECHECK_PROCESS_HELPER=1")
	cmd.Stdin = input
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	configureProcess(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	ready, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || ready != "ready\n" {
		t.Fatalf("helper readiness %q: %v", ready, err)
	}
	group, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil || group != cmd.Process.Pid {
		t.Fatalf("isolated group = %d, pid %d: %v", group, cmd.Process.Pid, err)
	}
	cancel()
	if err := cmd.Wait(); err == nil {
		t.Fatal("canceled gate succeeded")
	}
}

func TestReleasecheckProcessHelper(t *testing.T) {
	if os.Getenv("HALVO_RELEASECHECK_PROCESS_HELPER") != "1" {
		return
	}
	fmt.Println("ready")
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}
