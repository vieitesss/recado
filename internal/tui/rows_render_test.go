package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"

	"github.com/vieitesss/recado/internal/agents"
)

func renderFixture(t *testing.T) []Row {
	t.Helper()
	a := liveAgent("main", "/home/me/projects/recado-45", "idle", 14)
	a.Model = "anthropic/claude-deepseek-v4.1"
	a.Harness = "claude"
	rows := BuildRows(localGroup([]agents.Agent{a}), testNow, "/home/me")
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	return rows
}

func TestRenderRowsDropsColumnsAsWidthShrinks(t *testing.T) {
	rows := renderFixture(t)

	full := RenderRows(rows, 60)
	if len(full) != 1 || !strings.Contains(full[0], "deepseek-v4.1") || !strings.Contains(full[0], "CC") {
		t.Fatalf("width 60 = %q, want model and harness", full)
	}
	if got := lipgloss.Width(full[0]); got > 60 {
		t.Errorf("width 60 line is %d columns", got)
	}

	noModel := RenderRows(rows, 45)
	if len(noModel) != 1 || strings.Contains(noModel[0], "deepseek-v4.1") || !strings.Contains(noModel[0], "CC") {
		t.Errorf("width 45 = %q, want harness without model", noModel)
	}
	if got := lipgloss.Width(noModel[0]); got > 45 {
		t.Errorf("width 45 line is %d columns", got)
	}

	noHarness := RenderRows(rows, 38)
	if len(noHarness) != 1 || strings.Contains(noHarness[0], "deepseek-v4.1") || strings.Contains(noHarness[0], "CC") {
		t.Errorf("width 38 = %q, want neither model nor harness", noHarness)
	}
	if !strings.Contains(noHarness[0], "~/projects/recado-45") || !strings.Contains(noHarness[0], "WAITING") || !strings.Contains(noHarness[0], "14m") {
		t.Errorf("width 38 = %q, want state, whole directory and time", noHarness)
	}
	if got := lipgloss.Width(noHarness[0]); got > 38 {
		t.Errorf("width 38 line is %d columns", got)
	}

	narrow := RenderRows(rows, 26)
	if len(narrow) != 1 || !strings.Contains(narrow[0], "…recado-45") {
		t.Errorf("width 26 = %q, want directory shortened keeping its end", narrow)
	}
	if !strings.Contains(narrow[0], "WAITING") || !strings.Contains(narrow[0], "14m") {
		t.Errorf("width 26 = %q, want state and time kept", narrow)
	}
	if got := lipgloss.Width(narrow[0]); got > 26 {
		t.Errorf("width 26 line is %d columns", got)
	}
}

func TestRenderRowsKeepsSubagentMarkWhenNarrow(t *testing.T) {
	a := liveAgent("orphan", "/home/me/elsewhere", "busy", 2)
	a.Harness = "codex"
	a.Model = "claude-opus-5-6"
	a.LaunchedBy = "recado://local/gone"
	rows := BuildRows(localGroup([]agents.Agent{a}), testNow, "/home/me")
	lines := RenderRows(rows, 34)
	if len(lines) != 1 || !strings.Contains(lines[0], "subagent") {
		t.Fatalf("width 34 = %q, want subagent mark", lines)
	}
	if got := lipgloss.Width(lines[0]); got > 34 {
		t.Errorf("width 34 line is %d columns", got)
	}
}

func TestRenderRowsIndentAndAlignColumns(t *testing.T) {
	root := liveAgent("root", "/home/me/a", "busy", 2)
	child := liveAgent("child", "/home/me/b", "idle", 3)
	child.LaunchedBy = "recado://local/root"
	rows := BuildRows(localGroup([]agents.Agent{root, child}), testNow, "/home/me")
	lines := RenderRows(rows, 80)
	if len(lines) != 2 {
		t.Fatalf("lines = %d, want 2", len(lines))
	}
	if !strings.HasPrefix(lines[0], "  busy") || !strings.HasPrefix(lines[1], "    idle") {
		t.Errorf("lines = %q, want depth indentation", lines)
	}
	if strings.Index(lines[0], "~/a") != strings.Index(lines[1], "~/b") {
		t.Errorf("directories are not aligned: %q / %q", lines[0], lines[1])
	}
}
