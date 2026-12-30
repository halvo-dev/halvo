package servers

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/jvm"
)

// The reads that only the compatible client API needs (SPEC-0016, TASK-0530):
// a list that the caller filters and sorts itself, and the start command with
// its values.

// ListEveryState is ListStates over the servers of all users: those among
// them whose details the subject may read. Only a root admin gets more from
// it than from ListStates, so only they should ask; everybody else gets the
// servers of ListStates at the price of a walk over all of them. A page may
// have fewer servers than limit, also none, and still a next one.
func (s *Service) ListEveryState(ctx context.Context, subj authz.Subject, after string, limit int) (list []Server, next string, err error) {
	found, err := store.New(s.Pool).EveryServerID(ctx, store.EveryServerIDParams{After: after, Max: int64(limit) + 1})
	if err != nil {
		return nil, "", dbErr("every server", err)
	}
	if len(found) > limit {
		found = found[:limit]
		next = found[limit-1]
	}
	byID := make(map[string]Server, len(found))
	if err := s.addRows(ctx, byID, found); err != nil {
		return nil, "", dbErr("servers", err)
	}
	list, err = s.readable(ctx, subj, byID, slices.Sorted(maps.Keys(byID)))
	return list, next, err
}

// GetMany is Get for several servers, in the order of idList. A server that
// the subject may not see is absent, like one that does not exist.
func (s *Service) GetMany(ctx context.Context, subj authz.Subject, idList []string) ([]Server, error) {
	order := make([]string, 0, len(idList))
	for _, id := range idList {
		if ids.Valid(ids.Server, id) && !slices.Contains(order, id) {
			order = append(order, id)
		}
	}
	byID := make(map[string]Server, len(order))
	if err := s.addRows(ctx, byID, order); err != nil {
		return nil, dbErr("servers", err)
	}
	order = slices.DeleteFunc(order, func(id string) bool { _, ok := byID[id]; return !ok })
	list, err := s.readable(ctx, subj, byID, order)
	if err != nil {
		return nil, err
	}
	if err := s.decorate(ctx, s.Pool, list); err != nil {
		return nil, err
	}
	return list, s.personalize(ctx, s.Pool, subj, list)
}

// HiddenValue takes the place of a variable value that the reader of a start
// command may not see.
const HiddenValue = "[hidden]"

// MaxInvocationBytes bounds the text of a start command. Its line can have
// hundreds of placeholders, each for a value of up to 4 KiB: without a bound a
// list of such servers would be a hundred megabytes.
const MaxInvocationBytes = 16 << 10

// ClientStartup is what a user of the server sees of its startup.
type ClientStartup struct {
	EggID    string
	EggName  string
	Features []string
	// Image is the reference of the image in force.
	Image string
	// Invocation is the start command with its values in one line, for
	// display only. The value of a hidden variable is HiddenValue, and
	// without server.startup.read so is every value. It has at most
	// MaxInvocationBytes; a longer one ends with an ellipsis.
	Invocation string
	// Variables are the read and write variables, nil without
	// server.startup.read.
	Variables []StartupVariable
}

