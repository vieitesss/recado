package launch

import (
	"slices"
	"strings"
	"testing"
)

func TestChildScriptUnsetsHarnessSessionVariables(t *testing.T) {
	want := []string{
		"ANTIGRAVITY_CONVERSATION_ID",
		"ANTIGRAVITY_LS_ADDRESS",
		"ANTIGRAVITY_CSRF_TOKEN",
		"CLAUDECODE",
		"CODEX_THREAD_ID",
		"CODEX_SESSION_ID",
	}
	var unsetLine string
	for _, line := range strings.Split(childScript, "\n") {
		if strings.HasPrefix(line, "unset ") {
			unsetLine = line
			break
		}
	}
	if unsetLine == "" {
		t.Fatal("childScript has no unset line")
	}
	got := strings.Fields(strings.TrimPrefix(unsetLine, "unset "))
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("childScript unset line = %q, want variables %v", unsetLine, want)
	}
}
