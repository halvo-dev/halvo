package application

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

// ListEggs is A47: every egg, without pages, as upstream.
func (h *Handler) ListEggs(ctx context.Context, call *core.Call) (core.Reply, error) {
	all, err := h.allEggs(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	return h.eggList(ctx, call, eggIDs(all))
}

// GetEgg is A48.
func (h *Handler) GetEgg(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Egg, "egg")
	if err != nil {
		return core.Reply{}, err
	}
	return h.egg(ctx, call, id)
}

// ExportEgg is A49: the file of the native export for Pelican.
func (h *Handler) ExportEgg(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Egg, "egg")
	if err != nil {
		return core.Reply{}, err
	}
	encoding, media := export.EncodingYAML, "application/yaml"
	if asked, _ := call.Query.Text("format"); asked == export.EncodingJSON {
		encoding, media = export.EncodingJSON, "application/json"
	}
	file, _, err := h.Eggs.Export(ctx, call.Subject, id, export.Options{Format: export.FormatPLCNv3}, encoding)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Raw: &core.Raw{MediaType: media, Length: int64(len(file)), Body: bytes.NewReader(file)}}, nil
}

// ImportEgg is A50: preview and confirmation of the native import in one
// request. A file whose UUID an egg has already replaces the definition of
// this egg, which the native import offers first, too.
func (h *Handler) ImportEgg(ctx context.Context, call *core.Call) (core.Reply, error) {
	file, err := io.ReadAll(call.RawBody)
	if err != nil {
		return core.Reply{}, err
	}
	preview, err := h.Eggs.ImportContent(ctx, call.Subject, file)
	if err != nil {
		return core.Reply{}, err
	}
	saved, err := h.confirmImport(ctx, call, preview)
	if err != nil {
		// Nobody can confirm it later, and a user has only a few previews.
		if err := h.Eggs.DiscardImport(context.WithoutCancel(ctx), call.Subject, preview.ID); err != nil {
			h.Logger.LogAttrs(ctx, slog.LevelWarn, "compat: import preview not discarded", slog.String("error", err.Error()))
		}
		return core.Reply{}, err
	}
	return h.egg(ctx, call, saved.ID)
}

func (h *Handler) confirmImport(ctx context.Context, call *core.Call, preview eggs.Preview) (eggs.Egg, error) {
	if preview.ErrorCount > 0 {
		return eggs.Egg{}, refusedImport(preview)
	}
	in := eggs.ConfirmInput{}
	if preview.Match != nil {
		in.ExpectedVersion = &preview.Match.Version
	}
	saved, _, err := h.Eggs.Confirm(ctx, call.Subject, preview.ID, in)
	return saved, err
}

// refusedImport names what the importer could not read.
func refusedImport(preview eggs.Preview) error {
	failure := &core.Failure{Err: problem.New(apierrors.EggImportInvalid, "")}
	for _, issue := range preview.Issues {
		if issue.Severity != importer.SeverityError {
			continue
		}
		field := "file"
		if p := issue.SourcePointer; p != nil && strings.Trim(*p, "/") != "" {
			field = strings.ReplaceAll(strings.Trim(*p, "/"), "/", ".")
		}
		failure.Fields = append(failure.Fields, core.Invalid{Field: field, Rule: issue.Code, Detail: issue.Detail})
	}
	return failure
}

// DeleteEgg is A51.
func (h *Handler) DeleteEgg(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Egg, "egg")
	if err != nil {
		return core.Reply{}, err
	}
	return h.deleteEgg(ctx, call, id)
}

// DeleteEggByUUID is A52.
func (h *Handler) DeleteEggByUUID(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, ok := identity.Native(ids.Egg, call.Params["uuid"])
	if !ok {
		return core.Reply{}, errNotFound
	}
	return h.deleteEgg(ctx, call, id)
}

func (h *Handler) deleteEgg(ctx context.Context, call *core.Call, id string) (core.Reply, error) {
	if err := h.Eggs.Delete(ctx, call.Subject, id); err != nil {
		return core.Reply{}, err
	}
	h.retire(ctx, identity.Egg, id)
	return core.Reply{}, nil
}

// egg answers with one egg.
func (h *Handler) egg(ctx context.Context, call *core.Call, id string) (core.Reply, error) {
	items, err := h.applicationEggs(ctx, call, call.Query.Include, []string{id})
	if err != nil {
		return core.Reply{}, err
	}
	item, ok := items[id]
	if !ok {
		return core.Reply{}, errNotFound
	}
	return core.Reply{Body: item}, nil
}

// eggList answers with the eggs in the order of their numbers.
func (h *Handler) eggList(ctx context.Context, call *core.Call, nativeIDs []string) (core.Reply, error) {
	items, err := h.applicationEggs(ctx, call, call.Query.Include, nativeIDs)
	if err != nil {
		return core.Reply{}, err
	}
	list, err := pick(call, items, nativeIDs, eggNumber)
	return core.Reply{Body: compat.ApplicationEggList{Data: list}}, err
}

