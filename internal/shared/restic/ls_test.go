package restic

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

func listingHeader() string {
	return `{"message_type":"snapshot","id":"` + fixtureID + `"}` + "\n"
}

type repeatedListing struct {
	line   string
	offset int
}

func (r *repeatedListing) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		copied := copy(p[n:], r.line[r.offset:])
		n += copied
		r.offset = (r.offset + copied) % len(r.line)
	}
	return n, nil
}

// Task: TASK-0453 AC-02
func TestLsStreamingBudgetAllowsLargeMetadataListing(t *testing.T) {
	// 65 MiB, generated on demand. The generic JSON aggregate bound must
	// not truncate a metadata listing below its advertised entry ceiling.
	line := fmt.Sprintf("{\"message_type\":\"node\",\"path\":\"/data/%s\",\"type\":\"file\"}\n", strings.Repeat("a", 1000))
	const entries = 65_000
	rd := io.MultiReader(strings.NewReader(listingHeader()), io.LimitReader(&repeatedListing{line: line}, int64(entries*len(line))))
	count := 0
	if err := decodeListing(t.Context(), rd, fixtureID, 1_000_000, func(ListEntry) error { count++; return nil }); err != nil || count != entries {
		t.Fatalf("count=%d error=%v", count, err)
	}
}

// Task: TASK-0453 AC-03
func FuzzListingMetadata(f *testing.F) {
	f.Add(listingHeader() + `{"message_type":"node","path":"/data/a","type":"file"}` + "\n")
	f.Add(listingHeader() + strings.Repeat("[", 65))
	f.Fuzz(func(t *testing.T, data string) {
		count := 0
		_ = decodeListing(t.Context(), strings.NewReader(data), fixtureID, 16, func(ListEntry) error { count++; return nil })
		if count > 16 {
			t.Fatal("entry ceiling exceeded", count)
		}
	})
}

// Task: TASK-0453 AC-01
func TestLsMetadataStreamArgv(t *testing.T) {
	want := []string{"--json", "--no-cache", "ls", "--no-lock", "--recursive", "--", fixtureID, "/data"}
	r := fakeRunner(t, func(args []string) (string, int) {
		if !slices.Equal(args, want) {
			t.Errorf("argv = %q, want %q", args, want)
		}
		return listingHeader() + `{"message_type":"node","path":"/data","type":"dir"}` + "\n" + `{"message_type":"node","path":"/data/plugins/a.jar","type":"file","size":7,"mtime":"2026-12-05T00:00:00Z"}` + "\n", 0
	})
	var got []ListEntry
	if err := r.Ls(t.Context(), fixtureRepo, fixtureID, 10, func(e ListEntry) error { got = append(got, e); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Path != "/data/plugins/a.jar" || got[0].Size != 7 || got[0].ModTime.IsZero() {
		t.Fatal(got)
	}
}

// Task: TASK-0453 AC-02
func TestAttackLsBoundsAndCancellation(t *testing.T) {
	node := `{"message_type":"node","path":"/data/file","type":"file"}` + "\n"
	for _, tc := range []struct {
		name, payload string
		max           int
		want          error
		count         int
	}{
		{"entry-bound", listingHeader() + strings.Repeat(node, 3), 2, ErrBounds, 2},
		{"line-bound", listingHeader() + fmt.Sprintf(`{"path":"%s"}`, strings.Repeat("x", MaxLineBytes)), 10, ErrBounds, 0},
		{"missing-header", node, 10, ErrJSON, 0},
		{"wrong-snapshot", strings.Replace(listingHeader(), fixtureID, fixtureTree, 1), 10, ErrJSON, 0},
		{"wrong-node", listingHeader() + `{"message_type":"error"}` + "\n", 10, ErrJSON, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := fakeRunner(t, func([]string) (string, int) { return tc.payload, 0 })
			count := 0
			err := r.Ls(t.Context(), fixtureRepo, fixtureID, tc.max, func(ListEntry) error { count++; return nil })
			if !errors.Is(err, tc.want) || count != tc.count {
				t.Fatalf("count=%d error=%v", count, err)
			}
		})
	}
	r := fakeRunner(t, func([]string) (string, int) { return listingHeader() + node, 0 })
	stop := errors.New("visitor stopped")
	if err := r.Ls(t.Context(), fixtureRepo, fixtureID, 10, func(ListEntry) error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := decodeListing(ctx, strings.NewReader(listingHeader()), fixtureID, 10, func(ListEntry) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, n := range []int{0, -1, 1_000_001} {
		if err := r.Ls(t.Context(), fixtureRepo, fixtureID, n, func(ListEntry) error { return nil }); !errors.Is(err, ErrInput) {
			t.Fatal(err)
		}
	}
	if err := r.Ls(t.Context(), fixtureRepo, "--bad", 1, func(ListEntry) error { return nil }); !errors.Is(err, ErrInput) {
		t.Fatal(err)
	}
}
