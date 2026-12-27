package record

import (
	"fmt"
	"slices"
	"strings"
)

// Coverage lists every gap between the inventory and the fixtures below dir:
// a mapped route or an error row without a fixture in a dialect it exists
// in, and a fixture whose request or answer does not fit its route.
func Coverage(dir string) ([]string, error) {
	fixtures, err := readAll(dir)
	if err != nil {
		return nil, err
	}
	var problems []string
	routes, rows := map[string]bool{}, map[string]bool{}
	for _, name := range sortedKeys(fixtures) {
		f := fixtures[name]
		text := func(path string) string { v, _ := lookup(f, path); return textOf(v) }
		id, dialect := text("id"), text("dialect")
		if want := dialect + "/" + id + "/" + text("case") + ".json"; name != want {
			problems = append(problems, fmt.Sprintf("%s: holds %s", name, want))
		}
		ok := strings.HasPrefix(text("response.status"), "2")
		row, isError := lookup(f, "error_row")
		if isError {
			rows[dialect+" "+textOf(row)] = true
		}
		r, known := RouteByID(id)
		if !known {
			if !isError || textOf(row) != id {
				problems = append(problems, fmt.Sprintf("%s: %s is neither a route nor its own error row", name, id))
			}
			continue
		}
		if !r.MatchesRoute(text("request.method"), strings.TrimPrefix(text("request.path"), "/api/")) {
			problems = append(problems, fmt.Sprintf("%s: %s %s is not a request to %s", name, text("request.method"), text("request.path"), id))
		}
		if ok {
			routes[dialect+" "+id] = true
		}
	}
	for _, d := range Dialects {
		for _, r := range Routes {
			if r.Status != NotApplicable && r.Dialects.Has(d) && !routes[d.Dir()+" "+r.ID] {
				problems = append(problems, fmt.Sprintf("%s: route %s %s %s has no fixture with a successful answer", d.Dir(), r.ID, r.Method, r.Path))
			}
		}
		for _, e := range ErrorRows {
			if e.Dialects.Has(d) && !rows[d.Dir()+" "+e.ID] {
				problems = append(problems, fmt.Sprintf("%s: error row %s (%s) has no fixture", d.Dir(), e.ID, e.Title))
			}
		}
	}
	for _, key := range sortedSet(rows) {
		_, id, _ := strings.Cut(key, " ")
		if !slices.ContainsFunc(ErrorRows, func(e ErrorRow) bool { return e.ID == id }) {
			problems = append(problems, "unknown error row "+id)
		}
	}
	return problems, nil
}

func sortedSet(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
