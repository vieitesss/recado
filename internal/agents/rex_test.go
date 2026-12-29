package agents

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

func TestRunRexGivesUpWaitingForStdoutAfterTimeout(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "rex")
	body := "#!/bin/sh\nsleep 10 &\necho '{\"session_id\":\"session:abc\"}'\nwait\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var rex Rex
	start := time.Now()
	if _, err := rex.run(context.Background(), "session", "inspect", "block-1", "--json"); err == nil {
		t.Error("run = nil, want the timeout to fail it")
	}
	if waited := time.Since(start); waited > rexTimeout+2*time.Second {
		t.Errorf("run waited %s for stdout, want it to give up near rexTimeout=%s", waited, rexTimeout)
	}
}

func TestRexInspectsASharedBlockOnce(t *testing.T) {
	var calls atomic.Int32
	rex := Rex(func(args ...string) ([]byte, error) {
		calls.Add(1)
		if len(args) != 4 || args[0] != "session" || args[1] != "inspect" || args[2] != "block-1" || args[3] != "--json" {
			return nil, fmt.Errorf("unexpected rex call %q", args)
		}
		return []byte(`{"session_id":"session:shared","label":"shared"}`), nil
	})
	got := rex.rexSessions(context.Background(), []store.Agent{
		{ID: "one", PID: os.Getpid(), RexBlock: "block-1"},
		{ID: "two", PID: os.Getpid(), RexBlock: "block-1"},
	})
	if n := calls.Load(); n != 1 {
		t.Errorf("rex inspected the shared block %d times, want once", n)
	}
	for _, id := range []string{"one", "two"} {
		if got[id].ID != "session:shared" || got[id].Label != "shared" {
			t.Errorf("%s rex session = %+v, want session:shared (shared)", id, got[id])
		}
	}
}

func TestRexRejectsAnEmptySessionID(t *testing.T) {
	rex := Rex(func(...string) ([]byte, error) {
		return []byte(`{"session_id":"","label":"ghost"}`), nil
	})
	if session, ok := rex.blockSession(context.Background(), "block-1"); ok {
		t.Errorf("blockSession accepted %+v, want empty session_id rejected", session)
	}
}

// A listing or a registration never starts a Rex server.
func TestRexOnPathNeverStartsAServer(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	body := "#!/bin/sh\necho \"$*\" >>'" + calls + "'\necho '{}'\n"
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var rex Rex
	rex.labels(context.Background())
	rex.blockSession(context.Background(), "block-1")

	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	want := "--autostart=false ls --json\n--autostart=false session inspect block-1 --json\n"
	if string(got) != want {
		t.Errorf("rex calls:\n%swant:\n%s", got, want)
	}
}