// ClientStartups returns the startup of every server of list by its ID. The
// servers come from Get, GetMany or List, which fill the primary allocation;
// one that the subject may not see is absent. It costs a fixed number of
// queries for each egg and node, independent of the number of servers.
func (s *Service) ClientStartups(ctx context.Context, subj authz.Subject, list []Server) (map[string]ClientStartup, error) {
	idList := make([]string, 0, len(list))
	for _, srv := range list {
		idList = append(idList, srv.ID)
	}
	rows, err := store.New(s.Pool).ServersVariables(ctx, idList)
	if err != nil {
		return nil, dbErr("server variables", err)
	}
	stored := map[string]map[string]string{}
	for _, r := range rows {
		if stored[r.ServerID] == nil {
			stored[r.ServerID] = map[string]string{}
		}
		stored[r.ServerID][r.EnvName] = r.Value
	}
	defs, nodes := map[string]format.Definition{}, map[string]infra.Resources{}
	out := make(map[string]ClientStartup, len(list))
	for _, srv := range list {
		if !s.Authz.Has(ctx, subj, permissions.ServerDetailsRead, srv.resource()) {
			continue
		}
		readsStartup, err := s.holds(ctx, subj, srv, permissions.ServerStartupRead)
		if err != nil {
			return nil, err
		}
		def, ok := defs[srv.EggID]
		if !ok {
			if def, err = s.definitionOf(ctx, srv.EggID); err != nil {
				return nil, err
			}
			defs[srv.EggID] = def
		}
		r, ok := nodes[srv.NodeID]
		if !ok {
			if r, err = s.Infra.NodeResources(ctx, s.Pool, srv.NodeID); err != nil {
				return nil, err
			}
			nodes[srv.NodeID] = r
		}
		values := withDefaults(def, stored[srv.ID])
		view := ClientStartup{EggID: srv.EggID, EggName: def.Name, Features: append([]string{}, def.Features...), Image: specImage(def, srv)}
		if readsStartup {
			view.Variables = startupView(srv, def, values).Variables
		}
		for _, v := range def.Variables {
			if !readsStartup || !clientVariable(v) {
				values[v.EnvName] = HiddenValue
			}
		}
		view.Invocation = invocation(def, srv, values, r)
		out[srv.ID] = view
	}
	return out, nil
}

// holds reports whether the subject has a permission on srv, and an error
// only when it cannot be decided.
func (s *Service) holds(ctx context.Context, subj authz.Subject, srv Server, p permissions.Permission) (bool, error) {
	err := s.Authz.Check(ctx, subj, p, srv.resource())
	if errors.Is(err, authz.ErrDenied) {
		return false, nil
	}
	return err == nil, err
}

// definitionOf reads an egg without a lock, like the server view. A server
// from before the eggs has the definition of the test server.
func (s *Service) definitionOf(ctx context.Context, eggID string) (format.Definition, error) {
	e, err := s.Eggs.Load(ctx, s.Pool, eggID)
	switch {
	case err == nil:
		return e.Definition, nil
	case eggID == eggs.TestServerEggID && problem.CodeOf(err) == apierrors.NotFound:
		return format.TestServer(), nil
	}
	return format.Definition{}, err
}

// invocation renders the startup of srv like the daemon does, in one pass
// (S-05), and joins the arguments with spaces. It is a text to read: nothing
// ever runs it. In shell mode the daemon puts no value into the line; here
// the values take their places, so that the reader sees them.
func invocation(def format.Definition, srv Server, values map[string]string, r infra.Resources) string {
	if p := srv.Extra.PrimaryAllocation(); p != nil {
		srv.renderPrimaryIP, srv.renderPrimaryPort = p.IP, p.Port
	}
	// A plan that no longer computes has no flags to show.
	plan, err := jvm.Compute(planInput(def, srv.ImageLabel, srv.Limits, srv.CPU, srv.JVM, r))
	if err != nil {
		plan = jvm.Plan{HeapMiB: HeapMiB(def, srv, r)}
	}
	render := renderContext(srv, values, plan)
	var line strings.Builder
	gap := ""
	for _, a := range startupArgv(def, srv) {
		splice := format.IsSplice(a, format.StartupElement, def.JVM())
		if splice && len(plan.Flags) == 0 {
			continue
		}
		line.WriteString(gap)
		gap = " "
		if splice {
			line.WriteString(strings.Join(plan.Flags, " "))
			continue
		}
		renderTo(&line, a, render, MaxInvocationBytes)
	}
	return shortened(line.String(), MaxInvocationBytes)
}

// shortened is text, or as much of it as fits into limit bytes with an
// ellipsis at the end.
func shortened(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	const more = "…"
	end := limit - len(more)
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + more
}
