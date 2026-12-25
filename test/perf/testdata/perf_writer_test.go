// This test joins package main only via the overlay in test_release.py.
package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestPerfWriterOutput(t *testing.T) {
	data, err := os.ReadFile(os.Getenv("HALVO_PERF_WRITER_REPORTS"))
	if err != nil {
		t.Fatal(err)
	}
	var reports map[string][2]string
	if err := json.Unmarshal(data, &reports); err != nil {
		t.Fatal(err)
	}
	for name, report := range reports {
		t.Run(name, func(t *testing.T) {
			err := checkPerf(report[0], candidate, (&fixture{}).run)
			if want := report[1]; want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("checkPerf error = %v, want %q", err, want)
			}
		})
	}
}
