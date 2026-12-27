package restic

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/secret"
)

const fixturePassword = "public-test-password-not-a-secret"

var fixtureRepo = Repo{Location: "/repo", Password: secret.New(fixturePassword)}
var fixtureID = strings.Repeat("a", 64)
var fixtureTree = strings.Repeat("b", 64)

const fixtureAttempt = "halvo:attempt=bat_01m834d12we2e8b2v8d8353hcz"
const fixtureMarker = "halvo-rot-rot_01m834d12we2e8b2v8d8353hcz"

func TestResticChild(t *testing.T) {
	i := slices.Index(os.Args, "--restic-child")
	if i < 0 {
		return
	}
	password := os.NewFile(3, "password")
	b, e := io.ReadAll(password)
	if e != nil || string(b) != fixturePassword+"\n" || os.Getenv("RESTIC_PASSWORD") != "" || os.Getenv("RESTIC_PASSWORD_FILE") != "/proc/self/fd/3" {
		os.Exit(99)
	}
	if os.Getenv("RESTIC_NEW_PASSWORD_FILE") != "" {
		b, e = io.ReadAll(os.Stdin)
		if e != nil || string(b) != "new-public-password\n" {
			os.Exit(98)
		}
	}
	if os.Getenv("HALVO_TEST_POISON") != "" {
		os.Exit(97)
	}
	var out []byte
	if strings.HasPrefix(os.Args[i+1], "fd:") {
		fd, x := strconv.ParseUint(strings.TrimPrefix(os.Args[i+1], "fd:"), 10, 32)
		if x != nil {
			os.Exit(96)
		}
		out, e = io.ReadAll(os.NewFile(uintptr(fd), "fixture"))
	} else {
		out, e = base64.StdEncoding.DecodeString(os.Args[i+1])
	}
	if e != nil {
		os.Exit(96)
	}
	_, _ = os.Stdout.Write(out)
	_, _ = io.WriteString(os.Stderr, fixturePassword+"\n")
	code, _ := strconv.Atoi(os.Args[i+2])
	if code == crash {
		panic("runtime error: slice bounds out of range [16:15]")
	}
	os.Exit(code)
}

// crash makes the child of a fakeRunner end in a Go panic, as restic does on a
// snapshot file that is too short.
const crash = -2

// probe reports the read that goes before prune, check and forget.
func probe(args []string) bool {
	return len(args) > 4 && slices.Equal(args[2:5], []string{"--no-lock", "snapshots", "--"})
}

func fakeRunner(t *testing.T, reply func([]string) (string, int)) *Runner {
	t.Helper()
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	return &Runner{cfg: Config{BinaryPath: exe, Timeout: time.Minute, Command: func(ctx context.Context, _ string, args ...string) *exec.Cmd {
		for _, a := range args {
			if strings.Contains(a, fixturePassword) {
				t.Fatal("password in argv")
			}
		}
		if !slices.Contains(args, "--json") {
			t.Fatal("--json missing")
		}
		out, code := reply(args)
		cmd := resticTestCommand(ctx, exe)
		payload := base64.StdEncoding.EncodeToString([]byte(out))
		if len(out) > 32<<10 {
			root, e := os.OpenRoot(t.TempDir())
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = root.Close() }()
			if e = root.WriteFile("fixture", []byte(out), 0o600); e != nil {
				t.Fatal(e)
			}
			f, e := root.Open("fixture")
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() { _ = f.Close() })
			cmd.ExtraFiles = []*os.File{f}
			payload = "fd:5"
		}
		cmd.Args = append(cmd.Args, "-test.run=^TestResticChild$", "--", "--restic-child", payload, strconv.Itoa(code))
		return cmd
	}}, open: func(_, path string) (*os.File, error) {
		root, e := os.OpenRoot(filepath.Dir(path))
		if e != nil {
			return nil, e
		}
		defer func() { _ = root.Close() }()
		return root.Open(filepath.Base(path))
	}}
}

// The executable always comes from os.Executable, never fixture or user data.
func resticTestCommand(ctx context.Context, executable string) *exec.Cmd {
	return exec.CommandContext(ctx, executable)
}

