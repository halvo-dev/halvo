package main

import (
	"encoding/json"
	"fmt"
	"go/format"
	"io"
	"regexp"
	"slices"

	"go.yaml.in/yaml/v4"
)

const jvmSource = "contracts/egg/jvm-profiles.yaml"

type heapReserve struct {
	ReserveMinMiB  int `yaml:"reserve_min_mib"`
	ReservePercent int `yaml:"reserve_percent"`
}

type javaRange struct {
	Min int `yaml:"min"`
	Max int `yaml:"max"`
}

type jvmVariant struct {
	JavaMajor javaRange `yaml:"java_major"`
	Flags     []string  `yaml:"flags"`
}

type jvmProfile struct {
	ID       string       `yaml:"id"`
	GC       string       `yaml:"gc"`
	Variants []jvmVariant `yaml:"variants"`
}

type jvmContract struct {
	Version int `yaml:"version"`
	Heap    struct {
		G1         heapReserve `yaml:"g1"`
		ZGC        heapReserve `yaml:"zgc"`
		SmallLimit struct {
			BelowMiB    int `yaml:"below_mib"`
			HeapDivisor int `yaml:"heap_divisor"`
		} `yaml:"small_limit"`
		JVMMinLimitMiB int `yaml:"jvm_min_limit_mib"`
	} `yaml:"heap"`
	Selection struct {
		ZGC struct {
			MinHeapMiB    int `yaml:"min_heap_mib"`
			MinProcessors int `yaml:"min_processors"`
			MinJavaMajor  int `yaml:"min_java_major"`
		} `yaml:"zgc"`
		G1Large struct {
			MinHeapMiB int `yaml:"min_heap_mib"`
		} `yaml:"g1_large"`
	} `yaml:"selection"`
	Generated struct {
		Heap                 []string `yaml:"heap"`
		ActiveProcessorCount string   `yaml:"active_processor_count"`
		THP                  string   `yaml:"thp"`
	} `yaml:"generated"`
	Profiles []jvmProfile `yaml:"profiles"`
}

var (
	jvmFlagPattern     = regexp.MustCompile(`^-(XX:[+-]?[A-Za-z][A-Za-z0-9]*(=[^\s]+)?|D[A-Za-z0-9._-]+=[^\s]+)$`)
	jvmIDPattern       = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	gcFlagPattern      = regexp.MustCompile(`^-XX:[+-]?Use[A-Za-z0-9_]*GC(=.*)?$`)
	plannerFlagPattern = regexp.MustCompile(`^-XX:[+-]?(ActiveProcessorCount|UseTransparentHugePages|MaxRAMPercentage|InitialRAMPercentage|MinRAMPercentage|MaxHeapSize|InitialHeapSize|MinHeapSize|MaxRAM)(=|$)`)
)

