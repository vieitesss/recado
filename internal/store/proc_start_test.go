package store

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// startProcess starts a process that runs until the test ends.
func startProcess(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

func TestEachProcessKeepsItsOwnProcessStart(t *testing.T) {
	first := startProcess(t)
	id := processStartID(first)
	// Linux counts starts in ticks of 10 ms: this puts the two on different ones.
	time.Sleep(50 * time.Millisecond)
	second := startProcess(t)

	if other := processStartID(second); id == "" || other == "" || other == id {
		t.Errorf("processStartID = %q and %q, want two different identifiers", id, other)
	}
	if again := processStartID(first); again != id {
		t.Errorf("processStartID = %q then %q for one process", id, again)
	}
}

func TestAnUnreadableProcessStartDoesNotMakeAnAgentGone(t *testing.T) {
	// No process has deadPID, so reading its start fails.
	for name, a := range map[string]Agent{
		"proc_start":   {PID: deadPID, ProcStart: "an-earlier-process"},
		"only started": {PID: deadPID, Started: time.Now().Add(-time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			if a.pidReused() {
				t.Error("pidReused = true for a process start that cannot be read")
			}
		})
	}
}

func TestAnOldEntryRegisteredBeforeItsProcessStartedIsGone(t *testing.T) {
	started, ok := processStartTime(os.Getpid())
	if !ok {
		t.Fatal("no start time for the test process")
	}
	a := Agent{PID: os.Getpid(), Started: started.Add(-30 * time.Second)}

	if a.Live() {
		t.Error("an entry registered 30s before its process started reads as live")
	}
}

func TestRewritingAnEntryKeepsItsProcessStart(t *testing.T) {
	rewrites := map[string]func(*Store) error{
		"SetState":     func(s *Store) error { return s.SetState("sub-1", AgentBusy) },
		"RetireOthers": func(s *Store) error { return s.RetireOthers(os.Getpid(), "fake", "newer") },
	}
	for name, rewrite := range rewrites {
		// A re-read would adopt this process: for the first entry it would
		// replace the value, and for an older entry it would invent one.
		for _, stored := range []string{`"an-earlier-process"`, ""} {
			t.Run(name+"/"+stored, func(t *testing.T) {
				s, root := open(t)
				field := ""
				if stored != "" {
					field = `,"proc_start":` + stored
				}
				path := filepath.Join(root, "agents", "sub-1.json")
				if err := os.MkdirAll(filepath.Dir(path), DirMode); err != nil {
					t.Fatal(err)
				}
				record := fmt.Sprintf(`{"harness":"fake","pid":%d%s}`, os.Getpid(), field)
				if err := os.WriteFile(path, []byte(record), FileMode); err != nil {
					t.Fatal(err)
				}

				if err := rewrite(s); err != nil {
					t.Fatal(err)
				}

				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(data, &fields); err != nil {
					t.Fatal(err)
				}
				if string(data) == record {
					t.Fatal("the entry was not rewritten")
				}
				if got := string(fields["proc_start"]); got != stored {
					t.Errorf("proc_start = %s after %s, want %q", got, name, stored)
				}
			})
		}
	}
}
