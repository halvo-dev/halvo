package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/egg"
)

// D59/D82: the complete normative example is the runtime contract, with no
// smoke-only flag removals. No planner-owned GC exception is implicit.
// AC: SPEC-0004 AC-01
func TestJVMProfilesNormativeAndGenerated(t *testing.T) {
	_, section, ok := strings.Cut(contractText(t, "specs/SPEC-0004-resources-performance.md"), "### JVM profiles")
	if !ok {
		t.Fatal("missing normative profile section")
	}
	_, section, ok = strings.Cut(section, "```yaml\n")
	if !ok {
		t.Fatal("missing normative profile YAML")
	}
	yaml, _, ok := strings.Cut(section, "```")
	if !ok {
		t.Fatal("unterminated normative profile YAML")
	}
	normative, err := parseJVMContract(strings.NewReader(yaml))
	if err != nil {
		t.Fatal(err)
	}
	// Property values are literal data, even when they mention planner-owned
	// flag names. Only the actual -XX flag is owned by the planner.
	note := strings.Replace(contractText(t, jvmSource), "-XX:+ParallelRefProcEnabled", "-Dnote=ActiveProcessorCount.UseTransparentHugePages", 1)
	if _, err := parseJVMContract(strings.NewReader(note)); err != nil {
		t.Fatalf("literal property value: %v", err)
	}
	for _, source := range []string{"tools/gen/testdata/jvm-profiles-normative.yaml", jvmSource} {
		c, err := parseJVMContract(strings.NewReader(contractText(t, source)))
		if err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if _, err := renderJVMGo(c); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(c, normative) {
			t.Fatalf("%s differs from the normative spec", source)
		}
		if source == jvmSource {
			generated := egg.JVMProfiles()
			if len(generated.Profiles) != 3 || generated.Version != c.Version || generated.Heap.G1.ReservePercent != c.Heap.G1.ReservePercent || generated.Heap.ZGC.ReservePercent != c.Heap.ZGC.ReservePercent {
				t.Fatal("generated JVM data differs")
			}
			for i, p := range c.Profiles {
				for j, v := range p.Variants {
					if !reflect.DeepEqual(generated.Profiles[i].Variants[j].Flags, v.Flags) {
						t.Fatal("generated flags differ")
					}
				}
			}
			generated.Profiles[0].Variants[0].Flags[0] = "mutated"
			if egg.JVMProfiles().Profiles[0].Variants[0].Flags[0] == "mutated" {
				t.Fatal("JVMProfiles shares mutable flags")
			}
		}
	}
}

