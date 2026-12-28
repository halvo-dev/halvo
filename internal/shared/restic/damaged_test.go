package restic

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// The file goes only when two reads agree that its content is not the one its
// name stands for.
//
// Task: TASK-0663 AC-01
func TestRemoveDamagedNeedsTwoReadsThatAgree(t *testing.T) {
	digestOf := func(content string) string {
		d, err := SnapshotDigest(strings.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	id, bad, other := digestOf("good"), digestOf("bad"), digestOf("other")
	if id != "770e607624d689265ca6c44884d0807d9b054d23c473c106c72be9de08b7376c" {
		t.Fatalf("digest %s is not the SHA-256", id)
	}
	fault, refused := errors.New("read failed"), errors.New("object lock")
	for _, tc := range []struct {
		name    string
		reads   []string
		fail    int // the read that fails, from 1
		garbage bool
		proof   error // of the second proof, which only an intact content needs
		remove  error
		want    error
		removed bool
	}{
		{name: "damaged", reads: []string{bad, bad}, removed: true},
		{name: "second read good", reads: []string{bad, id}, want: ErrNotForgotten},
		{name: "first read good", reads: []string{id, bad}, want: ErrNotForgotten},
		{name: "reads differ", reads: []string{bad, other}, want: ErrNotForgotten},
		{name: "intact", reads: []string{id, id}, want: ErrNotForgotten},
		{name: "first read fails", reads: []string{bad, bad}, fail: 1, want: fault},
		{name: "second read fails", reads: []string{bad, bad}, fail: 2, want: fault},
		{name: "removal refused", reads: []string{bad, bad}, remove: refused, want: refused, removed: true},
		{name: "intact but no snapshot", reads: []string{id, id}, garbage: true, removed: true},
		{name: "intact and the proof fails", reads: []string{id, id}, garbage: true, proof: fault, want: fault},
		{name: "reads differ and no snapshot", reads: []string{id, bad}, garbage: true, want: ErrNotForgotten},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, removed := 0, false
			err := RemoveDamaged(id, func() (string, error) {
				if n++; n == tc.fail {
					return "", fault
				}
				return tc.reads[n-1], nil
			}, func() (bool, error) { return tc.garbage, tc.proof }, func() error { removed = true; return tc.remove })
			if !errors.Is(err, tc.want) || removed != tc.removed {
				t.Fatalf("error %v, removed %v", err, removed)
			}
		})
	}
}

// One damaged snapshot between good ones does not end the enumeration: it is in
// the page by its ID alone, and the cursor goes on after it.
//
// Task: TASK-0663 AC-03
func TestEnumerationGoesOnAfterADamagedSnapshot(t *testing.T) {
	a, b, c := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	ids := []string{a, b, c}
	lists := 0
	var relist error
	list := func(fn func(string) error) error {
		if lists++; lists%2 == 0 && relist != nil {
			return relist
		}
		for _, id := range ids {
			if err := fn(id); err != nil {
				return err
			}
		}
		return nil
	}
	fault := errors.Join(ErrSnapshot, ErrJSON)
	var onDamage func()
	cat := func(id string) (Snapshot, error) {
		if id != b {
			return Snapshot{ID: id, Tree: fixtureTree}, nil
		}
		if onDamage != nil {
			onDamage()
		}
		return Snapshot{Tree: "partial"}, fault
	}
	names := func(limit int) (got []string, err error) {
		cursor := ""
		for {
			page, err := enumerateUnknown(t.Context(), nil, cursor, limit, list, cat)
			if err != nil {
				return got, err
			}
			for _, s := range page.Snapshots {
				got = append(got, s.ID[:1]+":"+s.Tree)
			}
			if !page.Truncated {
				return got, nil
			}
			cursor = page.NextCursor
		}
	}
	want := []string{"a:" + fixtureTree, "b:", "c:" + fixtureTree}
	for _, limit := range []int{1000, 2, 1} {
		if got, err := names(limit); err != nil || !slices.Equal(got, want) {
			t.Fatalf("limit %d: %v %v", limit, got, err)
		}
	}
	// The repository does not answer any more: nothing is blamed on b.
	lists, relist = 0, errors.New("unreachable")
	if got, err := names(1000); !errors.Is(err, relist) || len(got) != 0 {
		t.Fatalf("unreachable: %v %v", got, err)
	}
	relist = nil
	// Any other fault still ends it.
	fault = context.DeadlineExceeded
	if _, err := names(1000); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout: %v", err)
	}
	// b was forgotten meanwhile.
	fault = ErrSnapshot
	onDamage = func() { ids = []string{a, c} }
	if got, err := names(1000); err != nil || !slices.Equal(got, []string{want[0], want[2]}) {
		t.Fatalf("forgotten: %v %v", got, err)
	}
}

