package platform

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Maintenance retention (SPEC-0014 D24).
const (
	// MaintenanceRetention is the age after which final file-operation
	// journals and stale operation temp files are removed.
	MaintenanceRetention = 24 * time.Hour
	// TempSweepInterval is the running daemon's temp-file sweep.
	TempSweepInterval = time.Hour
)

// Maintenance runs halvod maintenance image-prune [--dry-run] | cleanup
// (SPEC-0014 D24, D64). It runs next to the running daemon from a shell,
// so it touches only Docker and the daemon store, never a server root (the
// disk ledger and the recovery manifest belong to the running halvod,
// whose hourly sweep removes stale temp files). Each run records its
// node:maintenance.* event with counts only in the daemon store; the
// running daemon delivers it on its Connect stream.
func Maintenance(ctx context.Context, c config.Config, w io.Writer) int {
	state, _, err := enroll.Load(c.StateDir)
	if err != nil {
		_, _ = fmt.Fprintln(w, "halvod maintenance: the node is not enrolled:", err)
		return 1
	}
	policy, err := runtime.NewPolicy(c.Images, c.ImagePrefixes)
	if err != nil {
		_, _ = fmt.Fprintln(w, "halvod maintenance:", err)
		return 1
	}
	rt, err := docker.New(ctx, docker.Config{UID: c.UID, GID: c.GID, Policy: policy, LogMaxSize: c.LogMaxSize, LogMaxFile: c.LogMaxFile})
	if err != nil {
		_, _ = fmt.Fprintln(w, "halvod maintenance:", err)
		return 1
	}
	defer func() { _ = rt.Close() }()
	db, err := store.Open(ctx, c.StateDir, state.Epoch)
	if err != nil {
		_, _ = fmt.Fprintln(w, "halvod maintenance: the daemon store cannot be opened:", err)
		return 1
	}
	defer func() { _ = db.Close() }()
	recorder := &activity.Recorder{Sink: db, Logger: slog.Default()}
	switch c.Maintenance {
	case "image-prune":
		removed, reclaimed, names, err := imagePrune(ctx, rt, policy.Images, db, c.DryRun)
		for _, name := range names {
			_, _ = fmt.Fprintln(w, name)
		}
		if err != nil {
			_, _ = fmt.Fprintln(w, "halvod maintenance image-prune:", err)
			return 1
		}
		verb := "removed"
		if c.DryRun {
			verb = "would remove"
		}
		_, _ = fmt.Fprintf(w, "%s %d images (%d bytes)\n", verb, removed, reclaimed)
		ev, e := activity.ImagePrune(time.Now(), removed, reclaimed, c.DryRun)
		recorder.Maintenance(ctx, ev, e)
	case "cleanup":
		containers, journals, err := cleanup(ctx, rt, db, time.Now())
		if err != nil {
			_, _ = fmt.Fprintln(w, "halvod maintenance cleanup:", err)
			return 1
		}
		_, _ = fmt.Fprintf(w, "removed %d install containers and %d file operation journals\n", containers, journals)
		// temp_files is 0: temp files are the running daemon's sweep
		// (never counted from outside the process).
		ev, e := activity.Cleanup(time.Now(), containers, journals, 0)
		recorder.Maintenance(ctx, ev, e)
	}
	return 0
}

// pruneRuntime is the Docker side of image-prune.
type pruneRuntime interface {
	Images(ctx context.Context) ([]docker.Image, error)
	UsedImages(ctx context.Context) (map[string]bool, error)
	RemoveImage(ctx context.Context, id string) error
}

