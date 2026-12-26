package store

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	id := ProcessStartID(first)
	// Linux counts starts in ticks of 10 ms: this puts the two on different ones.
	time.Sleep(50 * time.Millisecond)
	second := startProcess(t)

	if other := ProcessStartID(second); id == "" || other == "" || other == id {
		t.Errorf("ProcessStartID = %q and %q, want two different identifiers", id, other)
	}
	if again := ProcessStartID(first); again != id {
		t.Errorf("ProcessStartID = %q then %q for one process", id, again)
	}
}

func TestProcessStartSurvivesExec(t *testing.T) {
	cmd := exec.Command("sh", "-c", `printf ready; read line; exec sh -c 'printf done; exec sleep 60'`)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	ready := make([]byte, len("ready"))
	if _, err := io.ReadFull(stdout, ready); err != nil || string(ready) != "ready" {
		t.Fatalf("child said %q, %v before exec; want ready", ready, err)
	}
	pid := cmd.Process.Pid
	before := ProcessStartID(pid)
	if before == "" {
		t.Fatal("no process start identifier before exec")
	}
	if _, err := io.WriteString(stdin, "go\n"); err != nil {
		t.Fatal(err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	done := make([]byte, len("done"))
	if _, err := io.ReadFull(stdout, done); err != nil || string(done) != "done" {
		t.Fatalf("child said %q, %v after exec; want done", done, err)
	}
	if after := ProcessStartID(pid); after != before {
		t.Errorf("ProcessStartID = %q after exec, want %q", after, before)
	}
}

const clockStepLayout = "010215042006.05"

func TestProcessStartSurvivesAClockStep(t *testing.T) {
	if os.Getenv("RECADO_TEST_CLOCK_STEP") != "1" {
		t.Skip("set RECADO_TEST_CLOCK_STEP=1 to step the clock; it needs sudo -n date")
	}
	pid := startProcess(t)
	before := ProcessStartID(pid)
	if before == "" {
		t.Fatal("no process start identifier")
	}
	out, err := exec.Command("date", "-u", "+%m%d%H%M%Y.%S").Output()
	if err != nil {
		t.Fatalf("read the clock: %v", err)
	}
	now := strings.TrimSpace(string(out))
	parsed, err := time.Parse(clockStepLayout, now)
	if err != nil {
		t.Fatalf("parse the clock %q: %v", now, err)
	}
	start := time.Now()
	defer func() {
		restore := parsed.Add(time.Since(start)).Format(clockStepLayout)
		if out, err := exec.Command("sudo", "-n", "date", "-u", restore).CombinedOutput(); err != nil {
			t.Errorf("restore the clock to %s: %v: %s", restore, err, out)
		}
	}()
	ahead := parsed.Add(time.Hour).Format(clockStepLayout)
	if out, err := exec.Command("sudo", "-n", "date", "-u", ahead).CombinedOutput(); err != nil {
		t.Fatalf("step the clock forward to %s: %v: %s", ahead, err, out)
	}
	if after := ProcessStartID(pid); after != before {
		t.Errorf("ProcessStartID = %q after a clock step, want %q", after, before)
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
