package servers

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// costly has a size of about 30,000: the longest value takes about 120 million
// steps.
var costly = "^" + strings.Repeat("x{0,1000}", 6)

func eggOf(vars ...format.Variable) format.Definition {
	d := format.TestServer()
	d.Variables = vars
	return d
}

func stringVar(env, def string, patterns ...string) format.Variable {
	return format.Variable{EnvName: env, Name: env, Default: def, UserAccess: "write", Rules: format.Rules{Type: "string", Patterns: patterns}}
}

// The update of an egg compiles each pattern once for all its servers, leaves
// out the variables whose rules stay the same, and stops at its bound.
//
// Task: TASK-0702 AC-02
func TestCheckStoredValues(t *testing.T) {
	t.Parallel()
	const n = 500
	servers, stored := make([]string, 0, n), map[string]map[string]string{}
	fill := func(value func(i int) string) {
		servers = servers[:0]
		for i := range n {
			id := "srv_" + strconv.Itoa(i)
			servers = append(servers, id)
			stored[id] = map[string]string{"A": value(i), "B": "b"}
		}
	}
	old := eggOf(stringVar("A", "", "^x"), stringVar("B", "", "^b$"))
	check := func(def format.Definition) (*format.Values, error) {
		v := format.NewStoredValues()
		return v, checkStoredValues(v, servers, stored, old, def)
	}

	fill(func(i int) string { return "x" + strconv.Itoa(i) })
	v, err := check(eggOf(stringVar("A", "", "^x[0-9]", "[0-9]$"), stringVar("B", "", "^b$"), stringVar("C", "c", "^c$")))
	if err != nil || v.Compiled() != 3 {
		t.Errorf("new rules for %d servers: %v, %d patterns compiled, want 3", n, err, v.Compiled())
	}
	if _, err := check(eggOf(stringVar("A", "", "^x[0-9]$"))); problem.CodeOf(err) != apierrors.EggUpdateIncompatible || !strings.Contains(fmt.Sprint(detail(err)), "server srv_10, variable A") {
		t.Errorf("a value that no longer fits: %v", detail(err))
	}

	// Long values and a costly pattern: far beyond any time that a
	// transaction may take.
	fill(func(i int) string { return strings.Repeat("x", format.MaxValueBytes-3) + strconv.Itoa(i) })
	v, err = check(eggOf(stringVar("A", "", costly)))
	if problem.CodeOf(err) != apierrors.EggUpdateIncompatible || !strings.Contains(detail(err), "variable A are too costly") || v.Compiled() != 1 {
		t.Errorf("beyond the bound: %q, %d patterns compiled", detail(err), v.Compiled())
	}
	old = eggOf(stringVar("A", "", costly))
	renamed := eggOf(stringVar("A", "", costly))
	renamed.Name = "Renamed"
	if v, err := check(renamed); err != nil || v.Compiled() != 0 {
		t.Errorf("an update with the same rules: %v, %d patterns compiled", detail(err), v.Compiled())
	}
}

func detail(err error) string {
	if p, ok := err.(*problem.Error); ok { //nolint:errorlint // returned as it is
		return p.Detail
	}
	return fmt.Sprint(err)
}

// A stored value beyond the bound survives: a request that leaves it alone or
// sends it again passes, and a change of the egg that cannot check it is
// refused instead of putting the default in its place.
//
// Task: TASK-0702 AC-01, AC-03
func TestStoredValueBeyondTheBound(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", format.MaxValueBytes)
	def := eggOf(stringVar("LONG", "", costly), stringVar("OTHER", "", "^o"))
	base := map[string]string{"LONG": long, "OTHER": "o"}
	merge := func(req map[string]string) (map[string]string, []string, error) {
		in := map[string]secret.Secret{}
		for k, v := range req {
			in[k] = secret.New(v)
		}
		return mergeValues(newValueCheck(), def, base, in)
	}

	merged, changed, err := merge(map[string]string{"LONG": long, "OTHER": "o2"})
	if err != nil || merged["LONG"] != long || len(changed) != 1 || changed[0] != "OTHER" {
		t.Errorf("the stored value sent again: %v, changed %v", err, changed)
	}
	_, _, err = merge(map[string]string{"LONG": long[1:], "OTHER": "o2"})
	if got := pointersOf(err); got != "/variables/LONG" || detail(err) != "The value of variable LONG is too long for the patterns of its egg." {
		t.Errorf("a new value beyond the bound: %q, %q", got, detail(err))
	}

	next := eggOf(stringVar("LONG", "default", costly+"a?"), stringVar("OTHER", "p", "^p"))
	if _, err := carryValues(newValueCheck(), def, next, base, nil); pointersOf(err) != "/variables/LONG" {
		t.Errorf("another egg: %v, want a refusal", err)
	}
	carried, err := carryValues(newValueCheck(), def, next, base, map[string]secret.Secret{"LONG": secret.New("x")})
	if err != nil || carried["OTHER"] != "p" {
		t.Errorf("another egg and another value: %v, %v", err, carried["OTHER"])
	}
}

func pointersOf(err error) string {
	p, ok := err.(*problem.Error) //nolint:errorlint // returned as it is
	if !ok {
		return ""
	}
	var out []string
	for _, f := range p.Fields {
		out = append(out, f.Pointer)
	}
	return strings.Join(out, " ")
}
