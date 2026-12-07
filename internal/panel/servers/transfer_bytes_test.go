package servers_test

import (
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// The sizes of TASK-0110's two-node run: a data directory and a taken
// node-local repository.
const (
	dataBytes = 5242959
	repoBytes = 2102234
)

func (w *tw) sample(d *paneltest.Daemon, id string, side daemonv1.TransferSide, done, total uint64) {
	w.t.Helper()
	w.mustAs(d, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_TransferProgress{TransferProgress: &daemonv1.TransferProgress{
		TransferId: id, Attempt: 1, Side: side, Phase: daemonv1.TransferPhase_TRANSFER_PHASE_STREAMING, BytesDone: done, BytesTotal: total}}})
}

func (w *tw) bytes(id string) (done, total int) {
	w.t.Helper()
	return w.n(`SELECT bytes_done FROM servers.transfers WHERE id=$1`, id), w.n(`SELECT bytes_total FROM servers.transfers WHERE id=$1`, id)
}

// toStreaming drives a transfer to streaming and returns its TransferOut.
func (w *tw) toStreaming(id string) string {
	w.t.Helper()
	w.accept(w.dst, w.cmd(id, "prepare_command_id"))
	w.advance(id)
	w.wantState("claimed", id, servers.TransferClaimed)
	out := w.cmd(id, "out_command_id")
	w.accept(w.src, out)
	w.progress(w.src, id, 1, daemonv1.TransferSide_TRANSFER_SIDE_SOURCE, daemonv1.TransferPhase_TRANSFER_PHASE_STREAMING)
	w.wantState("streaming", id, servers.TransferStreaming)
	return out
}

func (w *tw) outResult(out string) {
	w.t.Helper()
	w.result(w.src, out, "", func(r *daemonv1.CommandResult) {
		r.TransferOut = &daemonv1.TransferOutOutcome{Attempt: 1, DataBytes: dataBytes, RepositoryBytes: repoBytes}
	})
}

// SPEC-0011 D30: bytes_total is the measured size of the data directory and
// the taken repository. A data-section sample that arrives after the
// TransferOut result (the target still extracting) never replaces it with
// the size of one section.
func TestTransferBytesTotalKeepsResultAfterLaterSample(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	out := w.toStreaming(id)
	w.sample(w.src, id, daemonv1.TransferSide_TRANSFER_SIDE_SOURCE, dataBytes, dataBytes)
	w.outResult(out)
	if done, total := w.bytes(id); total != dataBytes+repoBytes || done != dataBytes {
		t.Fatalf("after the result: done %d total %d, want %d / %d", done, total, dataBytes, dataBytes+repoBytes)
	}
	// The target lags behind the source: its data-section sample neither
	// lowers bytes_total nor moves bytes_done back.
	w.sample(w.dst, id, daemonv1.TransferSide_TRANSFER_SIDE_TARGET, dataBytes/2, dataBytes)
	if done, total := w.bytes(id); total != dataBytes+repoBytes || done != dataBytes {
		t.Fatalf("after a later sample: done %d total %d, want %d / %d", done, total, dataBytes, dataBytes+repoBytes)
	}
	// Even a sample with a larger total no longer changes the result's size.
	w.sample(w.dst, id, daemonv1.TransferSide_TRANSFER_SIDE_TARGET, dataBytes, dataBytes+repoBytes+1)
	if _, total := w.bytes(id); total != dataBytes+repoBytes {
		t.Fatalf("total %d after a larger sample, want %d", total, dataBytes+repoBytes)
	}
}

// Before the TransferOut result, samples only raise bytes_total; bytes_done
// is monotonic and capped at bytes_total; the result then sets the size.
func TestTransferBytesTotalSamplesBeforeResult(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	out := w.toStreaming(id) // its sample: 10 of 100
	w.sample(w.src, id, daemonv1.TransferSide_TRANSFER_SIDE_SOURCE, 1000, dataBytes)
	if done, total := w.bytes(id); total != dataBytes || done != 1000 {
		t.Fatalf("first data sample: done %d total %d", done, total)
	}
	w.sample(w.dst, id, daemonv1.TransferSide_TRANSFER_SIDE_TARGET, 500, 4096)
	if done, total := w.bytes(id); total != dataBytes || done != 1000 {
		t.Fatalf("smaller sample: done %d total %d, want 1000 / %d", done, total, dataBytes)
	}
	w.sample(w.src, id, daemonv1.TransferSide_TRANSFER_SIDE_SOURCE, dataBytes+50, 0)
	if done, total := w.bytes(id); total != dataBytes || done != dataBytes {
		t.Fatalf("overshooting sample: done %d total %d, want bytes_done capped at %d", done, total, dataBytes)
	}
	w.outResult(out)
	w.sample(w.dst, id, daemonv1.TransferSide_TRANSFER_SIDE_TARGET, dataBytes, dataBytes)
	if done, total := w.bytes(id); total != dataBytes+repoBytes || done != dataBytes {
		t.Fatalf("after the result: done %d total %d, want %d / %d", done, total, dataBytes, dataBytes+repoBytes)
	}
}
