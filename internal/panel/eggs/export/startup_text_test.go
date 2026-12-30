package export_test

import (
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/export"
)

// Task: TASK-0531 AC-01
func TestStartupText(t *testing.T) {
	for want, argv := range map[string][]string{
		"sh ./serve.sh {{SERVER_PORT}} {{GREETING}}": {"sh ./serve.sh {{server.container_port}} {{var.GREETING}}"},
		"java -Xmx{{SERVER_MEMORY}}M -jar {{JAR}}":   {"java", "-Xmx{{server.heap_mib}}M", "{{JVM_OPTS}}", "-jar", "{{var.JAR}}"},
		"": nil,
	} {
		if got := export.StartupText(argv); got != want {
			t.Errorf("%q: %q, want %q", argv, got, want)
		}
	}
}
