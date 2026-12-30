package core_test

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
)

// texts have every way in which encoding/json writes a character.
var texts = []string{"", "plain", "Größe 日本語 \U0001f600", "a\"b\\c/<d>&'", "\n\r\t\b\f\x00\x1f\x7f", "\xff\xc3", "\u2028\u2029\ufffd", strings.Repeat("line\n", 50)}

// fill gives v random values, relationships down to depth.
func fill(r *rand.Rand, v reflect.Value, depth int) {
	switch v.Interface().(type) {
	case time.Time:
		v.Set(reflect.ValueOf(time.Unix(r.Int64N(4e9), r.Int64N(1e9))))
		return
	case compat.Secret:
		v.Set(reflect.ValueOf(compat.NewSecret(texts[r.IntN(len(texts))])))
		return
	case map[string]any:
		if r.IntN(3) > 0 {
			v.Set(reflect.ValueOf([]map[string]any{{}, {"a": texts[r.IntN(len(texts))], "b<": []any{1.5, nil, true, map[string]any{}}}}[r.IntN(2)]))
		}
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if r.IntN(4) > 0 && (depth > 0 || v.Type().Elem().Kind() != reflect.Struct) {
			v.Set(reflect.New(v.Type().Elem()))
			fill(r, v.Elem(), depth-1)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Field(i).CanSet() {
				fill(r, v.Field(i), depth)
			}
		}
	case reflect.Slice:
		n := r.IntN(4)
		v.Set(reflect.MakeSlice(v.Type(), n, n))
		for i := range n {
			fill(r, v.Index(i), depth)
		}
	case reflect.Map:
		if n := r.IntN(3); n > 0 {
			v.Set(reflect.MakeMap(v.Type()))
			for i := range n {
				value := reflect.New(v.Type().Elem()).Elem()
				fill(r, value, depth)
				v.SetMapIndex(reflect.ValueOf(texts[i+1]).Convert(v.Type().Key()), value)
			}
		}
	case reflect.String:
		v.SetString(texts[r.IntN(len(texts))])
	case reflect.Bool:
		v.SetBool(r.IntN(2) == 0)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(r.Float64() * 1e6)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(r.Int64N(100) - 50)
	}
}

// The API measures an answer before it encodes it. The size is exactly the one
// that the encoder writes, for every type of an answer in both dialects.
//
// Task: TASK-0529 (S-07)
func TestAnswerSize(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // the same values in every run
	types, checked := map[reflect.Type]compat.Dialect{}, 0
	for _, route := range compat.Routes() {
		if route.Response != nil {
			types[reflect.TypeOf(route.Response)] |= route.Dialects
		}
	}
	for typ, dialects := range types {
		for _, d := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
			if !dialects.Has(d) {
				continue
			}
			for range 50 {
				v := reflect.New(typ).Elem()
				fill(r, v, 5)
				raw, err := compat.Encode(d, v.Interface())
				if err != nil {
					continue // null where the contract has none
				}
				checked++
				if !core.AnswerFits(d, v.Interface(), len(raw)) || core.AnswerFits(d, v.Interface(), len(raw)-1) {
					t.Fatalf("%s in %s: the measured size is not %d: %s", typ, d, len(raw), raw)
				}
			}
		}
	}
	if checked < 20*len(types) {
		t.Errorf("%d answers of %d types", checked, len(types))
	}
}

