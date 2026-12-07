package restic

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"math/big"
	"path"
	"strings"

	"github.com/halvo/halvo/internal/shared/secret"
)

const MaxSampleBytes = 256 << 20

var ErrIntegrity = errors.New("restic sample integrity check failed")

// CatBlob streams a content blob with the sample's hard byte bound. Its caller
// checks the plaintext digest, allowing verification without retaining bytes.
func (r *Runner) CatBlob(ctx context.Context, repo Repo, id string, w io.Writer) error {
	if len(id) != 64 || !validID(id) || w == nil {
		return ErrInput
	}
	_, e := r.run(ctx, repo, []string{"cat", "blob", "--", id}, secret.Secret{}, func(rd io.Reader) error { _, e := io.Copy(&limitWriter{w, MaxSampleBytes}, rd); return e })
	return e
}

func (r *Runner) CatTree(ctx context.Context, repo Repo, id string) (tree Tree, err error) {
	if len(id) != 64 || !validID(id) {
		return tree, ErrInput
	}
	_, err = r.run(ctx, repo, []string{"cat", "blob", "--", id}, secret.Secret{}, func(rd io.Reader) error {
		digest, e := decodeTreeNodes(ctx, rd, false, func(n Node) error { tree.Nodes = append(tree.Nodes, n); return nil })
		if e != nil {
			return e
		}
		if digest != id {
			return ErrIntegrity
		}
		return nil
	})
	return
}

type sampleFile struct {
	path string
	node Node
}
type digestWriter struct {
	hash  hash.Hash
	count uint64
	max   uint64
}

func (w *digestWriter) Write(p []byte) (int, error) {
	if uint64(len(p)) > w.max-w.count {
		return 0, ErrBounds
	}
	n, e := w.hash.Write(p)
	if n != len(p) {
		return n, io.ErrShortWrite
	}
	w.count += uint64(len(p))
	return n, e
}

const sampleFanout = 16
const sampleMaxTrees = 128
const sampleMaxDepth = 64

// sampleTree retains a random bounded fan-out, not every node of a directory.
// Oversized files and node objects are ineligible rather than integrity errors.
func (r *Runner) sampleTree(ctx context.Context, repo Repo, id string, maxBytes uint64) (nodes []Node, err error) {
	if len(id) != 64 || !validID(id) {
		return nil, ErrInput
	}
	eligible := 0
	_, err = r.run(ctx, repo, []string{"cat", "blob", "--", id}, secret.Secret{}, func(rd io.Reader) error {
		digest, e := decodeTreeNodes(ctx, rd, true, func(n Node) error {
			if n.Type != "dir" && n.Type != "file" || n.Type == "file" && n.Size > maxBytes {
				return nil
			}
			if n.Name == "" || n.Name == "." || n.Name == ".." || strings.ContainsAny(n.Name, "/\x00") || len(n.Name) > 255 {
				return ErrJSON
			}
			eligible++
			if len(nodes) < sampleFanout {
				nodes = append(nodes, n)
			} else {
				pick, e := rand.Int(rand.Reader, big.NewInt(int64(eligible)))
				if e != nil {
					return e
				}
				if pick.Int64() < sampleFanout {
					nodes[int(pick.Int64())] = n
				}
			}
			return nil
		})
		if e != nil {
			return e
		}
		if digest != id {
			return ErrIntegrity
		}
		return nil
	})
	return
}

// VerifySample descends a random bounded fan-out and independently compares
// eligible files with verified plaintext blobs. It never enumerates a snapshot.
func (r *Runner) VerifySample(ctx context.Context, repo Repo, id string, sel SampleSelection) (report SampleReport, err error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	if sel.MaxFiles <= 0 {
		sel.MaxFiles = 64
	}
	if sel.MaxBytes == 0 {
		sel.MaxBytes = MaxSampleBytes
	}
	if sel.MaxFiles > 64 || sel.MaxBytes > MaxSampleBytes {
		return report, ErrInput
	}
	snapshot, e := r.CatSnapshot(ctx, repo, id)
	if e != nil {
		return report, e
	}
	files := make([]sampleFile, 0, sel.MaxFiles)
	active := make(map[string]bool)
	seen := make(map[string]bool)
	trees := 0
	var selectedBytes uint64
	var walk func(string, string, int) error
	walk = func(treeID, base string, depth int) error {
		if depth > sampleMaxDepth || active[treeID] || trees >= sampleMaxTrees || len(files) >= sel.MaxFiles || selectedBytes >= sel.MaxBytes {
			return nil
		}
		trees++
		active[treeID] = true
		defer delete(active, treeID)
		nodes, e := r.sampleTree(ctx, repo, treeID, sel.MaxBytes)
		if errors.Is(e, ErrBounds) {
			return nil
		}
		if e != nil {
			return e
		}
		// Randomize descent order as well as the retained fan-out.
		for i := len(nodes) - 1; i > 0; i-- {
			j, e := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
			if e != nil {
				return e
			}
			nodes[i], nodes[int(j.Int64())] = nodes[int(j.Int64())], nodes[i]
		}
		for _, n := range nodes {
			if len(files) >= sel.MaxFiles || selectedBytes >= sel.MaxBytes {
				return nil
			}
			name := path.Join(base, n.Name)
			if len(name) > 4096 {
				continue
			}
			switch n.Type {
			case "dir":
				if e = walk(n.Subtree, name, depth+1); e != nil {
					return e
				}
			case "file":
				if n.Size > sel.MaxBytes-selectedBytes || seen[name] {
					continue
				}
				seen[name] = true
				files = append(files, sampleFile{name, n})
				selectedBytes += n.Size
			}
		}
		return nil
	}
	if e = walk(snapshot.Tree, "/", 0); e != nil {
		return report, e
	}
	for _, file := range files {
		if file.node.Size > sel.MaxBytes-report.Bytes {
			continue
		}
		concatenated := &digestWriter{hash: sha256.New(), max: file.node.Size}
		for _, blob := range file.node.Content {
			h := sha256.New()
			if e = r.CatBlob(ctx, repo, blob, io.MultiWriter(h, concatenated)); e != nil {
				return report, e
			}
			if hex.EncodeToString(h.Sum(nil)) != blob {
				return report, ErrIntegrity
			}
		}
		if concatenated.count != file.node.Size {
			return report, ErrIntegrity
		}
		dumped := &digestWriter{hash: sha256.New(), max: file.node.Size}
		if e = r.dump(ctx, repo, id, file.path, dumped, false); e != nil {
			return report, e
		}
		if dumped.count != file.node.Size || !equalDigest(dumped.hash, concatenated.hash) {
			return report, ErrIntegrity
		}
		report.Files++
		report.Bytes += dumped.count
	}
	return report, nil
}
func equalDigest(a, b hash.Hash) bool { return string(a.Sum(nil)) == string(b.Sum(nil)) }
