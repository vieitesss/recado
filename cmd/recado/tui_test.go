package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/launch/state"
	"github.com/vieitesss/recado/internal/tui"
)

func TestTuiNeedsATerminal(t *testing.T) {
	a, _ := newTestApp(t, false)
	out, err := exec(t, a, "", "tui")
	if err == nil {
		t.Fatal("recado tui succeeded without a terminal")
	}
	if !strings.Contains(err.Error(), "terminal") {
		t.Errorf("error = %q, want it to mention a terminal", err)
	}
	if out != "" {
		t.Errorf("output = %q, want nothing drawn", out)
	}
}

func TestTuiHelpNamesTheDetailKeys(t *testing.T) {
	a, _ := newTestApp(t, false)
	out, err := exec(t, a, "", "tui", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"d opens", "detail", "esc", "ctrl+c", "Enter"} {
		if !strings.Contains(out, want) {
			t.Errorf("tui help missing %q:\n%s", want, out)
		}
	}
}

func TestTuiHelpSaysItOnlyChangesRexApp(t *testing.T) {
	a, _ := newTestApp(t, false)
	out, err := exec(t, a, "", "tui", "--help")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "changes nothing except what the Rex app shows") {
		t.Errorf("tui help does not say what the view changes:\n%s", out)
	}
	if strings.Contains(out, "read-only") {
		t.Errorf("tui help still calls the view read-only:\n%s", out)
	}
}

func TestTuiJumpUsesTheSharedFocusJump(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	var calls [][]string
	a.focusRex = successfulJumpRex(&calls)
	jump := a.tuiJump(context.Background())
	if err := jump("recado://local/worker"); err != nil {
		t.Fatalf("tui jump: %v", err)
	}
	if len(calls) != 4 {
		t.Errorf("rex calls = %q, want the four focus jump calls", calls)
	}

	writeAgent(t, a, "plain", liveAgent("plain", "plain", ""))
	before := len(calls)
	err := jump("recado://local/plain")
	if err == nil || !strings.Contains(err.Error(), "no recorded Rex block") {
		t.Errorf("tui jump without block = %v, want no recorded Rex block", err)
	}
	if len(calls) != before {
		t.Errorf("tui jump without block called rex: %q", calls[before:])
	}

	writeAgent(t, a, "gone", fmt.Sprintf(`{"harness":"fake","pid":%d,"name":"old","rex_block":"block-old"}`, deadPID))
	err = jump("recado://local/gone")
	if err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("tui jump to gone agent = %v, want gone", err)
	}
	if len(calls) != before {
		t.Errorf("tui jump to gone agent called rex: %q", calls[before:])
	}
}

func TestTuiRecordsWithoutDirectoryDoesNotCreateIt(t *testing.T) {
	xdg := filepath.Join(t.TempDir(), "xdg")
	t.Setenv("XDG_STATE_HOME", xdg)
	recs, err := tuiRecords()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Errorf("records = %+v, want none", recs)
	}
	if _, err := os.Stat(xdg); !os.IsNotExist(err) {
		t.Errorf("reading launch records created %s: %v", xdg, err)
	}
}

func TestTuiRecordsMapsLaunchRecordsAndReportsReadErrors(t *testing.T) {
	xdg := filepath.Join(t.TempDir(), "xdg")
	t.Setenv("XDG_STATE_HOME", xdg)
	launched := time.Date(2026, 8, 1, 11, 30, 0, 0, time.UTC)
	rec := state.Record{
		Window: "w", Name: "worker", Host: "pi",
		Stage: "review", Axis: "quality", Item: "widget",
		Caller: "recado://local/manager", CWD: "/work/widget", Report: "/repo/report.md",
		LaunchTime: launched,
	}
	if err := state.Open().Write(rec); err != nil {
		t.Fatal(err)
	}
	got, err := tuiRecords()
	if err != nil {
		t.Fatal(err)
	}
	want := tui.LaunchRecord{
		Host: "pi", Name: "worker", Stage: "review", Axis: "quality",
		Item: "widget", Caller: "recado://local/manager", CWD: "/work/widget",
		Report: "/repo/report.md", LaunchTime: launched,
	}
	if len(got) != 1 || got[0] != want {
		t.Errorf("records = %+v, want [%+v]", got, want)
	}

	windows := filepath.Join(xdg, "subagent", "windows")
	if err := os.RemoveAll(windows); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(windows, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tuiRecords(); err == nil {
		t.Error("tuiRecords read a broken records path without error")
	}
}

func TestTuiSkipsEndpointCapture(t *testing.T) {
	a, _ := newTestApp(t, false)
	root := newRootCmd(a)
	cmd, _, err := root.Find([]string{"tui"})
	if err != nil {
		t.Fatal(err)
	}
	if cmd == nil || cmd.Name() != "tui" {
		t.Fatalf("tui command not found: %v", cmd)
	}
	if !skipEndpointCapture(cmd) {
		t.Error("skipEndpointCapture(tui) = false, want true")
	}
}