// imagePrune removes the images Halvo pulled that nothing uses: every tag
// matches an --allowed-image-prefix (a pullable image), none is an exact
// --allowed-image (local-only images are the operator's), no container on
// the host uses it and no server spec or installer names it by a tag or a
// digest. Untagged images and images of other software are never touched.
// A stored spec that cannot be read ends the prune: which images its server
// uses is unknown then.
func imagePrune(ctx context.Context, rt pruneRuntime, set *image.Set, db *store.Store, dryRun bool) (int64, int64, []string, error) {
	images, err := rt.Images(ctx)
	if err != nil {
		return 0, 0, nil, err
	}
	used, err := rt.UsedImages(ctx)
	if err != nil {
		return 0, 0, nil, err
	}
	named, err := specImages(ctx, db)
	if err != nil {
		return 0, 0, nil, err
	}
	var removed, reclaimed int64
	var names []string
	for _, img := range images {
		if used[img.ID] || !prunable(img, set, named) {
			continue
		}
		if !dryRun {
			if err = rt.RemoveImage(ctx, img.ID); err != nil {
				names = append(names, "kept "+strings.Join(img.Tags, ", ")+": "+err.Error())
				continue
			}
		}
		removed++
		reclaimed += max(img.Size, 0)
		names = append(names, strings.Join(img.Tags, ", "))
	}
	return removed, reclaimed, names, nil
}

func prunable(img docker.Image, set *image.Set, named imageNames) bool {
	if len(img.Tags) == 0 {
		return false
	}
	for _, tag := range img.Tags {
		if ref, decision := set.Decide(tag); decision != image.Pullable || named.has(ref) {
			return false
		}
	}
	for _, digest := range img.Digests {
		if ref, err := image.Parse(digest); err != nil || named.has(ref) {
			return false
		}
	}
	return true
}

// imageNames are references in use: repository:tag and the bare digest,
// which names the same content in every repository.
type imageNames map[string]bool

func (n imageNames) add(ref string) error {
	r, err := image.Parse(ref)
	if err != nil {
		return err
	}
	if r.Digest != "" {
		// The digest decides what runs; the tag beside it is only a label,
		// but the image may carry it, so it counts as well.
		n[r.Digest] = true
	}
	if r.Tag != "" {
		n[r.Name()+":"+r.Tag] = true
	}
	return nil
}

func (n imageNames) has(r image.Reference) bool {
	return r.Digest != "" && n[r.Digest] || r.Tag != "" && n[r.Name()+":"+r.Tag]
}

// specImages are the server and installer images of every journaled spec.
func specImages(ctx context.Context, db *store.Store) (imageNames, error) {
	servers, err := db.Servers(ctx)
	if err != nil {
		return nil, err
	}
	out := imageNames{}
	for _, s := range servers {
		if len(s.Spec) == 0 {
			continue
		}
		spec, err := s.ServerSpec()
		if err != nil {
			return nil, fmt.Errorf("the stored spec of server %s cannot be read, so the images it uses are unknown: %w", s.ID, err)
		}
		for _, ref := range []string{spec.GetImage(), spec.GetInstall().GetImage()} {
			if ref == "" {
				continue
			}
			if err = out.add(ref); err != nil {
				return nil, fmt.Errorf("the stored spec of server %s names an image that cannot be read: %w", s.ID, err)
			}
		}
	}
	return out, nil
}

// cleanupRuntime is the Docker side of cleanup.
type cleanupRuntime interface {
	ListTasks(ctx context.Context) ([]runtime.TaskState, error)
	InspectTask(ctx context.Context, name string) (*runtime.TaskState, error)
	RemoveTask(ctx context.Context, id string) error
}

// MinTaskAge is the age below which cleanup never removes an installer
// container: the running halvod journals an install command before it
// creates the container, but a container created in the moment between the
// CLI's two reads would otherwise look orphaned (review L3).
const MinTaskAge = 10 * time.Minute

