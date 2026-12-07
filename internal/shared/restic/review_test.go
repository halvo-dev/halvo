package restic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestAttackS3ProxyBypassAndTagSplitting(t *testing.T) {
	r := fakeRunner(t, func([]string) (string, int) { t.Fatal("unsafe input reached exec"); return "", 1 })
	r.open = func(string, string) (*os.File, error) {
		t.Fatal("unsafe input reached binary verification")
		return nil, ErrInput
	}
	for _, host := range []string{"localhost", "LOCALHOST.", "repo.localhost", "127.0.0.1", "127.1.2.3", "[::1]", "[::ffff:127.0.0.1]", "10.1.2.3", "192.168.1.1", "[fd00::1]", "169.254.169.254"} {
		repo := fixtureRepo
		repo.Location = "s3:https://" + host + "/bucket"
		repo.Proxy = "http://127.0.0.1:1234"
		if e := r.Init(context.Background(), repo); !errors.Is(e, ErrInput) {
			t.Fatal(host, e)
		}
	}
	if _, e := r.Snapshots(context.Background(), fixtureRepo, "first,second"); !errors.Is(e, ErrInput) {
		t.Fatal(e)
	}
	for _, opts := range []BackupOptions{{Paths: []string{"/data"}, Tags: []string{"first,second"}, AttemptTag: fixtureAttempt}, {Paths: []string{"/data"}, AttemptTag: fixtureAttempt + ",other"}} {
		if _, e := r.Backup(context.Background(), fixtureRepo, opts, nil); !errors.Is(e, ErrInput) {
			t.Fatal(e)
		}
	}
}

func TestSampleSkipsLargeFilesAndWideTrees(t *testing.T) {
	data := "eligible"
	hash := sha256.Sum256([]byte(data))
	blob := hex.EncodeToString(hash[:])
	for _, wide := range []bool{false, true} {
		t.Run(fmt.Sprint(wide), func(t *testing.T) {
			large := Node{Name: "large", Type: "file", Size: 2 << 30, Content: make([]string, 2000)}
			for i := range large.Content {
				large.Content[i] = blob
			}
			var tree strings.Builder
			tree.WriteString(`{"nodes":[`)
			b, _ := json.Marshal(large)
			tree.Write(b)
			if wide {
				for i := 0; i < 100_001; i++ {
					fmt.Fprintf(&tree, `,{"name":"skip-%d","type":"file","size":2147483648}`, i)
				}
			}
			fmt.Fprintf(&tree, `,{"name":"small","type":"file","size":%d,"content":["%s"]}]}`, len(data), blob)
			treeBytes := tree.String()
			treeHash := sha256.Sum256([]byte(treeBytes))
			treeID := hex.EncodeToString(treeHash[:])
			cats := 0
			r := fakeRunner(t, func(args []string) (string, int) {
				switch {
				case slices.Contains(args, "snapshot"):
					return `{"tree":"` + treeID + `"}`, 0
				case slices.Contains(args, treeID):
					cats++
					return treeBytes, 0
				case slices.Contains(args, blob):
					return data, 0
				case slices.Contains(args, "dump"):
					if args[len(args)-1] != "/small" {
						t.Fatal(args)
					}
					return data, 0
				default:
					t.Fatal(args)
					return "", 1
				}
			})
			report, e := r.VerifySample(context.Background(), fixtureRepo, fixtureID, SampleSelection{})
			if e != nil || report.Files != 1 || report.Bytes != uint64(len(data)) || cats != 1 {
				t.Fatal(report, cats, e)
			}
			nodes, e := r.sampleTree(context.Background(), fixtureRepo, treeID, MaxSampleBytes)
			if e != nil || len(nodes) > sampleFanout {
				t.Fatal(len(nodes), e)
			}
		})
	}
}

func TestSampleBoundsDirectoryDescent(t *testing.T) {
	root := Tree{}
	for i := 0; i < 1000; i++ {
		root.Nodes = append(root.Nodes, Node{Name: fmt.Sprint(i), Type: "dir", Subtree: fixtureTree})
	}
	raw, _ := json.Marshal(root)
	h := sha256.Sum256(raw)
	rootID := hex.EncodeToString(h[:])
	empty := `{"nodes":[]}`
	eh := sha256.Sum256([]byte(empty))
	emptyID := hex.EncodeToString(eh[:])
	for i := range root.Nodes {
		root.Nodes[i].Subtree = emptyID
	}
	raw, _ = json.Marshal(root)
	h = sha256.Sum256(raw)
	rootID = hex.EncodeToString(h[:])
	reads := 0
	r := fakeRunner(t, func(args []string) (string, int) {
		if slices.Contains(args, "snapshot") {
			return `{"tree":"` + rootID + `"}`, 0
		}
		reads++
		if slices.Contains(args, rootID) {
			return string(raw), 0
		}
		return empty, 0
	})
	if _, e := r.VerifySample(context.Background(), fixtureRepo, fixtureID, SampleSelection{}); e != nil || reads > sampleFanout+1 {
		t.Fatal(reads, e)
	}
}

// The source produces arbitrarily large metadata without allocating that metadata.
type repeatedSpace struct{}

func (repeatedSpace) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

func TestSampleTreePreservesReadBounds(t *testing.T) {
	source := io.MultiReader(strings.NewReader(`{"nodes":[{"padding":"`), io.LimitReader(repeatedSpace{}, MaxTotalBytes))
	if _, e := decodeTreeNodes(context.Background(), source, true, func(Node) error {
		t.Fatal("oversized node was selected")
		return nil
	}); !errors.Is(e, ErrBounds) {
		t.Fatal(e)
	}
}
