package main

import (
	"strings"
	"testing"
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
	for _, want := range []string{"d opens", "detail", "esc", "ctrl+c"} {
		if !strings.Contains(out, want) {
			t.Errorf("tui help missing %q:\n%s", want, out)
		}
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