// A list that is in the answer under each of its items is small in memory and
// huge in the answer. The refusal comes before anything is encoded.
//
// Task: TASK-0529 (S-07)
func TestAttackAnswerOfItsOwnSquare(t *testing.T) {
	const n = 5000
	list := compat.ApplicationAllocationList{Data: make([]compat.ApplicationAllocationItem, n)}
	page := compat.ApplicationAllocationPage{Data: make([]compat.ApplicationAllocationItem, n)}
	node := compat.ApplicationNodeItem{Attributes: compat.ApplicationNode{Relationships: &compat.ApplicationNodeRelationships{Allocations: compat.Included(list)}}}
	for i := range n {
		page.Data[i].Attributes.Relationships = &compat.ApplicationAllocationRelationships{Node: compat.Included(node)}
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	res := coretest.FixtureOf(t, "pterodactyl A16/list").Replay(t, func(context.Context, *core.Call) (core.Reply, error) { return core.Reply{Body: page}, nil }, nil)
	runtime.ReadMemStats(&after)
	if res.Code != http.StatusBadRequest {
		t.Errorf("%d with %d bytes", res.Code, res.Body.Len())
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 16<<20 {
		t.Errorf("%d MiB for a refusal", used>>20)
	}
}

// What a handler counts while it loads is refused at the same limit.
func TestCountRefusesAtTheLimit(t *testing.T) {
	for _, tc := range []struct{ limit, status int }{{1016, http.StatusOK}, {1015, http.StatusBadRequest}} {
		res := coretest.FixtureOf(t, "pterodactyl A16/list").Replay(t, func(_ context.Context, call *core.Call) (core.Reply, error) {
			if err := call.Count(1000); err != nil {
				t.Errorf("limit %d: refused too early", tc.limit)
			}
			return core.Reply{Body: compat.ApplicationAllocationPage{Data: []compat.ApplicationAllocationItem{}}}, core.CountItems[[2]int64](call, 1)
		}, func(w *coretest.World) { w.Config.MaxAnswerBytes = tc.limit })
		if res.Code != tc.status {
			t.Errorf("limit %d: %d %s", tc.limit, res.Code, res.Body)
		}
	}
}

// A write that was carried out is never refused for the size of its answer: it
// answers without the relationships that the request asked for. This holds for
// every write route of the contract that has any, also for those that do not
// have a handler yet, whether the size shows while they load or at the end.
//
// Task: TASK-0529 (S-07)
func TestAttackAnswerOfAWriteIsNeverTooLarge(t *testing.T) {
	const limit = 10_000
	routes := 0
	for _, route := range compat.Routes() {
		var optional []string
		for _, include := range compat.Includes(route.Resource) {
			if !include.Default {
				optional = append(optional, include.Name)
			}
		}
		if route.Method == http.MethodGet || route.Response == nil || route.Mapping == compat.NotApplicable || len(optional) == 0 {
			continue
		}
		routes++
		for _, d := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
			if !route.Dialects.Has(d) {
				continue
			}
			// The answer with every relationship, and the one without.
			r := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // the same values in every run
			var full, plain any
			var want []byte
			for range 200 {
				v := reflect.New(reflect.TypeOf(route.Response)).Elem()
				fill(r, v, 5)
				bare := core.WithoutIncludes(route.Resource, v.Interface())
				raw, err := compat.Encode(d, bare)
				if _, fullErr := compat.Encode(d, v.Interface()); err == nil && fullErr == nil && len(raw) < limit && !core.AnswerFits(d, v.Interface(), len(raw)) {
					full, plain, want = v.Interface(), bare, raw
					break
				}
			}
			if full == nil {
				t.Errorf("%s in %s: no answer to test with", route.ID, d)
				continue
			}
			send := func(handler core.HandlerFunc, limit int) *httptest.ResponseRecorder {
				return ask{t: t, route: route.ID, query: "include=" + strings.Join(optional, ","), kind: d, limit: limit}.answer(handler)
			}
			check := func(when string, res *httptest.ResponseRecorder) {
				if res.Code != route.Status || !bytes.Equal(bytes.TrimSpace(res.Body.Bytes()), bytes.TrimSpace(want)) {
					t.Errorf("%s in %s, %s: %d %s, want %d %s", route.ID, d, when, res.Code, res.Body, route.Status, want)
				}
			}
			check("too large at the end", send(func(context.Context, *core.Call) (core.Reply, error) { return core.Reply{Body: full}, nil }, len(want)))

			loads, steps := 0, 0
			check("too large while it loads", send(func(ctx context.Context, call *core.Call) (core.Reply, error) {
				if err := call.Count(5 * limit); err != nil { // what the write itself needs
					return core.Reply{}, err
				}
				load := func(context.Context, core.Includes) (int, error) {
					loads++
					for range 1000 {
						steps++
						if err := call.Count(limit / 10); err != nil {
							return 0, fmt.Errorf("load: %w", err)
						}
					}
					return 0, nil
				}
				for _, include := range compat.Includes(route.Resource) {
					var got *compat.Relation[int]
					var err error
					switch {
					case include.Default || !include.Dialects.Has(d):
						continue
					case include.Condition != "":
						got, err = core.RelateIf(ctx, call.Query.Include, include.Name, true, load)
					default:
						got, err = core.Relate(ctx, call.Query.Include, include.Name, load)
					}
					if err != nil || got != nil {
						return core.Reply{}, fmt.Errorf("%s: %v, %w", include.Name, got, err)
					}
				}
				return core.Reply{Body: plain}, call.Count(5 * limit)
			}, limit))
			if loads != 1 || steps != 11 {
				t.Errorf("%s in %s: %d relationships loaded in %d steps, want to stop at the limit", route.ID, d, loads, steps)
			}
		}
	}
	if routes < 20 {
		t.Errorf("%d routes", routes)
	}
}