func eggNumber(e compat.ApplicationEggItem) int64 { return e.Attributes.ID }

// allEggs are the summaries of every egg.
func (h *Handler) allEggs(ctx context.Context, call *core.Call) ([]eggs.Summary, error) {
	return core.Walk(ctx, func(ctx context.Context, cursor string) ([]eggs.Summary, string, error) {
		page, more, err := h.Eggs.List(ctx, call.Subject, cursor, nativePage)
		if err != nil || !more {
			return page, "", err
		}
		return page, page[len(page)-1].ID, nil
	})
}

func eggIDs(list []eggs.Summary) []string {
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = e.ID
	}
	return out
}

// applicationEggs returns eggs by their native ID (see
// handler_related_servers.go).
func (h *Handler) applicationEggs(ctx context.Context, call *core.Call, next core.Includes, nativeIDs []string) (map[string]compat.ApplicationEggItem, error) {
	natives, files := map[string]eggs.Egg{}, map[string]eggFile{}
	var tags, variables []string
	for chunk := range slices.Chunk(distinct(nativeIDs), eggs.MaxEggsPerRead) {
		page, err := h.Eggs.GetMany(ctx, call.Subject, chunk)
		if err != nil {
			return nil, err
		}
		for id, e := range page {
			// A list of eggs has no pages upstream, and one definition can
			// have half a megabyte: they count before the next ones are read.
			file, size, err := upstreamEgg(call.Dialect, e)
			if err != nil {
				return nil, err
			}
			if err := call.Count(size); err != nil {
				return nil, err
			}
			natives[id], files[id] = e, file
			tags = append(tags, nestTags(e.Definition.Tags)...)
			for _, v := range e.Definition.Variables {
				variables = append(variables, variableID(id, v.EnvName))
			}
		}
	}
	known := keys(natives)
	numbers, err := h.Identity.Assign(ctx, identity.Egg, known...)
	if err != nil {
		return nil, err
	}
	nests, err := h.Identity.Assign(ctx, identity.Nest, tags...)
	if err != nil {
		return nil, err
	}
	variableNumbers, err := h.Identity.Assign(ctx, identity.EggVariable, variables...)
	if err != nil {
		return nil, err
	}
	nestItems := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationNestItem, error) {
		return h.applicationNests(ctx, call, next, tags)
	})
	serversOf := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationServerList, error) {
		return h.serversOfEggs(ctx, call, next, natives)
	})
	out := make(map[string]compat.ApplicationEggItem, len(natives))
	for id, e := range natives {
		file := files[id]
		egg, err := file.attributes(call.Dialect, e)
		if err != nil {
			return nil, err
		}
		nest, nestID, _ := identity.Lowest(nests, nestTags(e.Definition.Tags))
		egg.ID, egg.Nest = numbers[id].Number, nestID.Number

		var rel compat.ApplicationEggRelationships
		if rel.Nest, err = core.Relate(ctx, next, "nest", one(nestItems, nest)); err != nil {
			return nil, err
		}
		if rel.Servers, err = core.Relate(ctx, next, "servers", one(serversOf, id)); err != nil {
			return nil, err
		}
		rel.Variables, err = core.Relate(ctx, next, "variables", func(context.Context, core.Includes) (compat.ApplicationEggVariableList, error) {
			return file.variables(call.Dialect, e, egg.ID, variableNumbers)
		})
		if err != nil {
			return nil, err
		}
		if rel.Config, err = withheld(ctx, next, "config"); err != nil {
			return nil, err
		}
		if rel.Script, err = withheld(ctx, next, "script"); err != nil {
			return nil, err
		}
		if rel != (compat.ApplicationEggRelationships{}) {
			egg.Relationships = &rel
		}
		out[id] = compat.ApplicationEggItem{Attributes: egg}
	}
	return out, nil
}

// variableID is the native ID of a variable for package identity.
func variableID(egg, envName string) string { return egg + "/" + envName }

// serversOfEggs are the servers of each egg that the key may read.
func (h *Handler) serversOfEggs(ctx context.Context, call *core.Call, next core.Includes, natives map[string]eggs.Egg) (map[string]compat.ApplicationServerList, error) {
	groups := make(map[string][]string, len(natives))
	for id, e := range natives {
		groups[id] = nil
		if e.ServerCount == 0 {
			continue
		}
		list, err := h.serverIDs(ctx, call, servers.AdminListFilter{EggID: &id})
		if err != nil {
			return nil, err
		}
		groups[id] = list
	}
	return h.serverLists(ctx, call, next, groups)
}