// AC: SPEC-0006 AC-04
func TestRunnerMethodsArgv(t *testing.T) {
	ctx := context.Background()
	t.Setenv("HALVO_TEST_POISON", "must-not-inherit")
	tests := []struct {
		name   string
		want   []string
		call   func(*Runner) error
		output string
	}{
		{"init", []string{"init"}, func(r *Runner) error { return r.Init(ctx, fixtureRepo) }, "{}\n"},
		{"keys", []string{"key", "list"}, func(r *Runner) error { _, e := r.KeyList(ctx, fixtureRepo); return e }, "[]"},
		{"remove", []string{"key", "remove", "--", fixtureID}, func(r *Runner) error { return r.KeyRemove(ctx, fixtureRepo, fixtureID) }, ""},
		{"snapshots", []string{"--no-lock", "snapshots", "--tag=-malicious"}, func(r *Runner) error { _, e := r.Snapshots(ctx, fixtureRepo, "-malicious"); return e }, "[]"},
		{"cat", []string{"--no-lock", "cat", "snapshot", "--", fixtureID}, func(r *Runner) error { _, e := r.CatSnapshot(ctx, fixtureRepo, fixtureID); return e }, `{"tree":"` + fixtureTree + `"}`},
		{"dump", []string{"dump", "--archive=tar", "--", fixtureID, "-path"}, func(r *Runner) error { return r.Dump(ctx, fixtureRepo, fixtureID, "-path", io.Discard) }, "tar"},
		{"forget", []string{"forget", "--", fixtureID}, func(r *Runner) error { return r.Forget(ctx, fixtureRepo, []string{fixtureID}) }, ""},
		{"prune", []string{"prune", "--max-unused=5%"}, func(r *Runner) error { return r.Prune(ctx, fixtureRepo) }, ""},
		{"unlock", []string{"unlock"}, func(r *Runner) error { return r.Unlock(ctx, fixtureRepo) }, ""},
		{"check", []string{"check", "--read-data-subset=1/32"}, func(r *Runner) error { return r.Check(ctx, fixtureRepo, "1/32") }, ""},
		{"check-structure", []string{"check"}, func(r *Runner) error { return r.Check(ctx, fixtureRepo, CheckStructure) }, ""},
		{"check-all-data", []string{"check", "--read-data"}, func(r *Runner) error { return r.Check(ctx, fixtureRepo, CheckAllData) }, ""},
		{"list-blobs", []string{"--no-lock", "list", "blobs"}, func(r *Runner) error { _, e := r.DuplicateBlobs(ctx, fixtureRepo); return e }, "data " + fixtureID + "\n"},
		{"stats", []string{"stats", "--mode=restore-size", "--", fixtureID}, func(r *Runner) error { _, e := r.Stats(ctx, fixtureRepo, fixtureID, StatsRestoreSize); return e }, `{"total_size":1}`},
		{"list", []string{"--no-lock", "list", "snapshots"}, func(r *Runner) error { return r.ListSnapshotIDs(ctx, fixtureRepo, func(string) error { return nil }) }, fixtureID + "\n"},
		{"blob", []string{"cat", "blob", "--", fixtureID}, func(r *Runner) error { return r.CatBlob(ctx, fixtureRepo, fixtureID, io.Discard) }, "blob"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := fakeRunner(t, func(args []string) (string, int) {
				if probe(args) {
					return "[]", 0
				}
				if !slices.Equal(args[2:], tc.want) {
					t.Fatalf("argv %q want %q", args[2:], tc.want)
				}
				if slices.Contains(args, "--remove-all") {
					t.Fatal("unsafe unlock")
				}
				return tc.output, 0
			})
			if e := tc.call(r); e != nil {
				t.Fatal(e)
			}
		})
	}
}