// AC: SPEC-0004 AC-02
func TestJVMProfilesRejects(t *testing.T) {
	base := contractText(t, "tools/gen/testdata/jvm-profiles-normative.yaml")
	for _, c := range []struct{ name, old, new, want string }{
		{"version", "version: 1", "version: 2", "version"},
		{"duplicate ID", "id: g1-aikar-large", "id: g1-aikar", "duplicate"},
		{"invalid ID", "id: g1-aikar-large", "id: Bad_ID", "invalid"},
		{"gc", "gc: g1", "gc: invalid", "supported gc"},
		{"range order", "min: 8, max: 99", "min: 99, max: 8", "Java range"},
		{"range lower", "min: 8, max: 99", "min: 7, max: 99", "Java range"},
		{"range upper", "min: 8, max: 99", "min: 8, max: 100", "Java range"},
		{"overlap", "min: 23, max: 99", "min: 22, max: 99", "overlapping"},
		{"flag grammar", "-XX:+UseG1GC,", "-invalid,", "invalid"},
		{"flag whitespace", "-XX:MaxGCPauseMillis=200", "\"-XX:MaxGCPauseMillis=2 00\"", "invalid"},
		{"missing GC", "-XX:+UseG1GC, ", "", "exactly one GC"},
		{"wrong GC", "-XX:+UseG1GC,", "-XX:+UseZGC,", "does not match"},
		{"disabled GC", "-XX:+ParallelRefProcEnabled", "-XX:-UseZGC", "does not match"},
		{"assigned GC", "-XX:+ParallelRefProcEnabled", "-XX:+UseZGC=1", "does not match"},
		{"assigned declared GC", "-XX:+UseG1GC,", "-XX:+UseG1GC=1,", "does not match"},
		{"unsigned GC", "-XX:+UseG1GC,", "-XX:UseG1GC,", "does not match"},
		{"duplicate GC", "-XX:+UseG1GC,", "-XX:+UseG1GC, -XX:+UseG1GC,", "exactly one GC"},
		{"heap", "-XX:+ParallelRefProcEnabled", "-Xmx256M", "invalid"},
		{"maximum heap alias", "-XX:+ParallelRefProcEnabled", "-XX:MaxHeapSize=256M", "planner-owned"},
		{"initial heap alias", "-XX:+ParallelRefProcEnabled", "-XX:InitialHeapSize=256M", "planner-owned"},
		{"minimum heap alias", "-XX:+ParallelRefProcEnabled", "-XX:MinHeapSize=256M", "planner-owned"},
		{"maximum RAM alias", "-XX:+ParallelRefProcEnabled", "-XX:MaxRAM=256M", "planner-owned"},
		{"ram percentage", "-XX:+ParallelRefProcEnabled", "-XX:MaxRAMPercentage=80", "planner-owned"},
		{"initial ram", "-XX:+ParallelRefProcEnabled", "-XX:InitialRAMPercentage=80", "planner-owned"},
		{"minimum ram", "-XX:+ParallelRefProcEnabled", "-XX:MinRAMPercentage=80", "planner-owned"},
		{"processors", "-XX:+ParallelRefProcEnabled", "-XX:ActiveProcessorCount=2", "planner-owned"},
		{"THP on", "-XX:+ParallelRefProcEnabled", "-XX:+UseTransparentHugePages", "planner-owned"},
		{"THP off", "-XX:+ParallelRefProcEnabled", "-XX:-UseTransparentHugePages", "planner-owned"},
		{"reserve", "reserve_min_mib: 768", "reserve_min_mib: 0", "reserves"},
		{"percent low", "reserve_percent: 15", "reserve_percent: 0", "percent"},
		{"percent high", "reserve_percent: 15", "reserve_percent: 91", "percent"},
		{"threshold", "min_heap_mib: 16384", "min_heap_mib: 0", "thresholds"},
		{"divisor", "heap_divisor: 4", "heap_divisor: 0", "thresholds"},
		{"generated", "-XX:ActiveProcessorCount={n}", "-XX:ActiveProcessorCount=2", "templates"},
		{"unknown field", "version: 1", "version: 1\nunknown: 1", "unknown"},
	} {
		t.Run(c.name, func(t *testing.T) {
			input := strings.Replace(base, c.old, c.new, 1)
			if input == base {
				t.Fatal("fixture did not mutate")
			}
			if _, err := parseJVMContract(strings.NewReader(input)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %s", err, c.want)
			}
		})
	}
}

func TestJVMProfileEnum(t *testing.T) {
	c, err := parseJVMContract(strings.NewReader(contractText(t, jvmSource)))
	if err != nil {
		t.Fatal(err)
	}
	base := contractText(t, "contracts/openapi/panel.yaml")
	for _, text := range []string{base, strings.Replace(base, `enum: ["g1-aikar", "g1-aikar-large", "zgc"]`, `enum: ["g1-aikar", "g1-aikar-large"]`, 1)} {
		doc, err := loadOpenAPI([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		err = checkJVMProfileIDs(doc, c)
		if (err == nil) != (text == base) {
			t.Fatalf("enum validation: %v", err)
		}
	}
}

// AC: SPEC-0004 AC-02
func TestAttackJVMProfiles(t *testing.T) {
	for _, input := range []string{strings.Repeat("x", maxCatalogBytes+1), "version: &v 1\nheap: *v\n", "version: !!int 1\n", "version: 1\nversion: 1\n", "version: 1\n---\nversion: 1\n", "profiles: " + strings.Repeat("[", 20) + strings.Repeat("]", 20), "version: 1\nprofiles: [\"\u202e\"]"} {
		if _, err := parseJVMContract(strings.NewReader(input)); err == nil {
			t.Fatal("accepted hostile JVM contract")
		}
	}
}
