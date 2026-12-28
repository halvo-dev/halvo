package backups

import (
	"context"
	"math"
	"os/exec"
	"time"

	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SharedRunner delegates every subprocess to the verified shared runner. The
// panel can start without targets; verification happens before every operation.
// VerifyRuntime additionally verifies configured installations at startup.
type SharedRunner struct{ BinaryPath string }

func (r SharedRunner) call(fn func(*restic.Runner) error) error {
	unpin := pinRunnerThread()
	defer unpin()
	runner, err := restic.New(restic.Config{BinaryPath: r.BinaryPath, Timeout: 48 * time.Hour, Command: func(ctx context.Context, path string, args ...string) *exec.Cmd {
		// Verification must read the backend, including metadata packs, even when
		// an earlier invocation could have cached their pre-corruption contents.
		return parentBoundCommand(ctx, path, append([]string{"--no-cache"}, args...)...)
	}})
	if err != nil {
		return err
	}
	return fn(runner)
}
func sharedRepo(r Repo) restic.Repo {
	return restic.Repo{Location: r.Location, User: r.User, Pass: r.Pass, Password: r.Password, CACert: r.CACert, Proxy: r.Proxy.Reveal(), S3AccessKey: r.S3AccessKey, S3SecretKey: r.S3SecretKey, S3Region: r.S3Region, S3BucketLookup: r.S3BucketLookup}
}
func (r SharedRunner) Init(c context.Context, p Repo) error {
	return r.call(func(s *restic.Runner) error { return s.Init(c, sharedRepo(p)) })
}
func (r SharedRunner) KeyAdd(c context.Context, p Repo, k secret.Secret, m string) (id string, err error) {
	err = r.call(func(s *restic.Runner) error { var e error; id, e = s.KeyAdd(c, sharedRepo(p), k, m); return e })
	return
}
func (r SharedRunner) KeyList(c context.Context, p Repo) (keys []Key, err error) {
	err = r.call(func(s *restic.Runner) error {
		ks, e := s.KeyList(c, sharedRepo(p))
		for _, k := range ks {
			keys = append(keys, Key{ID: k.ID, Host: k.Host, User: k.User, Current: k.Current})
		}
		return e
	})
	return
}
func (r SharedRunner) KeyRemove(c context.Context, p Repo, id string) error {
	return r.call(func(s *restic.Runner) error { return s.KeyRemove(c, sharedRepo(p), id) })
}
func (r SharedRunner) Forget(c context.Context, p Repo, ids []string) error {
	return r.call(func(s *restic.Runner) error { return s.Forget(c, sharedRepo(p), ids) })
}
func (r SharedRunner) Prune(c context.Context, p Repo) error {
	return r.call(func(s *restic.Runner) error { return s.Prune(c, sharedRepo(p)) })
}
func (r SharedRunner) Unlock(c context.Context, p Repo) error {
	return r.call(func(s *restic.Runner) error { return s.Unlock(c, sharedRepo(p)) })
}
func (r SharedRunner) Check(c context.Context, p Repo, subset string) error {
	return r.call(func(s *restic.Runner) error { return s.Check(c, sharedRepo(p), subset) })
}
func (r SharedRunner) DuplicateBlobs(c context.Context, p Repo) (duplicate bool, err error) {
	err = r.call(func(s *restic.Runner) error { var e error; duplicate, e = s.DuplicateBlobs(c, sharedRepo(p)); return e })
	return
}
func (r SharedRunner) ListSnapshotIDs(c context.Context, p Repo, fn func(string) error) error {
	return r.call(func(s *restic.Runner) error { return s.ListSnapshotIDs(c, sharedRepo(p), fn) })
}
func (r SharedRunner) CatSnapshot(c context.Context, p Repo, id string) (out Snapshot, err error) {
	err = r.call(func(s *restic.Runner) error {
		v, e := s.CatSnapshot(c, sharedRepo(p), id)
		out = Snapshot{ID: v.ID, Tree: v.Tree, Time: v.Time, Tags: v.Tags}
		return e
	})
	return
}
func (r SharedRunner) DamagedSnapshots(c context.Context, p Repo) (damaged []string, err error) {
	err = r.call(func(s *restic.Runner) error { var e error; damaged, e = s.DamagedSnapshots(c, sharedRepo(p)); return e })
	return
}
func (r SharedRunner) VerifySample(c context.Context, p Repo, id string) error {
	return r.call(func(s *restic.Runner) error {
		_, e := s.VerifySample(c, sharedRepo(p), id, restic.SampleSelection{MaxFiles: 64, MaxBytes: 256 << 20})
		return e
	})
}
func (r SharedRunner) RawStats(c context.Context, p Repo) (size int64, err error) {
	err = r.call(func(s *restic.Runner) error {
		v, e := s.Stats(c, sharedRepo(p), "", restic.StatsRawData)
		if e != nil {
			return e
		}
		if v.TotalBytes > math.MaxInt64 {
			return unavailable()
		}
		size = int64(v.TotalBytes)
		return nil
	})
	return
}