// cleanup removes installer and fixup containers that are not running,
// older than MinTaskAge and belong to no open install command, and the
// journals of final file operations older than MaintenanceRetention. The
// containers are listed before the commands are read, so a command
// journaled meanwhile is seen.
func cleanup(ctx context.Context, rt cleanupRuntime, db *store.Store, now time.Time) (int64, int64, error) {
	tasks, err := rt.ListTasks(ctx)
	if err != nil {
		return 0, 0, err
	}
	commands, err := db.Commands(ctx, now, 1_000_000)
	if err != nil {
		return 0, 0, err
	}
	open := map[string]bool{}
	for _, c := range commands {
		if c.Action == "install" && c.Phase != "done" {
			open[c.ID] = true
		}
	}
	var containers int64
	for _, t := range tasks {
		command := taskCommand(t.Name)
		if command == "" || open[command] {
			continue
		}
		st, err := rt.InspectTask(ctx, t.Name)
		if err != nil || st == nil || st.Status == runtime.TaskRunning || st.Status == runtime.TaskUnknown {
			continue
		}
		if st.Created.IsZero() || now.Sub(st.Created) < MinTaskAge {
			continue
		}
		if err = rt.RemoveTask(ctx, st.ID); err != nil {
			return containers, 0, err
		}
		containers++
	}
	journals, err := db.DeleteFinalFileOperations(ctx, now.Add(-MaintenanceRetention))
	if err != nil {
		return containers, 0, err
	}
	return containers, journals, nil
}

// taskCommand is the command ID in an installer (halvo-<server>-install-
// <command>) or fixup (halvo-<server>-fixup-<command>-<n>) name, or "".
func taskCommand(name string) string {
	rest, ok := strings.CutPrefix(name, "halvo-")
	if !ok || len(rest) < 31 || !ids.Valid(ids.Server, rest[:30]) || rest[30] != '-' {
		return ""
	}
	rest = rest[31:]
	var command string
	switch {
	case strings.HasPrefix(rest, "install-"):
		command = strings.TrimPrefix(rest, "install-")
	case strings.HasPrefix(rest, "fixup-"):
		fixup := strings.TrimPrefix(rest, "fixup-")
		if i := strings.LastIndexByte(fixup, '-'); i > 0 {
			command = fixup[:i]
		}
	}
	if !ids.Valid(ids.Command, command) {
		return ""
	}
	return command
}

// tempSweeper is the running daemon's part of cleanup (SPEC-0014 D24):
// every TempSweepInterval it removes the recovery-area entries of final
// file operations older than MaintenanceRetention through the root
// registry, and records node:maintenance.cleanup with temp_files when it
// removed any.
type tempSweeper struct {
	manifest interface {
		StaleOperationTemps(ctx context.Context, before time.Time) ([]fs.TempRecord, error)
	}
	roots interface {
		Acquire(ctx context.Context, serverID string) (*fs.Root, func(), error)
	}
	recorder *activity.Recorder
	logger   *slog.Logger
}

func (s *tempSweeper) run(ctx context.Context) {
	t := time.NewTicker(TempSweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweep(ctx, time.Now())
		}
	}
}

// sweep runs one pass and returns how many entries it removed.
func (s *tempSweeper) sweep(ctx context.Context, now time.Time) int64 {
	records, err := s.manifest.StaleOperationTemps(ctx, now.Add(-MaintenanceRetention))
	if err != nil {
		s.logger.Warn("temp file sweep failed", "error", err.Error())
		return 0
	}
	var removed int64
	byRoot := map[string][]fs.TempRecord{}
	for _, rec := range records {
		byRoot[rec.RootID] = append(byRoot[rec.RootID], rec)
	}
	for id, recs := range byRoot {
		root, release, err := s.roots.Acquire(ctx, id)
		if err != nil {
			continue // a server not ready keeps its records for a later sweep
		}
		for _, rec := range recs {
			step, cancel := context.WithTimeout(ctx, 30*time.Second)
			done, err := root.RemoveRecovery(step, rec)
			cancel()
			if err != nil {
				s.logger.Warn("stale temp file not removed", "server_id", id, "error", err.Error())
				continue
			}
			if done {
				removed++
			}
		}
		release()
	}
	if removed > 0 {
		ev, e := activity.Cleanup(now, 0, 0, removed)
		s.recorder.Maintenance(ctx, ev, e)
	}
	return removed
}
