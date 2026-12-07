package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func prepareDownload(t *testing.T, f *fixture, server string, seconds uint32, options ...func(*daemonv1.PrepareBackupDownload)) *daemonv1.Command {
	t.Helper()
	b := &daemonv1.PrepareBackupDownload{ServerId: server, DownloadId: ids.New(ids.BackupDownload), BackupId: ids.New(ids.Backup), SnapshotId: strings.Repeat("c", 64), Repository: f.repo, ExpiresAt: timestamppb.New(time.Now().Add(10 * time.Minute)), TokenJti: strings.TrimPrefix(ids.New(ids.Command), "cmd_")[:22], Lease: &daemonv1.RepositoryLease{LeaseId: ids.New(ids.RepositoryLease), DurationSeconds: seconds}, DownloadLimitKib: 17}
	for _, option := range options {
		option(b)
	}
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_PrepareBackupDownload{PrepareBackupDownload: b}}
	if report, err := f.s.PrepareDownload(t.Context(), c); err != nil || report.GetCommandResult().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(report, err)
	}
	return c
}

func TestDownloadStreamsGzipAndJournalsAtomicOutcome(t *testing.T) {
	f := newFixture(t)
	payload := restoreTar(t, "world/level.dat", "snapshot bytes")
	f.s.o.Factory = func(m Mounts, _ *os.File) (Runner, func(), error) {
		if m.Data != nil || m.Meta != nil || m.DownloadLimitKiB != 17 {
			t.Error("unexpected download sandbox mounts/limit", m)
		}
		return &dumpRunner{fakeRunner: f.r, tar: payload}, func() {}, nil
	}
	c := prepareDownload(t, f, ids.New(ids.Server), 3600)
	b := c.GetPrepareBackupDownload()
	var out bytes.Buffer
	if err := f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, &out, func(name string) {
		if !strings.HasSuffix(name, ".tar.gz") || strings.ContainsAny(name, "\r\n/\\") {
			t.Error(name)
		}
	}, func() {}); err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(out.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(gz)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatal("snapshot differs", err)
	}
	_ = gz.Close()
	events, err := f.db.OperationEvents(t.Context(), 0, 128)
	length := out.Len()
	if length < 0 || length == 0 {
		t.Fatal("empty archive")
	}
	if err != nil || len(events) != 3 || events[0].GetLease().GetKind() != daemonv1.LeaseEventKind_LEASE_EVENT_KIND_STARTED || !events[1].GetDownload().GetCompleted() || strconv.FormatUint(events[1].GetDownload().GetBytes(), 10) != strconv.Itoa(length) || !events[2].GetLease().GetProcessEnded() {
		t.Fatal(events, err)
	}
	if events[1].GetDownload().GetDownloadId() != b.DownloadId || events[2].GetLease().GetAttemptId() != b.DownloadId {
		t.Fatal(events)
	}
	persisted, err := f.db.Command(t.Context(), c.CommandId)
	raw, marshalErr := json.Marshal(persisted)
	if err != nil || marshalErr != nil || bytes.Contains(raw, []byte(f.repo.Password)) || bytes.Contains(raw, []byte(b.TokenJti)) || !persisted.Backup.Fenced {
		t.Fatal("credentials leaked or terminal proof missing", err, marshalErr)
	}
	if err = f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) { t.Error("replayed grant admitted") }, func() {}); runtime.Code(err) != "not_found" {
		t.Fatal(err)
	}
	if err = f.db.AckOperation(t.Context(), 2, 3); err == nil {
		t.Fatal("stale epoch removed current events")
	}
	again, err := f.db.OperationEvents(t.Context(), 0, 128)
	if err != nil || len(again) != 3 || !proto.Equal(again[1], events[1]) {
		t.Fatal("unacked outcome lost", err)
	}
	if err = f.db.AckOperation(t.Context(), 1, 3); err != nil {
		t.Fatal(err)
	}
	if again, err = f.db.OperationEvents(t.Context(), 0, 128); err != nil || len(again) != 0 {
		t.Fatal(again, err)
	}
}

