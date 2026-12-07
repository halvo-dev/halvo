// Command fixture writes with the starting commit's daemon store and reads
// with the candidate's store, exercising the actual startup schema upgrade.
// Keep this helper source-compatible with the earliest confirmed start point.
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
)

const serverID = "srv_00000000000000000000000001"

// Only fields already present in M1: the identical source is compiled
// against every historical descriptor and the candidate descriptor.
func fixtureSpec() *daemonv1.ServerSpec {
	return &daemonv1.ServerSpec{
		ServerId: serverID, Generation: 1, Image: "halvo-test-server:dev",
		StartupArgv: []string{"/halvo-test-server"}, Environment: map[string]string{"UPGRADE_FIXTURE": "preserved"},
		Limits:             &daemonv1.ServerLimits{MemoryBytes: 128 << 20, CpuPercent: 100, DiskBytes: 256 << 20, Pids: 256},
		Stop:               &daemonv1.StopMethod{Method: &daemonv1.StopMethod_Signal{Signal: daemonv1.StopSignal_STOP_SIGNAL_SIGTERM}},
		StopTimeoutSeconds: 30, StartedPattern: "ready", StartupTimeoutSeconds: 60,
	}
}

func run() error {
	if len(os.Args) != 3 || (os.Args[1] != "write" && os.Args[1] != "read") {
		return fmt.Errorf("usage: fixture write|read STATE")
	}
	ctx := context.Background()
	db, err := store.Open(ctx, os.Args[2], 1)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	root, err := os.OpenRoot(os.Args[2])
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	const path = "servers/" + serverID + "/data"
	if os.Args[1] == "write" {
		if err := root.MkdirAll(path, 0o700); err != nil {
			return err
		}
		file, err := root.OpenFile(path+"/server.properties", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = io.WriteString(file, "motd=Upgrade fixture\n")
		closeErr := file.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		spec, err := proto.Marshal(fixtureSpec())
		if err != nil {
			return err
		}
		return db.Commit(ctx, &store.Server{ID: serverID, Spec: spec, State: daemonv1.ServerState_SERVER_STATE_OFFLINE}, nil, nil)
	}
	servers, err := db.Servers(ctx)
	if err != nil {
		return err
	}
	if len(servers) != 1 || servers[0].ID != serverID || servers[0].State != daemonv1.ServerState_SERVER_STATE_OFFLINE {
		return fmt.Errorf("daemon server record changed: %+v", servers)
	}
	spec, err := servers[0].ServerSpec()
	if err != nil {
		return fmt.Errorf("daemon spec: %w", err)
	}
	if !proto.Equal(spec, fixtureSpec()) {
		return fmt.Errorf("daemon spec changed")
	}
	file, err := root.Open(path + "/server.properties")
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, 1024))
	if err != nil {
		return fmt.Errorf("daemon data: %w", err)
	}
	if string(data) != "motd=Upgrade fixture\n" {
		return fmt.Errorf("daemon data changed")
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
