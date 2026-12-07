package main

import (
	"fmt"

	"go.yaml.in/yaml/v4"
)

func (c *templateContract) parseSplices(top map[string]*yaml.Node) error {
	pattern, err := yamlString(top["splice_pattern"], "splice_pattern")
	if err != nil {
		return err
	}
	if pattern != "^JVM_OPTS$" {
		return fmt.Errorf("splice_pattern must be ^JVM_OPTS$")
	}
	c.SplicePattern = pattern
	n := top["splices"]
	if n.Kind != yaml.SequenceNode || len(n.Content) != 1 {
		return fmt.Errorf("splices must have exactly one JVM_OPTS entry")
	}
	m, err := fields(n.Content[0], "splices[0]", []string{"key", "location", "requires_runtime"}, nil)
	if err != nil {
		return err
	}
	s := templateSplice{}
	for key, target := range map[string]*string{"key": &s.Key, "location": &s.Location, "requires_runtime": &s.RequiresRuntime} {
		if *target, err = yamlString(m[key], "splices[0]."+key); err != nil {
			return err
		}
	}
	if s.Key != "JVM_OPTS" || s.Location != "startup_element" || s.RequiresRuntime != "jvm" {
		return fmt.Errorf("splice must be JVM_OPTS at startup_element requiring jvm")
	}
	c.Splices = []templateSplice{s}
	return nil
}

func (c *templateContract) classifySplice(v templateVector) ([]string, string) {
	for _, s := range c.Splices {
		if v.Template == c.Open+s.Key+c.Close && v.Location == s.Location && v.Runtime == s.RequiresRuntime {
			flags, ok := v.Splices[s.Key]
			if ok {
				return append([]string{}, flags...), ""
			}
		}
	}
	return nil, "unknown_key"
}