// AC: SPEC-0006 AC-04
func TestBackupReceiptExitCodesAndSecrets(t *testing.T) {
	for _, code := range []int{0, 1, 3} {
		for _, receipt := range []bool{true, false} {
			t.Run(fmt.Sprintf("%d/%t", code, receipt), func(t *testing.T) {
				r := fakeRunner(t, func(args []string) (string, int) {
					if slices.Contains(args, "backup") {
						if i := slices.Index(args, "--"); i < 0 || args[i+1] != "-source" {
							t.Fatal(args)
						}
						out := "{\"message_type\":\"status\",\"percent_done\":0.5}\n"
						if code == 3 {
							out += "{\"message_type\":\"error\"}\n"
						}
						if receipt {
							out += "{\"message_type\":\"summary\",\"snapshot_id\":\"" + fixtureID + "\"}\n"
						}
						return out, code
					}
					return `{"tree":"` + fixtureTree + `","tags":["` + fixtureAttempt + `"]}`, 0
				})
				calls := 0
				s, e := r.Backup(context.Background(), fixtureRepo, BackupOptions{Paths: []string{"-source"}, AttemptTag: fixtureAttempt}, func(Progress) { calls++ })
				if (e == nil) != (code != 1 && receipt) {
					t.Fatal(s, e)
				}
				if e != nil && strings.Contains(e.Error(), fixturePassword) {
					t.Fatal("secret in error")
				}
				if e == nil && (s.ExitCode != code || s.Incomplete != (code == 3) || s.Tree != fixtureTree || calls != 1 || code == 3 && s.UnreadableFiles != 1) {
					t.Fatal(s, calls)
				}
			})
		}
	}
	r := fakeRunner(t, func(args []string) (string, int) {
		if slices.Contains(args, "backup") {
			return `{"message_type":"summary","snapshot_id":"` + fixtureID + `"}` + "\n", 0
		}
		return `{"tree":"` + fixtureTree + `","tags":[]}`, 0
	})
	if _, e := r.Backup(context.Background(), fixtureRepo, BackupOptions{Paths: []string{"/data"}, AttemptTag: fixtureAttempt}, nil); e == nil {
		t.Fatal("missing attempt accepted")
	}
}

func TestKeyAddMarkerResume(t *testing.T) {
	added := false
	adds := 0
	r := fakeRunner(t, func(args []string) (string, int) {
		if slices.Contains(args, "add") {
			if !slices.Contains(args, "--host="+fixtureMarker) || !slices.Contains(args, "--user=halvo-recovery") {
				t.Fatal(args)
			}
			adds++
			added = true
			return "{}", 0
		}
		if added {
			return `[{"id":"` + fixtureID + `","hostName":"` + fixtureMarker + `","userName":"halvo-recovery"}]`, 0
		}
		return "[]", 0
	})
	for i := 0; i < 2; i++ {
		id, e := r.KeyAdd(context.Background(), fixtureRepo, secret.New("new-public-password"), fixtureMarker)
		if e != nil || id != fixtureID {
			t.Fatal(id, e)
		}
	}
	if adds != 1 {
		t.Fatal("marker did not prevent duplicate key")
	}
}

// AC: SPEC-0006 AC-04
func TestAttackInvalidOptionsAndExit(t *testing.T) {
	r := fakeRunner(t, func([]string) (string, int) { return "", 1 })
	ctx := context.Background()
	for _, id := range []string{"-abcdef0", "latest", "../../etc", "abcdefg0", strings.Repeat("f", 65), "ABCDEF01"} {
		if r.Forget(ctx, fixtureRepo, []string{id}) == nil || r.KeyRemove(ctx, fixtureRepo, id) == nil || r.Dump(ctx, fixtureRepo, id, "/data", io.Discard) == nil {
			t.Fatal("accepted", id)
		}
	}
	if r.Check(ctx, fixtureRepo, "1/1 --remove-all") == nil {
		t.Fatal("subset injection")
	}
	if e := r.Init(ctx, fixtureRepo); e == nil || strings.Contains(e.Error(), fixturePassword) {
		t.Fatal(e)
	}
	u := url.URL{Scheme: "https", Host: "example.test", Path: "/repo", User: url.UserPassword("fixture", "fixture")}
	if validateRepo(Repo{Location: "rest:" + u.String(), Password: fixtureRepo.Password}) {
		t.Fatal("URL credential accepted")
	}
	if _, e := New(Config{BinaryPath: "/definitely-missing"}); e == nil {
		t.Fatal("unverified binary accepted")
	}
}

