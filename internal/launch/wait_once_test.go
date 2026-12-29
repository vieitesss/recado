package launch_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/store"
)

const (
	onceEarlierID = "01J0000000000000000000A1BZ"
	onceQuestion  = "01J0000000000000000000A2BZ"
	onceOtherID   = "01J0000000000000000000A3BZ"
	onceLatestID  = "01J0000000000000000000A4BZ"
)

// seedFinished records a Subagent that wrote its report and sent its
// completion, which waits in the manager's Mailbox.
func seedFinished(t *testing.T, f *fixture) (window, from, report string) {
	t.Helper()
	registerCaller(t, f, "claude")
	window, _, name, report := seedWaitRecord(t, f, "once")
	writeDoneReport(t, report)
	from = "recado://local/" + name
	seedManagerMessage(t, f, onceLatestID, from, "complete", report)
	return window, from, report
}

func writeDoneReport(t *testing.T, report string) {
	t.Helper()
	if err := os.WriteFile(report, []byte("done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func managerStates(t *testing.T, f *fixture) map[string]store.MessageState {
	t.Helper()
	msgs, err := fixtureRecadoStore(t, f).Messages("manager")
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]store.MessageState{}
	for _, msg := range msgs {
		states[msg.Envelope.ID] = msg.State
	}
	return states
}

// waitingForDelivery is what a delivery to the manager would still take.
func waitingForDelivery(t *testing.T, f *fixture) []string {
	t.Helper()
	msgs, err := fixtureRecadoStore(t, f).Mailbox("manager", store.MailboxOptions{ClaimableOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, msg := range msgs {
		ids = append(ids, msg.Envelope.ID)
	}
	return ids
}

func waitComplete(t *testing.T, f *fixture, args ...string) waitResponse {
	t.Helper()
	stdout, stderr, code := f.run(append([]string{"wait"}, args...)...)
	if code != 0 {
		t.Fatalf("wait exit = %d; stderr:\n%s", code, stderr)
	}
	resp := parseWaitJSON(t, stdout)
	if resp.Reason != "complete" {
		t.Fatalf("reason = %q, want complete", resp.Reason)
	}
	return resp
}

func TestWaitHandsOverTheCompletion(t *testing.T) {
	f := newFixture(t)
	window, _, _ := seedFinished(t, f)

	resp := waitComplete(t, f, window)

	assertContains(t, resp.Text, "TASK COMPLETE")
	assertContains(t, resp.Text, "subagent-build-once")
	if got := managerStates(t, f)[onceLatestID]; got != store.StateRead {
		t.Fatalf("completion state = %q, want read", got)
	}
	if ids := waitingForDelivery(t, f); len(ids) != 0 {
		t.Fatalf("still waiting for delivery: %v", ids)
	}
}

func TestWaitLeavesOtherMessagesQueued(t *testing.T) {
	f := newFixture(t)
	registerCaller(t, f, "claude")
	window, _, name, report := seedWaitRecord(t, f, "once")
	writeDoneReport(t, report)
	from := "recado://local/" + name
	seedManagerMessage(t, f, onceEarlierID, from, "complete", report)
	seedManagerMessage(t, f, onceQuestion, from, "ask", "")
	seedManagerMessage(t, f, onceOtherID, "recado://local/other", "complete", "")
	seedManagerMessage(t, f, onceLatestID, from, "complete", report)

	waitComplete(t, f, window)

	want := []string{onceEarlierID, onceQuestion, onceOtherID}
	if got := waitingForDelivery(t, f); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("waiting for delivery = %v, want %v", got, want)
	}
}

func TestWaitKeepsTheCompletionWhenItCannotPrint(t *testing.T) {
	for name, open := range map[string]func(t *testing.T) *os.File{
		"the write fails": func(t *testing.T) *os.File {
			path := filepath.Join(t.TempDir(), "read-only")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			return out
		},
		// Writes succeed, and nobody can read them.
		"stdout is the null device": func(t *testing.T) *os.File {
			out, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			return out
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			window, _, _ := seedFinished(t, f)
			out := open(t)
			defer out.Close()
			var stderr bytes.Buffer
			cmd := exec.Command(binaryPath, "subagent", "wait", window)
			cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = f.repoDir, f.buildEnv(), out, &stderr
			err := cmd.Run()
			if name == "the write fails" && err == nil {
				t.Fatal("wait succeeded without printing")
			}

			if got := managerStates(t, f)[onceLatestID]; got != store.StateStored {
				t.Fatalf("completion state = %q, want stored; stderr:\n%s", got, stderr.String())
			}

			waitComplete(t, f, window)

			if got := managerStates(t, f)[onceLatestID]; got != store.StateRead {
				t.Fatalf("completion state after a printed wait = %q, want read", got)
			}
		})
	}
}

func TestWaitAsSomeoneElseChangesNothing(t *testing.T) {
	for name, become := range map[string]func(f *fixture){
		"another agent": func(f *fixture) { f.setEnv("RECADO_ADDR", "bystander") },
		"a plain terminal": func(f *fixture) {
			f.unsetEnv("RECADO_ADDR")
			f.unsetEnv("CLAUDECODE")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			window, _, _ := seedFinished(t, f)
			before, err := os.ReadFile(fixtureMailboxFile(f, "manager"))
			if err != nil {
				t.Fatal(err)
			}
			become(f)

			resp := waitComplete(t, f, window)

			assertContains(t, resp.Text, "TASK COMPLETE")
			if got := managerStates(t, f)[onceLatestID]; got != store.StateStored {
				t.Fatalf("completion state = %q, want stored", got)
			}
			after, err := os.ReadFile(fixtureMailboxFile(f, "manager"))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("mailbox changed: %v\n%s", err, after)
			}
		})
	}
}

