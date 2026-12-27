package main

import (
	"fmt"
	"io"
	"slices"
	"strconv"

	"go.yaml.in/yaml/v4"
)

// Keep the public schema usable by non-Go clients without duplicating the
// catalog silently: any code/type/status drift fails generation.
func checkProblemEnums(r io.Reader, entries []errorEntry) error {
	data, err := readAtMost(r, maxOpenAPIBytes)
	if err != nil {
		return err
	}
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string
				Properties map[string]struct{ Enum []yaml.Node }
			}
		}
	}
	if err := yaml.Load(data, &spec); err != nil {
		return err
	}
	problem, ok := spec.Components.Schemas["Problem"]
	if !ok {
		return fmt.Errorf("missing OpenAPI Problem schema")
	}
	for _, field := range []string{"type", "title", "status", "code"} {
		if !slices.Contains(problem.Required, field) {
			return fmt.Errorf("problem schema must require %s", field)
		}
	}
	want := map[string][]string{}
	for _, entry := range entries {
		want["code"] = append(want["code"], entry.Code)
		want["type"] = append(want["type"], entry.Type)
		want["status"] = append(want["status"], strconv.Itoa(entry.Status))
	}
	for field, expected := range want {
		var actual []string
		for _, node := range problem.Properties[field].Enum {
			tag := "!!str"
			if field == "status" {
				tag = "!!int"
			}
			if node.Kind != yaml.ScalarNode || node.Tag != tag {
				return fmt.Errorf("invalid Problem.%s enum scalar", field)
			}
			actual = append(actual, node.Value)
		}
		slices.Sort(expected)
		expected = slices.Compact(expected)
		slices.Sort(actual)
		if !slices.Equal(actual, expected) {
			return fmt.Errorf("problem.%s enum differs from errors.yaml", field)
		}
	}
	return nil
}
