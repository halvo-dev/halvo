package backups_test

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/shared/recovery"
)

// SPEC-0006 D117 (TASK-0415 review): an egg imported from every source
// format the importer accepts (the merged eggs contract, TASK-0414) is
// written into a profile that validates against the content schema and
// decrypts with its source_format intact.
// AC: SPEC-0006 AC-63
// Task: TASK-0415 AC-02
func TestProfileCarriesEveryImportedEggFormat(t *testing.T) {
	w := setup(t)
	priv := profileKey(t, w)
	ctx := t.Context()
	corpus := os.DirFS("../eggs/importer/testdata/corpus")
	sources := map[string]string{
		"PTDL_v1": "pterodactyl-panel--database--seeds--eggs--minecraft--egg-vanilla-minecraft.json",
		"PTDL_v2": "pelican-eggs-games-standalone--mindustry--egg-mindustry.json",
		"PLCN_v1": "derived--pelican-eggs-minecraft--vanilla--plcn-v1.json",
		"PLCN_v2": "derived--pelican-eggs-minecraft--vanilla--plcn-v2.yaml",
		"PLCN_v3": "pelican-eggs-games-standalone--vintage_story--egg-vintage-story.json",
	}
	native := format.TestServer()
	native.Name = "Native profile egg"
	canon, err := format.Canonical(native)
	if err != nil {
		t.Fatal(err)
	}
	contents := map[string][]byte{"halvo.egg/v1": canon}
	for f, name := range sources {
		data, err := fs.ReadFile(corpus, name)
		if err != nil {
			t.Fatal(err)
		}
		contents[f] = data
	}
	// The PLCN_v1 and PLCN_v2 fixtures are one egg; a second copy needs its
	// own source UUID, or the import would match (and update) the first.
	contents["PLCN_v2"] = bytes.Replace(contents["PLCN_v2"], []byte("5DA37EF6-58DA-4169-90A6-E683E1721247"), []byte("5DA37EF6-58DA-4169-90A6-E683E1721248"), 1)
	formats := []string{"PTDL_v1", "PTDL_v2", "PLCN_v1", "PLCN_v2", "PLCN_v3", "halvo.egg/v1"}
	for _, f := range formats {
		pv, err := w.p.App.Eggs.ImportContent(ctx, w.subj, contents[f])
		if err != nil || pv.Format != f || pv.ErrorCount != 0 {
			t.Fatalf("%s: preview %q errors %d: %v", f, pv.Format, pv.ErrorCount, err)
		}
		if _, _, err := w.p.App.Eggs.Confirm(ctx, w.subj, pv.ID, eggs.ConfirmInput{}); err != nil {
			t.Fatalf("%s: confirm: %v", f, err)
		}
	}
	w.p.Clock.Advance(backups.ProfileMaxAge)
	writeProfiles(t, w)
	files := profileFiles(t, w.root)
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	data, err := os.ReadFile(filepath.Join(w.root, recovery.ProfileDir, files[0]))
	if err != nil {
		t.Fatal(err)
	}
	plain := openProfile(t, priv, data)
	if err := recovery.CheckProfileContent(plain); err != nil {
		t.Fatalf("decrypted profile does not match its schema: %v", err)
	}
	var content struct {
		Eggs []struct {
			SourceFormat *string `json:"source_format"`
		} `json:"eggs"`
	}
	if err := json.Unmarshal(plain, &content); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range content.Eggs {
		if e.SourceFormat != nil {
			got = append(got, *e.SourceFormat)
		}
	}
	for _, f := range formats {
		if !slices.Contains(got, f) {
			t.Errorf("profile eggs lack source_format %s (have %v)", f, got)
		}
	}
}