// AC: SPEC-0006 AC-42
func TestEnumerationCursorKnownAndUnknown(t *testing.T) {
	known := make(map[string]bool)
	ids := make([]string, 2000)
	for i := range ids {
		ids[i] = fmt.Sprintf("%064x", i+1)
		if i < 1000 {
			known[ids[i]] = true
		}
	}
	cats := 0
	list := func(fn func(string) error) error {
		for _, id := range ids {
			if e := fn(id); e != nil {
				return e
			}
		}
		return nil
	}
	cat := func(id string) (Snapshot, error) { cats++; return Snapshot{ID: id, Tree: fixtureTree}, nil }
	cursor := ""
	count := 0
	for {
		page, e := enumerateUnknown(context.Background(), known, cursor, 400, list, cat)
		if e != nil {
			t.Fatal(e)
		}
		count += len(page.Snapshots)
		if !page.Truncated {
			break
		}
		cursor = page.NextCursor
	}
	if count != 1000 || cats != 1000 {
		t.Fatal(count, cats)
	}
	ids = ids[1:]
	page, e := enumerateUnknown(context.Background(), known, cursor, 1, list, cat)
	if e != nil || !page.CursorReset {
		t.Fatal(page, e)
	}
	b, e := base64.RawURLEncoding.DecodeString(cursor)
	if e != nil {
		t.Fatal(e)
	}
	var c snapshotCursor
	if e = json.Unmarshal(b, &c); e != nil {
		t.Fatal(e)
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return id == c.Last })
	page, e = enumerateUnknown(context.Background(), known, cursor, 1, list, cat)
	if e != nil || !page.CursorReset {
		t.Fatal("vanished cursor not reset", page, e)
	}
}

func TestAttackSampleSelectionCeilings(t *testing.T) {
	r := fakeRunner(t, func([]string) (string, int) { t.Fatal("invalid selection started a subprocess"); return "", 1 })
	for _, selection := range []SampleSelection{{MaxFiles: 65}, {MaxBytes: MaxSampleBytes + 1}} {
		if _, e := r.VerifySample(context.Background(), fixtureRepo, fixtureID, selection); e == nil {
			t.Fatal("oversized sample accepted")
		}
	}
}

func TestS3TypedOptions(t *testing.T) {
	for _, lookup := range []string{"", "auto", "dns", "path"} {
		t.Run("lookup="+lookup, func(t *testing.T) {
			repo := fixtureRepo
			repo.Location = "s3:https://s3.example.test/bucket/prefix"
			repo.Proxy = "http://127.0.0.1:12345"
			repo.S3Region = "eu-central-1"
			repo.S3BucketLookup = lookup
			wantLookup := lookup
			if wantLookup == "" {
				wantLookup = "auto"
			}
			r := fakeRunner(t, func(argv []string) (string, int) {
				want := []string{"--json", "--no-cache", "-o", "s3.region=eu-central-1", "-o", "s3.bucket-lookup=" + wantLookup, "init"}
				if !slices.Equal(argv, want) {
					t.Fatalf("argv = %q, want %q", argv, want)
				}
				return "", 0
			})
			if e := r.Init(context.Background(), repo); e != nil {
				t.Fatal(e)
			}
		})
	}
	t.Run("default region", func(t *testing.T) {
		repo := fixtureRepo
		repo.Location = "s3:https://s3.example.test/bucket"
		repo.Proxy = "http://127.0.0.1:12345"
		r := fakeRunner(t, func(argv []string) (string, int) {
			if !slices.Equal(argv, []string{"--json", "--no-cache", "-o", "s3.bucket-lookup=auto", "init"}) {
				t.Fatal(argv)
			}
			return "", 0
		})
		if e := r.Init(context.Background(), repo); e != nil {
			t.Fatal(e)
		}
	})
}

