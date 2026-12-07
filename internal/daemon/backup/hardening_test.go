package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type refusingGroups struct{ *fakeGroups }

func (*refusingGroups) Open(context.Context, string) (*os.File, error) {
	return nil, errors.New("cgroup unavailable")
}

func TestPreStartFailuresReturnTerminalWithoutDaemonFailure(t *testing.T) {
	for _, path := range []string{"descriptor", "scan-canceled", "metadata", "cgroup"} {
		t.Run(path, func(t *testing.T) {
			f := newFixture(t)
			c, b := f.attempt(t)
			root := backupRoot(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := "backup_failed"
			switch path {
			case "descriptor":
				if err := root.Close(context.Background()); err != nil {
					t.Fatal(err)
				}
			case "scan-canceled":
				f.s.o.Hook = func(point string) error {
					if point == "before:disk-usage" {
						cancel()
					}
					return nil
				}
				want = "operation_canceled"
			case "metadata":
				t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
			case "cgroup":
				f.s.o.Groups = &refusingGroups{f.g}
				want = "host_requirement_failed"
			}
			result, err := f.s.Execute(ctx, c, b, root)
			if err != nil || result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || result.GetErrorCode() != want || result.GetBackup().GetReceipt() != nil {
				t.Fatalf("must remain a local receipt-less refusal: %v %v", result, err)
			}
			if f.s.ctx.Err() != nil {
				t.Fatal("failure stopped service")
			}
			row, err := f.db.Command(t.Context(), c.ID)
			if err != nil || row.Phase != "reporting" || len(row.Backup.Result) == 0 {
				t.Fatal("terminal result not journaled", row, err)
			}
			events, err := f.db.OperationEvents(t.Context(), 0, 128)
			if err != nil || len(events) != 1 || !events[0].GetLease().GetProcessEnded() {
				t.Fatal(events, err)
			}
		})
	}
}

func TestAttackIgnoreCannotExpandCredentialEnvironment(t *testing.T) {
	t.Setenv("RESTIC_REST_PASSWORD", "public-oracle-fixture")
	for _, pattern := range []string{"[${RESTIC_REST_PASSWORD}]", "$AWS_SECRET_ACCESS_KEY", "literal$dollar", "${UNSET}"} {
		for _, fromFile := range []bool{false, true} {
			var request []string
			var file []byte
			if fromFile {
				file = []byte(pattern)
			} else {
				request = []string{pattern}
			}
			translated, err := TranslateIgnore(request, file)
			if err != nil {
				t.Fatal(err)
			}
			expanded := os.Expand(string(translated), func(name string) string {
				if name == "$" {
					return "$"
				}
				return os.Getenv(name)
			})
			if !strings.Contains(expanded, pattern) || strings.Contains(expanded, "public-oracle-fixture") {
				t.Fatalf("exclude expanded credentials: %q", expanded)
			}
		}
	}
	translated, err := TranslateIgnore([]string{"*.log"}, []byte("world/cache/*"))
	if err != nil || strings.ContainsRune(string(translated), '$') {
		t.Fatal(string(translated), err)
	}
}

func TestLocalWriterWaitsInsteadOfRefusingOtherServers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.s.localWriter <- struct{}{}
		c, b := f.attempt(t)
		root := backupRoot(t)
		var wg sync.WaitGroup
		wg.Go(func() {
			result, err := f.s.Execute(t.Context(), c, b, root)
			if err != nil || result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
				t.Error(result, err)
			}
		})
		synctest.Wait()
		if f.r.backups != 0 {
			t.Fatal("writer did not wait")
		}
		<-f.s.localWriter
		wg.Wait()
	})
}

func TestCloseRefusesLateManagementAndJoinsQueuedBackup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.s.localWriter <- struct{}{}
		c, b := f.attempt(t)
		root := backupRoot(t)
		var wg sync.WaitGroup
		wg.Go(func() {
			result, err := f.s.Execute(t.Context(), c, b, root)
			if err != nil || result.GetErrorCode() != "operation_canceled" {
				t.Error(result, err)
			}
		})
		synctest.Wait()
		f.s.Close()
		wg.Wait()
		command := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_InitRepository{InitRepository: &daemonv1.InitRepository{Repository: f.repo}}}
		if _, err := f.s.Submit(t.Context(), command); runtime.Code(err) != "operation_canceled" {
			t.Fatal("late worker accepted", err)
		}
	})
}
