package main

import (
	"os"
	"strings"
	"testing"
)

func TestHoldWithNullStdoutLeavesMessagesStored(t *testing.T) {
	a, _ := newTestApp(t, false)
	startSession(t, a, "worker")
	mustExec(t, a, "", "hook", "fake", "turn-start")
	t.Setenv("RECADO_ADDR", "asker")
	short := strings.TrimSpace(mustExec(t, a, "", "ask", "worker", "waiting"))
	t.Setenv("RECADO_ADDR", "worker")

	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	root := newRootCmd(a)
	root.SetOut(null)
	root.SetErr(&strings.Builder{})
	root.SetArgs([]string{"hook", "fake", "turn-end", "--hold"})
	err = root.Execute()
	if err == nil || !strings.Contains(err.Error(), "null device") {
		t.Fatalf("hold with %s stdout = %v, want null device output failure", os.DevNull, err)
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); !strings.HasSuffix(got, " stored") {
		t.Fatalf("status after null stdout = %q, want stored", got)
	}
}
