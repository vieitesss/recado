package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func loggedHookLines(t *testing.T, path, harness, event string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	prefix := "hook " + harness + " " + event + " "
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.HasPrefix(line, prefix) {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestPiTurnHooksPassTheEndpoint(t *testing.T) {
	requireNode(t)
	log := filepath.Join(t.TempDir(), "args.log")
	runShim(t, "recado.ts", Extension(), piRunner, map[string]string{
		"SCENARIO": "turnEvents",
		"ARGS_LOG": log,
	}, 30*time.Second)
	for _, event := range []string{"turn-start", "turn-end"} {
		lines := loggedHookLines(t, log, "pi", event)
		if len(lines) != 1 {
			t.Fatalf("%s called recado %d times, want 1: %v", event, len(lines), lines)
		}
		line := lines[0]
		if !strings.Contains(line, "--endpoint /") || !strings.Contains(line, "/run/pi-") || !strings.Contains(line, ".sock") {
			t.Errorf("%s args = %q, want the session's endpoint", event, line)
		}
	}
}

func TestOpenCodeTurnHooksPassTheEndpoint(t *testing.T) {
	requireNode(t)
	log := filepath.Join(t.TempDir(), "args.log")
	runShim(t, "recado-plugin.js", Plugin(), openCodeRunner, map[string]string{
		"SCENARIO": "turnEvents",
		"ARGS_LOG": log,
	}, 30*time.Second)
	for _, event := range []string{"turn-start", "turn-end"} {
		lines := loggedHookLines(t, log, "opencode", event)
		if len(lines) != 1 {
			t.Fatalf("%s called recado %d times, want 1: %v", event, len(lines), lines)
		}
		line := lines[0]
		if !strings.Contains(line, "--endpoint /") || !strings.Contains(line, "/run/opencode-") || !strings.Contains(line, ".sock") {
			t.Errorf("%s args = %q, want the session's endpoint", event, line)
		}
	}
}