// parseJVMContract uses the same size, depth, tag, alias and scalar limits as
// the template contracts. It runs inside the deadline-bounded catalog process.
func parseJVMContract(r io.Reader) (*jvmContract, error) {
	data, err := readBounded(r)
	if err != nil {
		return nil, err
	}
	if _, err := loadEggYAML(data); err != nil {
		return nil, err
	}
	var c jvmContract
	if err := yaml.Load(data, &c, yaml.WithKnownFields(), yaml.WithUniqueKeys()); err != nil {
		return nil, err
	}
	if c.Version != 1 {
		return nil, fmt.Errorf("JVM profiles version must be 1")
	}
	for _, reserve := range []heapReserve{c.Heap.G1, c.Heap.ZGC} {
		if reserve.ReserveMinMiB <= 0 || reserve.ReservePercent < 1 || reserve.ReservePercent > 90 {
			return nil, fmt.Errorf("heap reserves must be positive and percent 1–90")
		}
	}
	if c.Heap.SmallLimit.BelowMiB <= 0 || c.Heap.SmallLimit.HeapDivisor <= 0 || c.Heap.JVMMinLimitMiB <= 0 ||
		c.Selection.ZGC.MinHeapMiB <= 0 || c.Selection.ZGC.MinProcessors <= 0 || c.Selection.ZGC.MinJavaMajor <= 0 || c.Selection.G1Large.MinHeapMiB <= 0 {
		return nil, fmt.Errorf("selection and heap thresholds must be positive")
	}
	if !slices.Equal(c.Generated.Heap, []string{"-Xms{heap}M", "-Xmx{heap}M"}) ||
		c.Generated.ActiveProcessorCount != "-XX:ActiveProcessorCount={n}" || c.Generated.THP != "-XX:+UseTransparentHugePages" {
		return nil, fmt.Errorf("generated flag templates must match the planner-owned contract")
	}
	if len(c.Profiles) == 0 {
		return nil, fmt.Errorf("profiles must not be empty")
	}
	ids := map[string]bool{}
	for _, p := range c.Profiles {
		if !jvmIDPattern.MatchString(p.ID) || ids[p.ID] {
			return nil, fmt.Errorf("invalid or duplicate profile ID %q", p.ID)
		}
		ids[p.ID] = true
		gc := map[string]string{"g1": "-XX:+UseG1GC", "zgc": "-XX:+UseZGC"}[p.GC]
		if gc == "" || len(p.Variants) == 0 {
			return nil, fmt.Errorf("profile %s needs a supported gc and variants", p.ID)
		}
		for i, v := range p.Variants {
			if v.JavaMajor.Min < 8 || v.JavaMajor.Max > 99 || v.JavaMajor.Max < v.JavaMajor.Min {
				return nil, fmt.Errorf("profile %s has invalid Java range", p.ID)
			}
			for _, previous := range p.Variants[:i] {
				if v.JavaMajor.Min <= previous.JavaMajor.Max && previous.JavaMajor.Min <= v.JavaMajor.Max {
					return nil, fmt.Errorf("profile %s has overlapping Java ranges", p.ID)
				}
			}
			gcCount := 0
			for _, flag := range v.Flags {
				if !jvmFlagPattern.MatchString(flag) || plannerFlagPattern.MatchString(flag) {
					return nil, fmt.Errorf("profile %s has invalid or planner-owned flag %q", p.ID, flag)
				}
				if gcFlagPattern.MatchString(flag) {
					if flag != gc {
						return nil, fmt.Errorf("profile %s GC selection does not match gc", p.ID)
					}
					gcCount++
				}
			}
			if gcCount != 1 {
				return nil, fmt.Errorf("profile %s must select exactly one GC per variant", p.ID)
			}
		}
	}
	return &c, nil
}

func checkJVMProfileIDs(document *yaml.Node, c *jvmContract) error {
	schema := lookup(lookup(lookup(document, "components"), "schemas"), "JvmProfileID")
	ids, err := yamlStrings(lookup(schema, "enum"), "JvmProfileID.enum")
	if err != nil {
		return err
	}
	want := make([]string, len(c.Profiles))
	for i, p := range c.Profiles {
		want[i] = p.ID
	}
	slices.Sort(ids)
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		return fmt.Errorf("JvmProfileID enum differs from JVM profile IDs")
	}
	return nil
}

// The generated data is immutable JSON decoded into fresh typed data per call;
// there is no shared mutable profile slice or flag list.
func renderJVMGo(c *jvmContract) ([]byte, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	var w sourceWriter
	w.line("// Code generated by go run ./tools/gen from %s; DO NOT EDIT.\npackage egg\n\nimport \"encoding/json\"\n", jvmSource)
	w.line("// JVMProfilesVersion versions the planner data.\nconst JVMProfilesVersion = %d\n", c.Version)
	w.line(`type HeapReserve struct { ReserveMinMiB int; ReservePercent int }
type JavaRange struct { Min int; Max int }
type JVMVariant struct { JavaMajor JavaRange; Flags []string }
type JVMProfile struct { ID string; GC string; Variants []JVMVariant }
type JVMProfileData struct {
 Version int
 Heap struct { G1 HeapReserve; ZGC HeapReserve; SmallLimit struct { BelowMiB int; HeapDivisor int }; JVMMinLimitMiB int }
 Selection struct { ZGC struct { MinHeapMiB int; MinProcessors int; MinJavaMajor int }; G1Large struct { MinHeapMiB int } }
 Generated struct { Heap []string; ActiveProcessorCount string; THP string }
 Profiles []JVMProfile
}
`)
	w.line("// JVMProfiles returns a fresh copy of all versioned planner data.\nfunc JVMProfiles() JVMProfileData {\n var data JVMProfileData\n if err := json.Unmarshal([]byte(%q), &data); err != nil { panic(err) } // Generator-validated constant.\n return data\n}", string(data))
	return format.Source(w.Bytes())
}

func renderJVMTS(c *jvmContract) []byte {
	ids := make([]string, len(c.Profiles))
	for i, p := range c.Profiles {
		ids[i] = p.ID
	}
	return []byte("\n/** Versioned JVM planner profile IDs (SPEC-0004). */\nexport const jvmProfileIds = " + tsStrings(ids) + " as const;\nexport type JvmProfileID = (typeof jvmProfileIds)[number];\n")
}
