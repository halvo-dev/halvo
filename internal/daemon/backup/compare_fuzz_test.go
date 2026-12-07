package backup

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"google.golang.org/protobuf/proto"
)

func oraclePathOrder(a, b string) int {
	x, y := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < min(len(x), len(y)); i++ {
		if n := strings.Compare(x[i], y[i]); n != 0 {
			return n
		}
	}
	if len(x) < len(y) {
		return -1
	}
	if len(x) > len(y) {
		return 1
	}
	return 0
}

func checkComparisonCaps(t *testing.T, out *daemonv1.CompareBackupOutcome) {
	t.Helper()
	if len(out.TopLevel) > 32 || proto.Size(out) > 64<<10 {
		t.Fatal("outcome cap", out)
	}
	for i, row := range out.TopLevel {
		if !comparisonName(row.Name) {
			t.Fatal("unsafe top-level name", row.Name)
		}
		if i > 0 {
			prev := out.TopLevel[i-1]
			a, b := prev.OnlyInBackup+prev.OnlyInCurrent+prev.Changed, row.OnlyInBackup+row.OnlyInCurrent+row.Changed
			if a < b || (a == b && prev.Name >= row.Name) {
				t.Fatal("top-level order", out.TopLevel)
			}
		}
	}
	for _, names := range [][]string{out.JarsOnlyInBackup, out.JarsOnlyInCurrent, out.JarsChanged} {
		if len(names) > 32 || !slices.IsSorted(names) {
			t.Fatal("jar cap/order", names)
		}
		for i, name := range names {
			if !comparisonName(name) || len(name) < 5 || !strings.HasSuffix(name, ".jar") || (i > 0 && names[i-1] == name) {
				t.Fatal("unsafe/duplicate jar", name)
			}
		}
	}
}

func oracleSource(entries map[string]fs.MetadataEntry) metadataSource {
	values := make([]fs.MetadataEntry, 0, len(entries))
	for _, e := range entries {
		values = append(values, e)
	}
	slices.SortFunc(values, func(a, b fs.MetadataEntry) int { return oraclePathOrder(a.Name, b.Name) })
	return func(_ context.Context, visit func(fs.MetadataEntry) error) error {
		for _, e := range values {
			if err := visit(e); err != nil {
				return err
			}
		}
		return nil
	}
}

func addOracleParents(entries map[string]fs.MetadataEntry) {
	for name := range entries {
		parts := strings.Split(name, "/")
		for n := 1; n < len(parts); n++ {
			parent := strings.Join(parts[:n], "/")
			entries[parent] = fs.MetadataEntry{Name: parent, Type: "dir"}
		}
	}
}

// Task: TASK-0453 AC-03
func FuzzComparisonMerge(f *testing.F) {
	for _, seed := range [][]byte{{1, 2, 3, 4, 5, 6, 7, 8}, []byte("a/a.x-a.txt/plugins/a.jar/mods/x.jar"), {0}, {35}, {99}, {255, 128, 64, 3}} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		data = data[:min(len(data), 256)]
		value := func(i int) byte {
			if len(data) == 0 {
				return "abcd"[i&3]
			}
			return data[i%len(data)]
		}
		paths := []string{"", "/", "a", "a/", "a/x", "a.txt", "a-", "plugins/a.jar", "mods/a.jar"}
		alphabet := "abx/.-\\\n"
		for i := 0; i < len(data); i += 4 {
			var b strings.Builder
			for j := i; j < min(i+12, len(data)); j++ {
				b.WriteByte(alphabet[int(data[j])%len(alphabet)])
			}
			paths = append(paths, b.String())
		}
		for i, a := range paths {
			b, c := paths[int(value(i))%len(paths)], paths[int(value(i+1))%len(paths)]
			got, want := comparePath(a, b), oraclePathOrder(a, b)
			if (got < 0) != (want < 0) || (got > 0) != (want > 0) || (got == 0) != (a == b) || comparePath(a, b) != -comparePath(b, a) || (comparePath(a, b) <= 0 && comparePath(b, c) <= 0 && comparePath(a, c) > 0) {
				t.Fatalf("total-order mismatch %q %q %q", a, b, c)
			}
		}
		backup, current := map[string]fs.MetadataEntry{}, map[string]fs.MetadataEntry{}
		kinds := []string{"file", "dir", "symlink", "other"}
		for i, name := range paths {
			if !comparisonPath(name) {
				continue
			}
			v := value(i)
			if v&1 != 0 {
				backup[name] = fs.MetadataEntry{Name: name, Type: kinds[int(v>>2)%4], Size: uint64(v), ModTime: time.Unix(int64(v%7), 0)}
			}
			if v&2 != 0 {
				e := fs.MetadataEntry{Name: name, Type: kinds[(int(v)+i)%4], Size: uint64(v / 2), ModTime: time.Unix(int64(v%5), int64(v%3))}
				if v&32 != 0 {
					e.Size = uint64(v)
				}
				if v&64 != 0 {
					e.ModTime = time.Unix(int64(v%7), 0)
				}
				current[name] = e
			}
		}
		// Every run crosses all display caps, including parents and jar paths.
		for i := 0; i < 40; i++ {
			for _, name := range []string{fmt.Sprintf("top-%02d", i), fmt.Sprintf("plugins/changed-%02d.jar", i)} {
				backup[name] = fs.MetadataEntry{Name: name, Type: "file", Size: 1}
				current[name] = fs.MetadataEntry{Name: name, Type: "file", Size: 2}
			}
			old, newer := fmt.Sprintf("mods/old-%02d.jar", i), fmt.Sprintf("mods/new-%02d.jar", i)
			backup[old] = fs.MetadataEntry{Name: old, Type: "file"}
			current[newer] = fs.MetadataEntry{Name: newer, Type: "file"}
		}
		addOracleParents(backup)
		addOracleParents(current)
		var added, removed, changed, typeChanged, backupBytes, currentBytes uint64
		for name, x := range backup {
			if x.Type == "file" {
				backupBytes += x.Size
			}
			y, ok := current[name]
			if !ok {
				if x.Type != "dir" {
					removed++
				}
				continue
			}
			if x.Type != y.Type || (x.Type == "file" && (x.Size != y.Size || !x.ModTime.Equal(y.ModTime))) {
				changed++
				if x.Type != y.Type {
					typeChanged++
				}
			}
		}
		for name, y := range current {
			if y.Type == "file" {
				currentBytes += y.Size
			}
			if _, ok := backup[name]; !ok && y.Type != "dir" {
				added++
			}
		}
		out, err := mergeComparison(t.Context(), 10000, oracleSource(backup), oracleSource(current))
		if err != nil || !out.GetComplete() || out.GetOnlyInBackup() != removed || out.GetOnlyInCurrent() != added || out.GetChanged() != changed || out.GetTypeChanged() != typeChanged || out.GetBackupBytes() != backupBytes || out.GetCurrentBytes() != currentBytes {
			t.Fatalf("count oracle: %v %v", out, err)
		}
		checkComparisonCaps(t, out)
	})
}
