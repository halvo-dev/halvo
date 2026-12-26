package configfile

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// expiringContext passes its deadline after a number of checks.
type expiringContext struct {
	context.Context
	checks int
}

func (c *expiringContext) Err() error {
	if c.checks--; c.checks < 0 {
		return context.DeadlineExceeded
	}
	return nil
}

// lookupTree counts the member lookups, which are linear in a YAML mapping.
type lookupTree struct {
	yamlTree
	lookups *int
}

func (t lookupTree) member(n *yaml.Node, k string) (*yaml.Node, bool) {
	*t.lookups++
	return t.yamlTree.member(n, k)
}

// A final wildcard over a wide container does not look every member up again
// and stops when the deadline passes.
// Task: TASK-0562 negative case 1
func TestWildcardOverWideContainers(t *testing.T) {
	const width = 1000
	object, array := yamlTree{}.newObject(), &yaml.Node{Kind: yaml.SequenceNode}
	for i := range width {
		object.Content = append(object.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "k" + strconv.Itoa(i)}, yamlTree{}.newScalar("integer", "1"))
		array.Content = append(array.Content, yamlTree{}.newScalar("integer", "1"))
	}
	for name, root := range map[string]*yaml.Node{"object": object, "array": array} {
		t.Run(name, func(t *testing.T) {
			lookups := 0
			segments := []segment{{text: "*", wildcard: true, index: -1}}
			room := maxPathBytes
			paths, err := expand(context.Background(), lookupTree{lookups: &lookups}, root, segments, map[string]bool{}, &room)
			if err != nil || len(paths) != width || lookups != 0 {
				t.Errorf("%d paths, %d lookups, %v", len(paths), lookups, err)
			}
			room = maxPathBytes
			_, err = expand(&expiringContext{Context: context.Background(), checks: width / 2}, lookupTree{lookups: &lookups}, root, segments, map[string]bool{}, &room)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v after the deadline", err)
			}
		})
	}
}

// Edits that spell the same element of a missing array differently behave as
// on a present one: the first wins, in either order, and the next start
// accepts the file.
// Task: TASK-0562 AC-01
func TestFirstEditWinsOnMissingArray(t *testing.T) {
	two := func(first, second string) []Edit { return append(set1(first, "first"), set1(second, "second")...) }
	for _, c := range []struct {
		name  string
		edits []Edit
		want  string
	}{
		{"index first", two("l[0]", "l.0"), `{"l":["first"]}`},
		{"digits first", two("l.0", "l[0]"), `{"l":["first"]}`},
		{"leading zeros", two("l[0]", "l.00"), `{"l":["first"]}`},
		{"nested", two("l.0.0", "l[0][0]"), `{"l":[["first"]]}`},
		{"members of one element", two("l.0.b", "l[0].a"), `{"l":[{"b":"first","a":"second"}]}`},
		{"below a missing object", two("x.l.0", "x.l[0]"), `{"x":{"l":["first"]}}`},
		{"digits alone stay a name", set1("l.0", "first"), `{"l":{"0":"first"}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, parser := range []Parser{JSON, YAML} {
				got, err := Apply(context.Background(), parser, []byte("{}"), c.edits)
				if err != nil {
					t.Errorf("parser %d: %v", parser, err)
					continue
				}
				tree, err := decodeYAML(context.Background(), got) // JSON is YAML here
				if err != nil {
					t.Fatal(err)
				}
				want, err := decodeYAML(context.Background(), []byte(c.want))
				if err != nil {
					t.Fatal(err)
				}
				if a, b := plain(tree.Content[0]), plain(want.Content[0]); a != b {
					t.Errorf("parser %d: got %s, want %s", parser, a, b)
				}
				again, err := Apply(context.Background(), parser, got, c.edits)
				if err != nil || string(again) != string(got) {
					t.Errorf("parser %d: next start: %q, %v", parser, again, err)
				}
			}
		})
	}
}

// plain is the structure of a node without its style.
func plain(n *yaml.Node) string {
	if n.Kind == yaml.ScalarNode {
		return strconv.Quote(n.Value)
	}
	var parts []string
	for _, c := range n.Content {
		parts = append(parts, plain(c))
	}
	if n.Kind == yaml.SequenceNode {
		return "[" + strings.Join(parts, " ") + "]"
	}
	return "{" + strings.Join(parts, " ") + "}"
}

// A regex edit whose result is the current text changes nothing, whatever
// type the text would get.
// Task: TASK-0562 AC-01
func TestUnchangedRegexResultKeepsTheScalar(t *testing.T) {
	const j = `{"f":1.5,"s":"1024","b":"true","n":7}`
	const y = "f: 1.5\ns: \"1024\"\nb: 'true'\nn: 7 # seven\n"
	run(t, []parserCase{
		{name: "json", parser: JSON, in: j, edits: regexEdits("*", `^(.*)$`, "$1"), want: j},
		{name: "yaml", parser: YAML, in: y, edits: regexEdits("*", `^(.*)$`, "$1"), want: y},
		{name: "it still wins", parser: JSON, in: `{"a":"x"}`, edits: append(regexEdits("a", `x`, "x"), set1("a", "y")...), want: `{"a":"x"}`},
		{name: "a changed decimal number is a string", parser: YAML, in: "f: 1.5\n", edits: regexEdits("f", `^1`, "2"), want: "f: \"2.5\"\n"},
	})
}

// The number of matches is refused only when more of them could follow.
// Task: TASK-0562 negative case 1
func TestSingleExpensiveMatch(t *testing.T) {
	text := strings.Repeat("a", 8000)
	run(t, []parserCase{{name: "whole value", parser: YAML, in: "k: " + text + "\n", edits: regexEdits("k", `^(?:a{1,600})+$`, "b"), want: "k: b\n"}})
	_, err := Apply(context.Background(), YAML, []byte("k: "+text+"!\n"), regexEdits("k", `^(?:a{1,600})+`, "b"))
	if want := `config edit "k": config patch failed: regular expression needs too much work for the value`; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %s", err, want)
	}
}