func TestWaitLeavesACompletionADeliveryHasTaken(t *testing.T) {
	for name, handOver := range map[string]bool{"claimed by a delivery": false, "handed to the harness": true} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			window, _, _ := seedFinished(t, f)
			st := fixtureRecadoStore(t, f)
			if _, err := st.Mailbox("manager", store.MailboxOptions{Claim: true, HandOver: handOver}); err != nil {
				t.Fatal(err)
			}

			resp := waitComplete(t, f, window)

			assertContains(t, resp.Text, "TASK COMPLETE")
			if resp.Message == "" {
				t.Fatal("message id missing")
			}
			if got := managerStates(t, f)[onceLatestID]; got != store.StateQueued {
				t.Fatalf("completion state = %q, want queued", got)
			}
		})
	}
}

func TestWaitAfterAnIDItConsumed(t *testing.T) {
	f := newFixture(t)
	window, from, report := seedFinished(t, f)
	first := waitComplete(t, f, window)
	seedManagerMessage(t, f, "01J0000000000000000000A5BZ", from, "complete", report)

	second := waitComplete(t, f, window, "--after", first.Message)

	if second.Message == first.Message {
		t.Fatalf("message = %q twice", second.Message)
	}
	assertContains(t, second.Text, "TASK COMPLETE")
}

// registerCaller registers the manager, whom the completion is addressed to, as
// an Agent of harness.
func registerCaller(t *testing.T, f *fixture, harness string) {
	t.Helper()
	err := fixtureRecadoStore(t, f).Register(store.Agent{ID: "manager", Harness: harness, PID: os.Getpid(), Name: "manager", CWD: f.repoDir})
	if err != nil {
		t.Fatal(err)
	}
}

// A consumed completion starts no turn, so only a caller the end of its
// background wait resumes may consume it.
func TestWaitKeepsTheCompletionOfACallerItMayNotResume(t *testing.T) {
	for _, harness := range []string{"codex", "agy", "pi", "opencode", "unheard-of"} {
		t.Run(harness, func(t *testing.T) {
			f := newFixture(t)
			window, _, _ := seedFinished(t, f)
			registerCaller(t, f, harness)

			resp := waitComplete(t, f, window)

			assertContains(t, resp.Text, "TASK COMPLETE")
			if ids := waitingForDelivery(t, f); strings.Join(ids, " ") != onceLatestID {
				t.Fatalf("waiting for delivery = %v, want %s", ids, onceLatestID)
			}
		})
	}
}