func TestAttackS3OptionsRejectedBeforeBinaryOpen(t *testing.T) {
	r := fakeRunner(t, func([]string) (string, int) { t.Fatal("invalid options reached exec"); return "", 1 })
	r.open = func(string, string) (*os.File, error) {
		t.Fatal("invalid options reached binary verification")
		return nil, ErrInput
	}
	for _, region := range []string{"EU-CENTRAL-1", "eu_central_1", strings.Repeat("a", 33), "us-east-1 -o s3.region=evil", "us-east-1\n", "us-east-1\x00", "$(command)"} {
		repo := fixtureRepo
		repo.S3Region = region
		if e := r.Init(context.Background(), repo); !errors.Is(e, ErrInput) {
			t.Fatalf("region %q: %v", region, e)
		}
	}
	for _, lookup := range []string{"AUTO", "virtual-hosted", "path -o s3.region=evil", "dns\n", "dns\x00", "--option"} {
		repo := fixtureRepo
		repo.S3BucketLookup = lookup
		if e := r.Init(context.Background(), repo); !errors.Is(e, ErrInput) {
			t.Fatalf("lookup %q: %v", lookup, e)
		}
	}
}

// AC: SPEC-0006 AC-56
func TestSampleDetectsSameSizeAndBlobTampering(t *testing.T) {
	for _, corrupt := range []string{"", "dump", "blob"} {
		t.Run(corrupt, func(t *testing.T) {
			data := "test file"
			blob := sha256.Sum256([]byte(data))
			blobID := hex.EncodeToString(blob[:])
			treeBytes, _ := json.Marshal(Tree{Nodes: []Node{{Name: "file", Type: "file", Size: uint64(len(data)), Content: []string{blobID}}}})
			treeHash := sha256.Sum256(treeBytes)
			treeID := hex.EncodeToString(treeHash[:])
			r := fakeRunner(t, func(args []string) (string, int) {
				switch {
				case slices.Contains(args, "snapshot"):
					return `{"tree":"` + treeID + `"}`, 0
				case slices.Contains(args, treeID):
					return string(treeBytes), 0
				case slices.Contains(args, blobID):
					if corrupt == "blob" {
						return "Test file", 0
					}
					return data, 0
				case slices.Contains(args, "dump"):
					if corrupt == "dump" {
						return "Test file", 0
					}
					return data, 0
				default:
					t.Fatal(args)
					return "", 1
				}
			})
			report, e := r.VerifySample(context.Background(), fixtureRepo, fixtureID, SampleSelection{})
			if (e == nil) != (corrupt == "") {
				t.Fatal(report, e)
			}
			if e == nil && (report.Files != 1 || report.Bytes != 9) {
				t.Fatal(report)
			}
		})
	}
}