func TestAttackDownloadGrantIdentityAndValidation(t *testing.T) {
	f := newFixture(t)
	c := prepareDownload(t, f, ids.New(ids.Server), 3600)
	b := c.GetPrepareBackupDownload()
	for _, p := range [][3]string{{ids.New(ids.Server), b.BackupId, b.TokenJti}, {b.ServerId, ids.New(ids.Backup), b.TokenJti}, {b.ServerId, b.BackupId, "foreign-token-id"}} {
		if err := f.s.Download(t.Context(), p[0], p[1], p[2], io.Discard, func(string) { t.Error("foreign grant admitted") }, func() {}); runtime.Code(err) != "not_found" {
			t.Fatal(err)
		}
	}
	for _, mutate := range []func(*daemonv1.PrepareBackupDownload){func(b *daemonv1.PrepareBackupDownload) { b.TokenJti = "bad" }, func(b *daemonv1.PrepareBackupDownload) { b.Lease = nil }, func(b *daemonv1.PrepareBackupDownload) { b.Lease.DurationSeconds = 54*3600 + 1 }, func(b *daemonv1.PrepareBackupDownload) { b.SnapshotId = "--host-path" }, func(b *daemonv1.PrepareBackupDownload) { b.ExpiresAt = nil }, func(b *daemonv1.PrepareBackupDownload) { b.Repository.Password = "" }} {
		copy := proto.Clone(c).(*daemonv1.Command)
		mutate(copy.GetPrepareBackupDownload())
		if _, _, _, err := Validate(copy); err == nil {
			t.Fatal("invalid prepare accepted")
		}
	}
}

type stalledDownloadRunner struct {
	*fakeRunner
	entered chan struct{}
}

func (r *stalledDownloadRunner) Dump(ctx context.Context, _ restic.Repo, _, _ string, w io.Writer) error {
	if r.entered != nil {
		r.entered <- struct{}{}
	}
	if _, err := w.Write([]byte("first bytes")); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

type stalledDownloadWriter struct{ done <-chan struct{} }

func (w stalledDownloadWriter) Write([]byte) (int, error) { <-w.done; return 0, io.ErrClosedPipe }

func TestDownloadLeaseDeadlineUnblocksSlowWriterAndRenews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) {
			return &stalledDownloadRunner{fakeRunner: f.r}, func() {}, nil
		}
		c := prepareDownload(t, f, ids.New(ids.Server), 121)
		b := c.GetPrepareBackupDownload()
		aborted := make(chan struct{})
		var once sync.Once
		done := make(chan error, 1)
		go func() {
			done <- f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, stalledDownloadWriter{aborted}, func(string) {}, func() { once.Do(func() { close(aborted) }) })
		}()
		synctest.Sleep(122 * time.Second)
		if err := <-done; err == nil {
			t.Fatal("deadline stream succeeded")
		}
		events, err := f.db.OperationEvents(t.Context(), 0, 128)
		if err != nil {
			t.Fatal(err)
		}
		renewed, killed := false, false
		for _, e := range events {
			l := e.GetLease()
			renewed = renewed || l.GetKind() == daemonv1.LeaseEventKind_LEASE_EVENT_KIND_RENEWED
			killed = killed || l.GetKind() == daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE && l.GetProcessEnded()
			if l != nil && !l.Deadline.AsTime().Equal(events[0].GetLease().Deadline.AsTime()) {
				t.Fatal("renewal moved deadline")
			}
		}
		if !renewed || !killed {
			t.Fatal(events)
		}
	})
}

func TestDownloadPreparedGrantExpiryAndRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		c := prepareDownload(t, f, ids.New(ids.Server), 3600)
		b := c.GetPrepareBackupDownload()
		synctest.Sleep(10*time.Minute + 4*time.Second)
		f.s.mu.Lock()
		remaining := len(f.s.downloads)
		f.s.mu.Unlock()
		if remaining != 1 {
			t.Fatal("grant dropped before leeway", remaining)
		}
		synctest.Sleep(2 * time.Second)
		if err := f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) { t.Error("expired") }, func() {}); runtime.Code(err) != "not_found" {
			t.Fatal(err)
		}
		old, err := f.db.Command(t.Context(), c.CommandId)
		if err != nil || !old.Backup.Fenced {
			t.Fatal(old, err)
		}
	})
	f := newFixture(t)
	c := prepareDownload(t, f, ids.New(ids.Server), 3600)
	f.s.Close()
	// Emulate a daemon lost before the terminal transaction: the already
	// acknowledged Prepare remains DONE, but its lease is still unfenced.
	old, err := f.db.Command(t.Context(), c.CommandId)
	if err != nil {
		t.Fatal(err)
	}
	old.Backup.Fenced = false
	if err = f.db.CommitOperation(t.Context(), old, nil); err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), f.s.o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	b := c.GetPrepareBackupDownload()
	if err = s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) { t.Error("grant survived restart") }, func() {}); runtime.Code(err) != "not_found" {
		t.Fatal(err)
	}
	old, err = f.db.Command(t.Context(), c.CommandId)
	if err != nil || !old.Backup.Fenced || old.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal("restart lost prepare receipt or fencing", old, err)
	}
	events, err := f.db.OperationEvents(t.Context(), 0, 128)
	if err != nil || events[len(events)-2].GetDownload().GetErrorCode() != "backup_interrupted" {
		t.Fatal(events, err)
	}
}

