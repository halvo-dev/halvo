package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"go.yaml.in/yaml/v4"
)

// emitWiringPlan exposes parsed configuration and the same command builders
// used by execution. Wiring checks can assert safety properties without
// pinning shell spelling or copying the selector's external-state policy.
func emitWiringPlan() error {
	config := map[string]any{}
	for key, file := range map[string]string{"taskfile": "Taskfile.yml", "workflow": ".github/workflows/ci.yml", "online_workflow": ".github/workflows/e2e-eggs.yml"} {
		root, err := os.OpenRoot(".")
		if err != nil {
			return err
		}
		data, err := root.ReadFile(file)
		_ = root.Close()
		if err != nil {
			return err
		}
		var node yaml.Node
		if err := yaml.Unmarshal(data, &node); err != nil {
			return err
		}
		value, err := wiringValue(&node)
		if err != nil {
			return err
		}
		config[key] = value
	}
	tags := "halvo_policy_probe"
	config["tagged_flags"] = testFlags(externalState(Package{}, nil, tags), false, tags, "", "a^", 10*time.Minute)
	config["go"] = goTestCommand("go-policy-probe", false, false, "", "", "a^", 30*time.Minute, []string{"./..."})
	config["harness"] = harnessCommand(nil, nil)
	config["playwright"] = playwrightCommand(nil)
	return json.NewEncoder(os.Stdout).Encode(config)
}

func wiringValue(node *yaml.Node) (any, error) {
	switch node.Kind {
	case yaml.DocumentNode:
		return wiringValue(node.Content[0])
	case yaml.ScalarNode:
		return node.Value, nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(node.Content))
		for _, child := range node.Content {
			value, err := wiringValue(child)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		}
		return out, nil
	case yaml.MappingNode:
		out := map[string]any{}
		for i := 0; i < len(node.Content); i += 2 {
			value, err := wiringValue(node.Content[i+1])
			if err != nil {
				return nil, err
			}
			out[node.Content[i].Value] = value
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported wiring YAML node %d", node.Kind)
	}
}
