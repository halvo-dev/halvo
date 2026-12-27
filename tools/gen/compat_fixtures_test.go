package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/compat"
)

const compatFixtureRoot = "../../test/compat/testdata"

// compatFixture is one recorded answer of an upstream panel (TASK-0617).
type compatFixture struct {
	Case     string `json:"case"`
	Dialect  string `json:"dialect"`
	ID       string `json:"id"`
	ErrorRow string `json:"error_row"`
	Request  struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Query  string `json:"query"`
		Body   any    `json:"body"`
	} `json:"request"`
	Response struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    any               `json:"body"`
	} `json:"response"`
}

func (f compatFixture) name() string { return f.ID + "/" + f.Case }

func (f compatFixture) dialect() (string, compat.Dialect) {
	if strings.HasPrefix(f.Dialect, pelican) {
		return pelican, compat.Pelican
	}
	return pterodactyl, compat.Pterodactyl
}

func compatJSONValue(t *testing.T, data []byte, target any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		t.Fatal(err)
	}
}

func compatFixtures(t *testing.T) []compatFixture {
	t.Helper()
	files, err := filepath.Glob(compatFixtureRoot + "/*/*/*.json")
	if err != nil || len(files) < 500 {
		t.Fatalf("%d fixtures: %v", len(files), err)
	}
	fixtures := make([]compatFixture, len(files))
	for i, file := range files {
		data, err := os.ReadFile(file) //nolint:gosec // a fixture of this repository
		if err != nil {
			t.Fatal(err)
		}
		compatJSONValue(t, data, &fixtures[i])
	}
	return fixtures
}

// realCompat parses the contract of the repository.
func realCompat(t *testing.T) compatContract {
	t.Helper()
	contract, err := parseCompat(realInputs(t).compat, realCompatNative(t))
	if err != nil {
		t.Fatal(err)
	}
	return contract
}

// compatCheck validates a recorded value against the contract for a dialect.
type compatCheck struct {
	contract compatContract
	dialect  string
	request  bool
	problems []string
	seen     *compatSeen // nil: not counted
}

// compatSeen counts what the recordings have, by "dialect Schema" and
// "dialect Schema.field".
type compatSeen struct{ objects, present, null map[string]int }

func (c *compatCheck) fail(path, format string, args ...any) {
	c.problems = append(c.problems, path+": "+fmt.Sprintf(format, args...))
}