func TestDownloadConcurrencyAndDeletionJoin(t *testing.T) {
	f := newFixture(t)
	entered := make(chan struct{}, 4)
	f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) {
		return &stalledDownloadRunner{fakeRunner: f.r, entered: entered}, func() {}, nil
	}
	server := ids.New(ids.Server)
	var bs []*daemonv1.PrepareBackupDownload
	for i := 0; i < 5; i++ {
		id := server
		if i >= 3 {
			id = ids.New(ids.Server)
		}
		bs = append(bs, prepareDownload(t, f, id, 3600).GetPrepareBackupDownload())
	}
	done := make(chan error, 4)
	start := func(b *daemonv1.PrepareBackupDownload) {
		go func() {
			done <- f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) {}, func() {})
		}()
		<-entered
	}
	start(bs[0])
	start(bs[1])
	if err := f.s.Download(t.Context(), server, bs[2].BackupId, bs[2].TokenJti, io.Discard, func(string) { t.Error("third server stream") }, func() {}); runtime.Code(err) != "rate_limited" {
		t.Fatal(err)
	}
	start(bs[3])
	start(bs[4])
	b6 := prepareDownload(t, f, ids.New(ids.Server), 3600).GetPrepareBackupDownload()
	if err := f.s.Download(t.Context(), b6.ServerId, b6.BackupId, b6.TokenJti, io.Discard, func(string) { t.Error("fifth node stream") }, func() {}); runtime.Code(err) != "rate_limited" {
		t.Fatal(err)
	}
	for _, id := range []string{server, bs[3].ServerId, bs[4].ServerId, b6.ServerId} {
		if err := f.s.CancelDownloads(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 4; i++ {
		if err := <-done; err == nil {
			t.Fatal("deleted stream succeeded")
		}
	}
	if _, err := f.s.PrepareDownload(t.Context(), &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_PrepareBackupDownload{PrepareBackupDownload: bs[2]}}); runtime.Code(err) != "server_deleting" {
		t.Fatal(err)
	}
}

func TestDownloadRepositoryFailureLeavesTruncatedGzipAndFailure(t *testing.T) {
	f := newFixture(t)
	f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) {
		return &dumpRunner{fakeRunner: f.r, err: errors.New("repository unavailable")}, func() {}, nil
	}
	b := prepareDownload(t, f, ids.New(ids.Server), 3600).GetPrepareBackupDownload()
	var out bytes.Buffer
	if err := f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, &out, func(string) {}, func() {}); err == nil {
		t.Fatal("repository failure succeeded")
	}
	if _, err := gzip.NewReader(&out); err == nil {
		t.Fatal("failure produced complete archive")
	}
	events, err := f.db.OperationEvents(t.Context(), 0, 128)
	if err != nil || len(events) != 3 || events[1].GetDownload().GetCompleted() || events[1].GetDownload().GetErrorCode() != "backup_failed" {
		t.Fatal(events, err)
	}
}

func TestDownloadOutlivesTokenUnderOriginalLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		entered := make(chan struct{}, 1)
		f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) {
			return &stalledDownloadRunner{fakeRunner: f.r, entered: entered}, func() {}, nil
		}
		b := prepareDownload(t, f, ids.New(ids.Server), 3600).GetPrepareBackupDownload()
		work, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- f.s.Download(work, b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) {}, func() {})
		}()
		<-entered
		synctest.Sleep(11 * time.Minute)
		select {
		case err := <-done:
			t.Fatal("token expiry ended leased stream", err)
		default:
		}
		cancel()
		if err := <-done; err == nil {
			t.Fatal("canceled stream succeeded")
		}
		events, err := f.db.OperationEvents(t.Context(), 0, 128)
		if err != nil {
			t.Fatal(err)
		}
		if events[len(events)-1].GetLease().GetKind() != daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED {
			t.Fatal(events)
		}
		for _, e := range events[:len(events)-2] {
			if e.GetDownload() != nil || e.GetLease().GetProcessEnded() {
				t.Fatal("terminal event before final pair")
			}
		}
	})
}