// eggFile are the members of the export file of an egg that the API shows, too.
// The export has every conversion to the forms of the other panels.
type eggFile struct {
	Author          string   `json:"author"`
	DockerImages    ordered  `json:"docker_images"`
	FileDenylist    []string `json:"file_denylist"`
	Startup         string   `json:"startup"`
	StartupCommands ordered  `json:"startup_commands"`
	Config          struct {
		Files   string `json:"files"`
		Startup string `json:"startup"`
		Stop    string `json:"stop"`
	} `json:"config"`
	Scripts struct {
		Installation struct {
			Script     string `json:"script"`
			Container  string `json:"container"`
			Entrypoint string `json:"entrypoint"`
		} `json:"installation"`
	} `json:"scripts"`
	Variables []struct {
		Name         string          `json:"name"`
		Description  string          `json:"description"`
		EnvVariable  string          `json:"env_variable"`
		DefaultValue string          `json:"default_value"`
		UserViewable bool            `json:"user_viewable"`
		UserEditable bool            `json:"user_editable"`
		Rules        json.RawMessage `json:"rules"` // a text or a list
	} `json:"variables"`
}

// ordered is a JSON object of texts whose first member counts.
type ordered struct {
	values map[string]string
	first  string // the value of the first member
}

func (o *ordered) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &o.values); err != nil {
		return err
	}
	d, err := strictjson.NewDecoder(data, strictjson.Limits{MaxDepth: 1})
	if err != nil {
		return err
	}
	if _, err := d.Token(); err != nil || !d.More() {
		return err
	}
	name, err := d.Token()
	if text, ok := name.(string); ok {
		o.first = o.values[text]
	}
	return err
}

// upstreamEgg renders the export file of e in the format of the dialect and
// returns its members and its size. Hidden defaults are in it: who may read
// an egg sees them natively, too.
func upstreamEgg(d compat.Dialect, e eggs.Egg) (eggFile, int, error) {
	format := export.FormatPTDLv2
	if d == compat.Pelican {
		format = export.FormatPLCNv3
	}
	raw, err := export.File(export.Input{Definition: e.Definition, ExportedAt: e.UpdatedAt}, export.Options{Format: format, IncludeHiddenDefaults: true}, export.EncodingJSON)
	var file eggFile
	if err == nil {
		err = json.Unmarshal(raw, &file)
	}
	if err != nil {
		return eggFile{}, 0, fmt.Errorf("compat: egg %s: %w", e.ID, err)
	}
	return file, len(raw), nil
}

// attributes are the egg without its numbers and relationships.
func (f eggFile) attributes(d compat.Dialect, e eggs.Egg) (compat.ApplicationEgg, error) {
	uuid, err := identity.UUID(e.ID)
	if err != nil {
		return compat.ApplicationEgg{}, err
	}
	files, errFiles := freeObject(f.Config.Files)
	startup, errStartup := freeObject(f.Config.Startup)
	if err := errors.Join(errFiles, errStartup); err != nil {
		return compat.ApplicationEgg{}, fmt.Errorf("compat: egg %s: %w", e.ID, err)
	}
	out := compat.ApplicationEgg{
		UUID: uuid, Name: e.Definition.Name, Author: f.Author, Description: e.Definition.Description,
		Features: orEmpty(e.Definition.Features), Tags: orEmpty(e.Definition.Tags),
		DockerImage: f.DockerImages.first, DockerImages: f.DockerImages.values,
		Config:  compat.EggConfig{Files: files, Startup: startup, Stop: f.Config.Stop, FileDenylist: orEmpty(f.FileDenylist)},
		Startup: f.Startup, StartupCommands: f.StartupCommands.values,
		Script:    compat.EggScript{Privileged: true, Entry: f.Scripts.Installation.Entrypoint, Container: f.Scripts.Installation.Container},
		CreatedAt: e.CreatedAt, UpdatedAt: e.UpdatedAt,
	}
	if d == compat.Pelican {
		out.Startup = f.StartupCommands.first
	}
	if e.Definition.Install != nil {
		out.Script.Install = &f.Scripts.Installation.Script
	}
	return out, nil
}

// variables are the variables of the egg with the number.
func (f eggFile) variables(d compat.Dialect, e eggs.Egg, egg int64, numbers map[string]identity.ID) (compat.ApplicationEggVariableList, error) {
	out := compat.ApplicationEggVariableList{Data: []compat.ApplicationEggVariableItem{}}
	for i, v := range f.Variables {
		item := compat.ApplicationEggVariable{
			ID: numbers[variableID(e.ID, v.EnvVariable)].Number, EggID: egg, Name: v.Name, Description: v.Description, EnvVariable: v.EnvVariable,
			DefaultValue: v.DefaultValue, UserViewable: v.UserViewable, UserEditable: v.UserEditable, Sort: int64(i + 1),
			CreatedAt: e.CreatedAt, UpdatedAt: e.UpdatedAt,
		}
		target := any(&item.RulesPterodactyl)
		if d == compat.Pelican {
			target = &item.RulesPelican
		}
		if err := json.Unmarshal(v.Rules, target); err != nil {
			return compat.ApplicationEggVariableList{}, fmt.Errorf("compat: egg %s: %w", e.ID, err)
		}
		out.Data = append(out.Data, compat.ApplicationEggVariableItem{Attributes: item})
	}
	return out, nil
}

// freeObject reads the JSON text of an object and keeps its numbers.
func freeObject(text string) (map[string]any, error) {
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	out := map[string]any{}
	return out, d.Decode(&out)
}