// Task: TASK-0663 AC-02, TASK-0679 AC-01
func TestDamagedSnapshotsAreConfirmedOneByOne(t *testing.T) {
	ids := make([]string, 0, 14)
	for _, c := range "0123456789abcd" {
		ids = append(ids, strings.Repeat(string(c), 64))
	}
	list := func(fn func(string) error) error {
		for _, id := range ids {
			if err := fn(id); err != nil {
				return err
			}
		}
		return nil
	}
	readable := func() ([]Snapshot, error) { return []Snapshot{{ID: ids[0]}}, nil }
	got, err := damagedSnapshots(list, readable, func(id string) (Snapshot, error) {
		if id == ids[1] {
			return Snapshot{ID: id}, nil // readable now
		}
		return Snapshot{}, ErrSnapshot
	})
	if err != nil || !slices.Equal(got, ids[2:12]) {
		t.Fatalf("%v %v", got, err)
	}
	// restic crashed on one of them and described none.
	got, err = damagedSnapshots(list, func() ([]Snapshot, error) { return nil, &Error{ExitCode: exitPanic, crashed: true} }, func(id string) (Snapshot, error) {
		if id != ids[3] {
			return Snapshot{ID: id}, nil
		}
		return Snapshot{}, ErrSnapshot
	})
	if err != nil || !slices.Equal(got, ids[3:4]) {
		t.Fatalf("after a crash: %v %v", got, err)
	}
	fault := errors.New("unreachable")
	if got, err := damagedSnapshots(list, func() ([]Snapshot, error) { return nil, fault }, func(string) (Snapshot, error) { return Snapshot{}, ErrSnapshot }); !errors.Is(err, fault) || got != nil {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := damagedSnapshots(list, readable, func(string) (Snapshot, error) { return Snapshot{}, fault }); !errors.Is(err, fault) || got != nil {
		t.Fatalf("%v %v", got, err)
	}
}

// A snapshot counts as one that restic cannot describe only when the repository
// answers beside it, with the snapshot still in it.
//
// Task: TASK-0663 AC-01
func TestUndescribedNeedsARepositoryThatAnswers(t *testing.T) {
	const id, other = "damaged", "other"
	fault := errors.New("unreachable")
	for _, tc := range []struct {
		name      string
		cat, list error
		listed    []string
		want      bool
		err       error
	}{
		{name: "damaged", cat: errors.Join(ErrSnapshot, ErrJSON), listed: []string{other, id}, want: true},
		{name: "readable", listed: []string{id}},
		{name: "wrong password", cat: fault, listed: []string{id}, err: fault},
		{name: "repository gone", cat: ErrSnapshot, listed: []string{id}, list: fault, err: fault},
		{name: "snapshot gone", cat: ErrSnapshot, listed: []string{other}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Undescribed(id, func() error { return tc.cat }, func(fn func(string) error) error {
				for _, x := range tc.listed {
					if err := fn(x); err != nil {
						return err
					}
				}
				return tc.list
			})
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("%v %v", got, err)
			}
		})
	}
}