func (c *compatCheck) object(name string, value any, path string) {
	schema := c.contract.schema(name)
	members, ok := value.(map[string]any)
	if schema == nil || !ok {
		c.fail(path, "%s expected, got %T", name, value)
		return
	}
	if c.seen != nil {
		c.seen.objects[c.dialect+" "+name]++
		for key, member := range members {
			c.seen.present[c.dialect+" "+name+"."+key]++
			if member == nil {
				c.seen.null[c.dialect+" "+name+"."+key]++
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(members)) {
		property := schema.property(key)
		if property == nil || property.Dialects != nil && !slices.Contains(property.Dialects, c.dialect) {
			c.fail(path+"."+key, "not in %s", name)
			continue
		}
		c.property(*property, members[key], path+"."+key)
	}
	for _, property := range schema.Properties {
		_, present := members[property.Name]
		here := property.Dialects == nil || slices.Contains(property.Dialects, c.dialect)
		needed := property.Required && !property.Addition || slices.Contains(property.RequiredIn, c.dialect)
		if !present && here && needed {
			c.fail(path+"."+property.Name, "missing")
		}
	}
}

func (c *compatCheck) property(property compatProperty, value any, path string) {
	if property.Relation && isNullResource(value) {
		return
	}
	if property.Relation && property.Type.Ref == compatNullResource {
		c.fail(path, "%s expected", compatNullResource)
		return
	}
	if list, ok := value.([]any); ok && len(list) == 0 && slices.Contains(property.EmptyList, c.dialect) {
		return
	}
	if object, ok := value.(map[string]any); ok && len(object) == 0 && slices.Contains(property.EmptyList, c.dialect) {
		c.fail(path, "an empty object is a list here")
	}
	c.value(property.Type, value, path)
}

func isNullResource(value any) bool {
	object, ok := value.(map[string]any)
	return ok && len(object) == 2 && object["object"] == "null_resource" && object["attributes"] == nil
}

func (c *compatCheck) value(t compatType, value any, path string) {
	if value == nil {
		if !t.Nullable && t.Kind != "any" {
			c.fail(path, "null")
		}
		return
	}
	valid := true
	switch t.Kind {
	case "any":
	case "ref":
		c.object(t.Ref, value, path)
	case "const":
		valid = value == t.Const
	case "string":
		text, ok := value.(string)
		valid = ok && (len(t.Enum) == 0 || slices.Contains(t.Enum, text))
		if valid && (t.Atom || t.Micro) {
			layout := "2006-01-02T15:04:05+00:00"
			if t.Micro {
				layout = "2006-01-02T15:04:05.000000Z"
			}
			_, err := time.Parse(layout, text)
			valid = err == nil
		}
	case "integer":
		number, ok := value.(json.Number)
		_, err := number.Int64()
		valid = ok && err == nil
	case "number":
		_, valid = value.(json.Number)
	case "boolean":
		_, valid = value.(bool)
	case "array":
		list, ok := value.([]any)
		valid = ok
		for i, item := range list {
			c.value(*t.Elem, item, path+"."+strconv.Itoa(i))
		}
	case "map":
		object, ok := value.(map[string]any)
		valid = ok
		for key, item := range object {
			c.value(*t.Elem, item, path+"."+key)
		}
	case "oneOf":
		for _, branch := range t.Branches {
			if branch.Dialect == c.dialect {
				c.value(branch.Type, value, path)
			}
		}
	default:
		valid = false
	}
	if !valid {
		c.fail(path, "%s expected, got %T %v", t.Kind, value, value)
	}
}

// compatFixtureExceptions are the differences between a successful recording
// and the contract, and why. An entry that is not needed fails the test.
var compatFixtureExceptions = map[string]string{
	"pelican A13/create: response.attributes.description: missing":       "only this answer lacks what was not in the request",
	"pelican A13/create: response.attributes.daemon_sftp_alias: missing": "only this answer lacks what was not in the request",
	"pelican A13/create: response.attributes.daemon_config: missing":     "only this answer lacks what was not in the request",
	`pelican A47/page-2: query: unknown parameter "page"`:                "the panel ignores it: the list has no pages",
	`pelican A47/page-2: query: unknown parameter "per_page"`:            "the panel ignores it: the list has no pages",
}

// Task: TASK-0526 AC-03. Every recording of a mapped route has the status, the
// envelope, the fields and the types of the contract, and the generated types
// write the same JSON.
func TestCompatContractMatchesFixtures(t *testing.T) {
	contract := realCompat(t)
	generated := map[string]compat.Route{}
	for _, route := range compat.Routes() {
		generated[route.ID] = route
	}
	seen, used := map[string]bool{}, map[string]bool{}
	for _, fixture := range compatFixtures(t) {
		op, ok := contract.operations[fixture.ID]
		if !ok || fixture.Response.Status >= 300 {
			continue
		}
		name, dialect := fixture.dialect()
		label := name + " " + fixture.name()
		seen[name+" "+fixture.ID] = true
		problems := checkCompatFixture(contract, op, fixture, name, nil)
		if len(problems) == 0 && op.Response != "" {
			problems = checkCompatRoundTrip(contract, generated[fixture.ID], fixture, name, dialect)
		}
		for _, problem := range problems {
			if _, ok := compatFixtureExceptions[label+": "+problem]; ok {
				used[label+": "+problem] = true
				continue
			}
			t.Errorf("%s: %s", label, problem)
		}
	}
	for _, route := range contract.routes {
		for _, dialect := range route.Dialects {
			if route.mapped() && !seen[dialect+" "+route.ID] {
				t.Errorf("%s %s: mapped, but there is no recording", dialect, route.ID)
			}
		}
	}
	for label := range compatFixtureExceptions {
		if !used[label] {
			t.Errorf("%s: the exception is not needed", label)
		}
	}
}

func checkCompatFixture(contract compatContract, op compatOperation, fixture compatFixture, dialect string, seen *compatSeen) []string {
	if fixture.Response.Status != op.Status {
		return []string{fmt.Sprintf("status %d, the contract has %d", fixture.Response.Status, op.Status)}
	}
	answer := compatCheck{contract: contract, dialect: dialect, seen: seen}
	switch op.Response {
	case "":
		if fixture.Response.Body != nil && op.ResponseRaw == nil {
			answer.fail("response", "a body, but the contract has none")
		}
	case compatEmptyArray:
		if list, ok := fixture.Response.Body.([]any); !ok || len(list) != 0 {
			answer.fail("response", "an empty list expected")
		}
	default:
		answer.object(op.Response, fixture.Response.Body, "response")
	}
	request := compatCheck{contract: contract, dialect: dialect, request: true, seen: seen}
	if op.Request != "" && fixture.Request.Body != nil {
		request.object(op.Request, fixture.Request.Body, "request")
	}
	for pair := range strings.SplitSeq(fixture.Request.Query, "&") {
		key, _, _ := strings.Cut(pair, "=")
		if key != "" && !slices.ContainsFunc(op.Parameters, func(p compatParameter) bool {
			return p.In == "query" && p.Name == key && (p.Dialects == nil || slices.Contains(p.Dialects, dialect))
		}) {
			request.fail("query", "unknown parameter %q", key)
		}
	}
	return append(answer.problems, request.problems...)
}

// checkCompatRoundTrip reads the recording into the generated type and writes
// it again. The rest are the fields that only one side has on purpose.
func checkCompatRoundTrip(contract compatContract, route compat.Route, fixture compatFixture, dialect string, set compat.Dialect) []string {
	target := reflect.New(reflect.TypeOf(route.Response)).Elem()
	compatDecode(target, fixture.Response.Body, set)
	written, err := compat.Encode(set, target.Interface())
	if err != nil {
		return []string{err.Error()}
	}
	var got any
	decoder := json.NewDecoder(bytes.NewReader(written))
	decoder.UseNumber()
	if err := decoder.Decode(&got); err != nil {
		return []string{err.Error()}
	}
	want := contract.withoutUpstreamOnly(contract.operations[fixture.ID].Response, fixture.Response.Body, dialect)
	var problems []string
	compatDiff(want, got, "response", &problems)
	return problems
}

// compatLooser are the answers that may be more than the recordings show: a
// field that was always there and is optional, or never null and may be null.
var compatLooser = map[string]string{
	"pelican ErrorMeta.rule: optional":             "a refusal of Halvo that no rule of the upstream panel has",
	"pelican ErrorMeta.source_field: optional":     "a refusal that is not about one field",
	"pterodactyl ErrorMeta.rule: optional":         "a refusal of Halvo that no rule of the upstream panel has",
	"pterodactyl ErrorMeta.source_field: optional": "a refusal that is not about one field",
	"ServerFeatureLimits.allocations: nullable":    "null is native: the users of the server add none",
	"ApplicationServer.allocation: nullable":       "a server of Halvo can be without a port",
	"ApplicationLocation.long: nullable":           "a tag of a node without a text",
	"ApplicationNest.description: nullable":        "a tag of an egg has no text",
	"EggScript.install: nullable":                  "an egg without an install script",
	"Schedule.next_run_at: nullable":               "a schedule that is off",
}

// Task: TASK-0526 AC-03. The recordings also say what a client can rely on: a
// contract that drops required or adds null is looser than the panel was, and
// needs a reason. A request field that nobody recorded names its source.
func TestCompatContractIsNotLooserThanFixtures(t *testing.T) {
	contract := realCompat(t)
	seen := &compatSeen{map[string]int{}, map[string]int{}, map[string]int{}}
	requests := map[string]bool{}
	var request func(string)
	request = func(name string) {
		if name == "" || requests[name] {
			return
		}
		requests[name] = true
		for _, property := range contract.schema(name).Properties {
			for _, ref := range property.Type.refs() {
				request(ref)
			}
		}
	}
	for _, op := range contract.operations {
		request(op.Request)
	}
	for _, fixture := range compatFixtures(t) {
		dialect, _ := fixture.dialect()
		if op, ok := contract.operations[fixture.ID]; ok && fixture.Response.Status < 300 {
			checkCompatFixture(contract, op, fixture, dialect, seen)
		} else if fixture.Response.Status >= 400 && fixture.Response.Body != nil {
			check := compatCheck{contract: contract, dialect: dialect, seen: seen}
			check.object(compatErrorSchema, fixture.Response.Body, "response")
		}
	}
	used := map[string]bool{}
	loose := func(label string) {
		if _, ok := compatLooser[label]; ok {
			used[label] = true
			return
		}
		t.Errorf("%s, but the recordings do not show it", label)
	}
	for _, schema := range contract.schemas {
		for _, property := range schema.Properties {
			dialects := property.Dialects
			if dialects == nil {
				dialects = compatDialects
			}
			present, null := 0, 0
			for _, dialect := range dialects {
				label := dialect + " " + schema.Name + "." + property.Name
				present, null = present+seen.present[label], null+seen.null[label]
				objects := seen.objects[dialect+" "+schema.Name]
				optional := !property.Required && !slices.Contains(property.RequiredIn, dialect)
				if !requests[schema.Name] && optional && !property.Relation && !property.Addition && objects > 0 && seen.present[label] == objects {
					loose(label + ": optional")
				}
			}
			if !requests[schema.Name] && property.Type.Nullable && present > 0 && null == 0 {
				loose(schema.Name + "." + property.Name + ": nullable")
			}
			if requests[schema.Name] && present == 0 && !strings.Contains(property.Doc, "not recorded") {
				t.Errorf("%s.%s: no recording has the field and no text names its source", schema.Name, property.Name)
			}
			if requests[schema.Name] && present > 0 && strings.Contains(property.Doc, "not recorded") {
				t.Errorf("%s.%s: the field is recorded", schema.Name, property.Name)
			}
		}
	}
	for label := range compatLooser {
		if !used[label] {
			t.Errorf("%s: the exception is not needed", label)
		}
	}
}

func (c compatContract) withoutUpstreamOnly(name string, value any, dialect string) any {
	schema := c.schema(name)
	object, ok := value.(map[string]any)
	if schema == nil || !ok {
		return value
	}
	kept := map[string]any{}
	for key, member := range object {
		property := schema.property(key)
		if property.UpstreamOnly {
			continue
		}
		kept[key] = c.trim(property.Type, member, dialect)
	}
	return kept
}

func (c compatContract) trim(t compatType, value any, dialect string) any {
	switch {
	case isNullResource(value):
		return value
	case t.Kind == "ref":
		return c.withoutUpstreamOnly(t.Ref, value, dialect)
	case t.Kind == "array" && t.Elem.Kind == "ref":
		var list []any
		for _, item := range value.([]any) {
			list = append(list, c.withoutUpstreamOnly(t.Elem.Ref, item, dialect))
		}
		return list
	}
	return value
}

func compatDiff(want, got any, path string, problems *[]string) {
	switch want := want.(type) {
	case map[string]any:
		object, ok := got.(map[string]any)
		if !ok {
			*problems = append(*problems, fmt.Sprintf("%s: written as %T", path, got))
			return
		}
		keys := map[string]bool{}
		for key := range want {
			keys[key] = true
		}
		for key := range object {
			keys[key] = true
		}
		for _, key := range slices.Sorted(maps.Keys(keys)) {
			_, recorded := want[key]
			_, written := object[key]
			if recorded != written {
				*problems = append(*problems, fmt.Sprintf("%s.%s: recorded %v, written %v", path, key, recorded, written))
				continue
			}
			compatDiff(want[key], object[key], path+"."+key, problems)
		}
	case []any:
		list, ok := got.([]any)
		if !ok || len(list) != len(want) {
			*problems = append(*problems, fmt.Sprintf("%s: written as %v", path, got))
			return
		}
		for i := range want {
			compatDiff(want[i], list[i], path+"."+strconv.Itoa(i), problems)
		}
	case json.Number:
		number, ok := got.(json.Number)
		a, errA := want.Float64()
		b, errB := number.Float64()
		if !ok || errA != nil || errB != nil || a != b {
			*problems = append(*problems, fmt.Sprintf("%s: %v written as %v", path, want, got))
		}
	default:
		if want != got {
			*problems = append(*problems, fmt.Sprintf("%s: %v written as %v", path, want, got))
		}
	}
}

// compatDecode fills a generated answer from a recording by its compat tags.
// The recording was validated before, so a wrong type is a bug here.
func compatDecode(target reflect.Value, value any, dialect compat.Dialect) {
	if value == nil {
		return
	}
	switch target.Interface().(type) {
	case compat.EmptyArray:
		return
	case compat.Secret:
		target.Set(reflect.ValueOf(compat.NewSecret(value.(string))))
		return
	case time.Time:
		parsed, err := time.Parse(time.RFC3339Nano, value.(string))
		if err != nil {
			panic(err)
		}
		target.Set(reflect.ValueOf(parsed))
		return
	}
	switch target.Kind() {
	case reflect.Pointer:
		target.Set(reflect.New(target.Type().Elem()))
		if inner := target.Elem(); inner.Kind() == reflect.Struct && strings.HasPrefix(inner.Type().Name(), "Relation[") {
			if !isNullResource(value) {
				compatDecode(inner.Field(0), value, dialect)
			}
			return
		}
		compatDecode(target.Elem(), value, dialect)
	case reflect.Struct:
		object := value.(map[string]any)
		for i := range target.NumField() {
			tag := strings.Split(target.Type().Field(i).Tag.Get("compat"), ",")
			member, ok := object[tag[0]]
			other := dialect == compat.Pterodactyl && slices.Contains(tag, pelican) || dialect == compat.Pelican && slices.Contains(tag, pterodactyl)
			if ok && !other && target.Type().Field(i).Name != "_" {
				compatDecode(target.Field(i), member, dialect)
			}
		}
	case reflect.Slice:
		for _, item := range value.([]any) {
			element := reflect.New(target.Type().Elem()).Elem()
			compatDecode(element, item, dialect)
			target.Set(reflect.Append(target, element))
		}
	case reflect.Map:
		target.Set(reflect.MakeMap(target.Type()))
		object, _ := value.(map[string]any) // an empty object may be a list
		for key, item := range object {
			element := reflect.New(target.Type().Elem()).Elem()
			compatDecode(element, item, dialect)
			target.SetMapIndex(reflect.ValueOf(key), element)
		}
	case reflect.Interface:
		target.Set(reflect.ValueOf(value))
	case reflect.Bool:
		target.SetBool(isNullResource(value) || value.(bool))
	case reflect.Int64:
		number, _ := value.(json.Number).Int64()
		target.SetInt(number)
	case reflect.Float64:
		number, _ := value.(json.Number).Float64()
		target.SetFloat(number)
	case reflect.String:
		target.SetString(value.(string))
	default:
		panic("unexpected type " + target.Type().String())
	}
}

// compatUnclaimed are the recorded refusals that Halvo does not repeat.
var compatUnclaimed = map[string]string{
	"pelican A06/api-created-role":         "a fault: a role of the API cannot be assigned",
	"pelican A15/has-servers":              "the route is closed to every key",
	"pterodactyl A15/has-servers":          "the route is closed to every key",
	"pelican A76/api-created-role":         "a fault: a role of the API cannot be deleted",
	"pterodactyl A25/include-transfer":     "a fault: the include breaks the answer",
	"pterodactyl A25/transferring-include": "a fault: the include breaks the answer",
}

// compatDifferences are the recordings whose row says differs. The status is
// the recorded one, except where the panel reports a success (C22).
var compatDifferences = []string{
	"pelican A09/internal-error", "pelican A35/not-transferring", "pelican A36/daemon-offline", "pelican C22/offline",
	"pelican C23/daemon-offline", "pelican C28/daemon-offline", "pelican C29/not-found",
	"pterodactyl A09/internal-error", "pterodactyl C29/not-found", "pterodactyl C33/too-large",
}

func compatDetailPattern(detail string) *regexp.Regexp {
	if detail == "" {
		return regexp.MustCompile(`(?s)^.+$`)
	}
	return regexp.MustCompile("^" + regexp.MustCompile(`\\\{[a-z]+\\\}`).ReplaceAllString(regexp.QuoteMeta(detail), "(.+)") + "$")
}

// Task: TASK-0526 AC-04. Every recorded refusal has a row with its status,
// code and text; a row that differs says so, and really does.
func TestCompatErrorsMatchFixtures(t *testing.T) {
	contract := realCompat(t)
	recordings, differences, unclaimed := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, fixture := range compatFixtures(t) {
		dialect, _ := fixture.dialect()
		label := dialect + " " + fixture.name()
		var rows []compatErrorRow
		for _, row := range contract.errors {
			for _, recorded := range row.Recorded {
				if recorded == fixture.ErrorRow || recorded == fixture.name() {
					recordings[row.ID+" "+recorded] = true
					rows = append(rows, row)
				}
			}
		}
		claimed := len(rows) > 0
		if !claimed {
			if fixture.Response.Status < 300 {
				continue
			}
			rows = contract.errors
		}
		if _, ok := compatUnclaimed[label]; ok {
			unclaimed[label] = !claimed
			continue
		}
		matches := func(row compatErrorRow) bool {
			answer := row.answer(dialect)
			entry := compatFirstError(fixture)
			return fixture.Response.Status == answer.Status && entry["status"] == strconv.Itoa(answer.Status) &&
				entry["code"] == answer.Code && compatDetailPattern(answer.Detail).MatchString(fmt.Sprint(entry["detail"]))
		}
		if slices.ContainsFunc(rows, matches) {
			if fixture.Response.Body != nil {
				check := compatCheck{contract: contract, dialect: dialect}
				check.object(compatErrorSchema, fixture.Response.Body, "response")
				for _, problem := range check.problems {
					t.Errorf("%s: %s", label, problem)
				}
			}
			continue
		}
		explained := false
		for _, row := range rows {
			sameStatus := row.answer(dialect).Status == fixture.Response.Status || label == "pelican C22/offline"
			if claimed && row.Differs != "" && sameStatus {
				differences[row.ID], differences[label], explained = true, true, slices.Contains(compatDifferences, label)
			}
		}
		if !explained {
			t.Errorf("%s: %d %v has no row", label, fixture.Response.Status, compatFirstError(fixture))
		}
	}
	for _, row := range contract.errors {
		for _, recorded := range row.Recorded {
			if !recordings[row.ID+" "+recorded] {
				t.Errorf("row %s: there is no recording %s", row.ID, recorded)
			}
		}
		if row.Differs != "" && !differences[row.ID] {
			t.Errorf("row %s: does not differ from its recordings", row.ID)
		}
	}
	for _, label := range compatDifferences {
		if !differences[label] {
			t.Errorf("%s: does not differ", label)
		}
	}
	for label := range compatUnclaimed {
		if !unclaimed[label] {
			t.Errorf("%s: the exception is not needed", label)
		}
	}
}

func compatFirstError(fixture compatFixture) map[string]any {
	body, _ := fixture.Response.Body.(map[string]any)
	list, _ := body["errors"].([]any)
	if len(list) == 0 {
		return map[string]any{}
	}
	entry, _ := list[0].(map[string]any)
	return entry
}