// T-K01: a forged index lists a known blob a second time. DuplicateBlobs must
// report it, refuse malformed lines, and treat an index too large to
// enumerate as "not proven free of duplicates".
func TestDuplicateBlobs(t *testing.T) {
	other := strings.Repeat("b", 64)
	samePrefix := strings.Repeat("a", 16) + strings.Repeat("c", 48)
	for _, tc := range []struct {
		name, output string
		want         bool
		fails        bool
	}{
		{"empty", "", false, false},
		{"unique", "data " + fixtureID + "\ntree " + other + "\n", false, false},
		{"duplicate", "data " + fixtureID + "\ntree " + other + "\ndata " + fixtureID + "\n", true, false},
		{"duplicate-across-types", "tree " + fixtureID + "\ndata " + fixtureID + "\n", true, false},
		{"prefix-collision-errs-towards-verification", "data " + fixtureID + "\ndata " + samePrefix + "\n", true, false},
		{"unknown-type", "snapshot " + fixtureID + "\n", false, true},
		{"short-id", "data abc\n", false, true},
		{"overlong-line", "data " + fixtureID + "ff\n", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := fakeRunner(t, func(args []string) (string, int) { return tc.output, 0 })
			got, err := r.DuplicateBlobs(context.Background(), fixtureRepo)
			if (err != nil) != tc.fails || got != tc.want {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
	// Past the output bound the parser reports "unbounded", which the runner
	// maps to true. Unique lines are generated lazily, without a child process.
	for _, bound := range []struct {
		total int64
		lines int
	}{{70 * 1000, MaxLines}, {MaxTotalBytes, 1000}} {
		if err := parseBlobDuplicates(context.Background(), &uniqueBlobLines{}, time.Minute, bound.total, bound.lines); !errors.Is(err, errBlobsUnbounded) {
			t.Fatalf("unbounded listing %+v: %v", bound, err)
		}
	}
	// A failing listing is an error, never "no duplicates".
	r := fakeRunner(t, func([]string) (string, int) { return "", 1 })
	if got, err := r.DuplicateBlobs(context.Background(), fixtureRepo); err == nil || got {
		t.Fatalf("failed listing: %v, %v", got, err)
	}
	for _, subset := range []string{"1/16", "ALL", "--read-data"} {
		if r.Check(context.Background(), fixtureRepo, subset) == nil {
			t.Fatalf("subset %q accepted", subset)
		}
	}
}

type uniqueBlobLines struct {
	n    int
	line []byte
}

func (u *uniqueBlobLines) Read(p []byte) (int, error) {
	if len(u.line) == 0 {
		u.line = fmt.Appendf(nil, "data %016x%048x\n", u.n, 0)
		u.n++
	}
	n := copy(p, u.line)
	u.line = u.line[n:]
	return n, nil
}

// Only a snapshot's own fault is ErrSnapshot. A failed restic prints nothing,
// and its exit code tells a damaged file from a wrong password (12), a missing
// repository (10), a lock (11) and a killed process.
//
// Task: TASK-0644 AC-01, AC-02
func TestCatSnapshotTellsADamagedSnapshotFromTheRepository(t *testing.T) {
	good := `{"tree":"` + fixtureTree + `"}`
	for _, tc := range []struct {
		name, out string
		code      int
		damaged   bool
	}{
		{"damaged-file", "", 1, true},
		{"no-tree", `{"tags":["x"]}`, 0, true},
		{"no-json", "damaged", 0, true},
		{"too-long", strings.Repeat("x", MaxLineBytes+1), 0, true},
		{"missing-repository", "", 10, false},
		{"locked", "", 11, false},
		{"wrong-password", "", 12, false},
		{"output-of-a-failed-restic", good, 12, false},
		{"crash", "", crash, true},
		{"out-of-memory", "", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := fakeRunner(t, func([]string) (string, int) { return tc.out, tc.code })
			_, e := r.CatSnapshot(t.Context(), fixtureRepo, fixtureID)
			if e == nil || errors.Is(e, ErrSnapshot) != tc.damaged {
				t.Fatalf("damaged=%v, want %v: %v", errors.Is(e, ErrSnapshot), tc.damaged, e)
			}
		})
	}
	t.Run("stopped", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		r := fakeRunner(t, func([]string) (string, int) { cancel(); return "", 1 })
		if _, e := r.CatSnapshot(ctx, fixtureRepo, fixtureID); e == nil || errors.Is(e, ErrSnapshot) {
			t.Fatal(e)
		}
	})
}

// restic would crash on such a snapshot and leave an exclusive lock behind, so
// forget is not asked for it, and prune and check do not start.
//
// Task: TASK-0679 AC-01
func TestNoExclusiveCommandCrashesOnASnapshot(t *testing.T) {
	short, good := strings.Repeat("c", 64), strings.Repeat("d", 64)
	var ran [][]string
	r := fakeRunner(t, func(args []string) (string, int) {
		if probe(args) {
			if len(args) == 5 || slices.Contains(args, short) {
				return "", crash
			}
			return "[]", 0
		}
		ran = append(ran, args[2:])
		return "", 0
	})
	for _, tc := range []struct {
		name  string
		call  func() error
		fails bool
		want  [][]string
	}{
		{"forget it alone", func() error { return r.Forget(t.Context(), fixtureRepo, []string{short}) }, false, nil},
		{"forget it with others", func() error { return r.Forget(t.Context(), fixtureRepo, []string{good, short, fixtureID}) }, false, [][]string{{"forget", "--", good, fixtureID}}},
		{"forget others", func() error { return r.Forget(t.Context(), fixtureRepo, []string{good}) }, false, [][]string{{"forget", "--", good}}},
		{"prune", func() error { return r.Prune(t.Context(), fixtureRepo) }, true, nil},
		{"check", func() error { return r.Check(t.Context(), fixtureRepo, CheckStructure) }, true, nil},
	} {
		ran = nil
		if err := tc.call(); (err != nil) != tc.fails || !slices.EqualFunc(ran, tc.want, slices.Equal[[]string]) {
			t.Errorf("%s: ran %q, %v", tc.name, ran, err)
		}
	}
}
