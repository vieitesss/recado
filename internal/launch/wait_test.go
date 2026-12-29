package launch_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

type waitResponse struct {
	Window      string `json:"window"`
	Name        string `json:"name"`
	Report      string `json:"report"`
	Reason      string `json:"reason"`
	Message     string `json:"message,omitempty"`
	EnvProblems int    `json:"env_problems"`
	Line        string `json:"line,omitempty"`
	Text        string `json:"text,omitempty"`
}

func parseWaitJSON(t *testing.T, stdout string) waitResponse {
	t.Helper()
	var resp waitResponse
	if err := json.Unmarshal([]byte(stdout), &resp); err != nil {
		t.Fatalf("unmarshal wait JSON %q: %v", stdout, err)
	}
	return resp
}

func launchLocalForWait(t *testing.T, f *fixture, item string) launchResponse {
	t.Helper()
	stdout, stderr, code := f.runWithStdin("Build "+item+".\n",
		"launch", "--host", "local", "--stage", "build", "--item", item)
	if code != 0 {
		t.Fatalf("launch exit code = %d, want 0; stderr:\n%s", code, stderr)
	}
	return parseLaunchJSON(t, stdout)
}

func seedWaitRecord(t *testing.T, f *fixture, item string) (window, block, name, report string) {
	t.Helper()
	return seedWaitRecordInDir(t, f, item, f.repoDir)
}

func seedWaitRecordInDir(t *testing.T, f *fixture, item, worktree string) (window, block, name, report string) {
	t.Helper()
	window = "win-1"
	block = "blk-1"
	name = "subagent-build-" + item
	report = filepath.Join(f.repoDir, ".agents", "reports", item+"-build.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o755); err != nil {
		t.Fatal(err)
	}
	f.seedRecord("", stateRecord{
		Window:    window,
		Block:     block,
		Name:      name,
		Stage:     "build",
		Item:      item,
		Caller:    "recado://local/manager",
		CWD:       worktree,
		Host:      "local",
		Report:    report,
		BriefRead: true,
	})
	return window, block, name, report
}

func wrapRexOnBlock(t *testing.T, f *fixture, body string) {
	t.Helper()
	orig := filepath.Join(f.binDir, "rex.orig")
	if err := os.Rename(filepath.Join(f.binDir, "rex"), orig); err != nil {
		t.Fatalf("rename rex stub: %v", err)
	}
	writeExe(t, filepath.Join(f.binDir, "rex"), `#!/bin/sh
set -u
is_block=0
for arg in "$@"; do
    if [ "$arg" = "block" ]; then is_block=1; fi
done
if [ "$is_block" -eq 1 ]; then
`+body+`
fi
exec "`+orig+`" "$@"
`)
}

// wrapStallRestartOnSecondPoll makes the first block call take longer than
// the 1 s stall timeout, changes editPath on the second call, and prints the
// report and exit status on the fourth. Polling must stay fast through calls
// 2 and 3, while a wait that loses the restart stalls on call 3.
func wrapStallRestartOnSecondPoll(t *testing.T, f *fixture, editPath, report, procFile string) {
	t.Helper()
	calls := filepath.Join(f.root, "stall-restart-calls")
	wrapRexOnBlock(t, f, fmt.Sprintf(`
calls=1
[ -f %q ] && calls=$(( $(cat %q) + 1 ))
printf '%%s\n' "$calls" > %q
if [ "$calls" -eq 1 ]; then
    sleep 1
fi
if [ "$calls" -eq 2 ]; then
    printf 'single change\n' >> %q
fi
if [ "$calls" -ge 4 ]; then
    printf 'Done.\n' > %q
    printf '{"last_exit":{"exit_code":0}}\n' > %q
fi`, calls, calls, calls, editPath, report, procFile))
}

func TestWaitAfterCompletion(t *testing.T) {
	t.Parallel()

	t.Run("--after ignores completions up to the id and completes on a later one", func(t *testing.T) {
		f := newFixture(t)
		window, block, name, report := seedWaitRecord(t, f, "afterlater")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		const idPrefix = "01J0000000000000000000"
		from := "recado://local/" + name
		seedManagerReadMessage(t, f, idPrefix+"A1BZ", from, "complete", report)
		seedManagerReadMessage(t, f, idPrefix+"A2BZ", from, "complete", report)

		done := f.runAsync("wait", window, "--after", "A2BZ", "--idle-seconds", "60")
		waitForPollCountOrEarlyExit(t, done, f, block, 3)
		select {
		case res := <-done:
			t.Fatalf("wait exited at the anchor or an earlier completion: exit %d; stdout:\n%s stderr:\n%s", res.code, res.stdout, res.stderr)
		default:
		}

		seedManagerMessage(t, f, idPrefix+"A4BZ", "recado://local/other", "complete", report)
		seedManagerMessage(t, f, idPrefix+"A5BZ", from, "complete", report)
		laterShort := recadoShortID(t, f, "manager", idPrefix+"A5BZ")
		select {
		case res := <-done:
			if res.code != 0 {
				t.Fatalf("wait exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
			}
			resp := parseWaitJSON(t, res.stdout)
			if resp.Reason != "complete" || resp.Message != laterShort {
				t.Fatalf("reason = %q, message = %q; want complete and %q", resp.Reason, resp.Message, laterShort)
			}
		case <-time.After(testWaitTimeout):
			t.Fatal("wait did not complete on the later completion")
		}
	})

	t.Run("--after keeps idle waiting for idle-seconds", func(t *testing.T) {
		f := newFixture(t)
		window, block, name, report := seedWaitRecord(t, f, "afteridle")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		seedManagerMessage(t, f, "", "recado://local/"+name, "complete", report)
		setRecadoAgent(t, f, name, name, "idle")

		done := f.runAsync("wait", window, "--after", "0001", "--idle-seconds", "30")
		waitForPollCountOrEarlyExit(t, done, f, block, 2)
		select {
		case res := <-done:
			t.Fatalf("wait returned before idle-seconds elapsed: exit %d; stdout:\n%s stderr:\n%s", res.code, res.stdout, res.stderr)
		default:
		}
	})

	t.Run("--after id matching no completion is an error", func(t *testing.T) {
		f := newFixture(t)
		window, _, name, report := seedWaitRecord(t, f, "afterunknown")
		from := "recado://local/" + name
		seedManagerMessage(t, f, "", from, "complete", report)
		_, stderr, code := f.run("wait", window, "--after", "missing")
		if code == 0 {
			t.Fatal("expected non-zero exit for unknown --after id")
		}
		assertContains(t, stderr, "--after missing")
		assertContains(t, stderr, "matches no completion")

		resetRecadoMailbox(t, f, "manager")
		seedManagerMessage(t, f, "", "recado://local/other", "complete", report)
		_, stderr, code = f.run("wait", window, "--after", "0001")
		if code == 0 {
			t.Fatal("expected non-zero exit for --after id from another Subagent")
		}
		assertContains(t, stderr, "--after 0001")
		assertContains(t, stderr, "matches no completion")
	})

	t.Run("--after survives the anchor short id growing", func(t *testing.T) {
		f := newFixture(t)
		window, block, name, report := seedWaitRecord(t, f, "aftergrowth")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		from := "recado://local/" + name
		const idPrefix = "01J0000000000000000000"
		anchorID := idPrefix + "A2BZ"
		seedManagerReadMessage(t, f, anchorID, from, "complete", report)

		done := f.runAsync("wait", window, "--after", "a2bz", "--idle-seconds", "60")
		waitForPollCountOrEarlyExit(t, done, f, block, 3)
		select {
		case res := <-done:
			t.Fatalf("wait exited before a later completion: exit %d; stdout:\n%s stderr:\n%s", res.code, res.stdout, res.stderr)
		default:
		}

		seedManagerMessage(t, f, "01K0000000000000000000A2BZ", "recado://local/other", "complete", report)
		seedManagerMessage(t, f, idPrefix+"A5BZ", from, "complete", report)
		laterShort := recadoShortID(t, f, "manager", idPrefix+"A5BZ")
		select {
		case res := <-done:
			if res.code != 0 {
				t.Fatalf("wait exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
			}
			resp := parseWaitJSON(t, res.stdout)
			if resp.Reason != "complete" || resp.Message != laterShort {
				t.Fatalf("reason = %q, message = %q; want complete and %q", resp.Reason, resp.Message, laterShort)
			}
		case <-time.After(testWaitTimeout):
			t.Fatal("wait did not complete after the anchor short id grew")
		}
	})

	t.Run("--after accepts a unique suffix of the envelope id", func(t *testing.T) {
		f := newFixture(t)
		window, block, name, report := seedWaitRecord(t, f, "aftersuffix")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		from := "recado://local/" + name
		const idPrefix = "01J0000000000000000000"
		seedManagerReadMessage(t, f, idPrefix+"A2BZ", from, "complete", report)

		done := f.runAsync("wait", window, "--after", "0000A2BZ", "--idle-seconds", "60")
		waitForPollCountOrEarlyExit(t, done, f, block, 3)
		select {
		case res := <-done:
			t.Fatalf("wait exited before a later completion: exit %d; stdout:\n%s stderr:\n%s", res.code, res.stdout, res.stderr)
		default:
		}

		seedManagerMessage(t, f, idPrefix+"A5BZ", from, "complete", report)
		laterShort := recadoShortID(t, f, "manager", idPrefix+"A5BZ")
		select {
		case res := <-done:
			if res.code != 0 {
				t.Fatalf("wait exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
			}
			resp := parseWaitJSON(t, res.stdout)
			if resp.Reason != "complete" || resp.Message != laterShort {
				t.Fatalf("reason = %q, message = %q; want complete and %q", resp.Reason, resp.Message, laterShort)
			}
		case <-time.After(testWaitTimeout):
			t.Fatal("wait did not complete after a unique suffix")
		}
	})
}

func waitForLogCountOrEarlyExit(t *testing.T, done <-chan runResult, log func() string, needle string, n int) {
	t.Helper()
	deadline := time.Now().Add(testWaitTimeout)
	for {
		select {
		case res := <-done:
			t.Fatalf("wait exited before %d %q lines: exit %d; stdout:\n%s stderr:\n%s", n, needle, res.code, res.stdout, res.stderr)
		default:
		}
		if strings.Count(log(), needle) >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("wait did not log %d %q lines", n, needle)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func rexBlockPollCount(f *fixture, block string) int {
	return strings.Count(f.readLog("rex.log"), "block call -b "+block+" process")
}

func waitForPollCountOrEarlyExit(t *testing.T, done <-chan runResult, f *fixture, block string, n int) {
	t.Helper()
	waitForLogCountOrEarlyExit(t, done, func() string { return f.readLog("rex.log") }, "block call -b "+block+" process", n)
}

func TestWaitExitsOnInboxExitedIdleAndNoReportFailure(t *testing.T) {
	t.Parallel()

	t.Run("unknown window fails", func(t *testing.T) {
		f := newFixture(t)
		_ = launchLocalForWait(t, f, "watch")
		_, stderr, code := f.run("wait", "win-unknown")
		if code == 0 {
			t.Fatalf("expected non-zero exit for unknown window")
		}
		assertContains(t, stderr, "unknown window")
	})

	t.Run("exited without report fails", func(t *testing.T) {
		f := newFixture(t)
		launched := launchLocalForWait(t, f, "watch")
		f.setRexProcessBlock(launched.Block, `{"last_exit":{"exit_code":0}}`)
		_, stderr, code := f.run("wait", launched.Window)
		if code == 0 {
			t.Fatalf("expected non-zero exit when exited without report")
		}
		assertContains(t, stderr, "exited without writing report")
	})

	t.Run("report exists and exited returns exited without line", func(t *testing.T) {
		f := newFixture(t)
		launched := launchLocalForWait(t, f, "watch")
		f.setRexProcessBlock(launched.Block, `{"last_exit":{"exit_code":0}}`)
		if err := os.WriteFile(launched.Report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := f.run("wait", launched.Window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Window != launched.Window || resp.Name != launched.Name || resp.Report != launched.Report || resp.Reason != "exited" {
			t.Fatalf("unexpected wait response: %+v", resp)
		}
		assertNotContains(t, stdout, `"line":`)
		assertNotContains(t, stdout, `"message":`)
	})

	t.Run("resolve by subagent name", func(t *testing.T) {
		f := newFixture(t)
		launched := launchLocalForWait(t, f, "watch")
		f.setRexProcessBlock(launched.Block, `{"last_exit":{"exit_code":0}}`)
		if err := os.WriteFile(launched.Report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := f.run("wait", launched.Name)
		if code != 0 {
			t.Fatalf("wait by name exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Window != launched.Window || resp.Reason != "exited" {
			t.Fatalf("unexpected wait response: %+v", resp)
		}
	})

	t.Run("report exists and complete outranks exited and idle without claiming", func(t *testing.T) {
		f := newFixture(t)
		launched := launchLocalForWait(t, f, "watch")
		f.setRexProcessBlock(launched.Block, `{"last_exit":{"exit_code":0}}`)
		if err := os.WriteFile(launched.Report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		seedManagerMessage(t, f, "", "recado://local/"+launched.Name, "complete", launched.Report)
		setRecadoAgent(t, f, launched.Name, launched.Name, "idle")
		wantMessage := recadoShortID(t, f, "manager", defaultCompletionID)
		stdout, stderr, code := f.run("wait", launched.Window, "--idle-seconds=0")
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "complete" {
			t.Fatalf("reason = %q, want complete", resp.Reason)
		}
		if resp.Message != wantMessage {
			t.Fatalf("message = %q, want %q", resp.Message, wantMessage)
		}
	})

	t.Run("complete finds read completions and uses the latest", func(t *testing.T) {
		f := newFixture(t)
		window, _, name, report := seedWaitRecord(t, f, "readcomplete")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		from := "recado://local/" + name
		const idPrefix = "01J0000000000000000000"
		seedManagerReadMessage(t, f, idPrefix+"A1BZ", from, "complete", report)
		seedManagerReadMessage(t, f, idPrefix+"A2BZ", from, "complete", report)
		seedManagerMessage(t, f, idPrefix+"A4BZ", "recado://local/other", "complete", report)
		wantMessage := recadoShortID(t, f, "manager", idPrefix+"A2BZ")
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "complete" || resp.Message != wantMessage {
			t.Fatalf("reason = %q, message = %q; want complete and %q", resp.Reason, resp.Message, wantMessage)
		}
	})

	t.Run("inbox matches meta.report, handles null messages, and ignores other senders", func(t *testing.T) {
		f := newFixture(t)
		window, block, name, report := seedWaitRecord(t, f, "inboxshapes")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		// An empty mailbox and unrelated sender complete message must not trigger inbox;
		// once exited, wait falls through to exited.
		f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait (no mailbox) exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		if resp := parseWaitJSON(t, stdout); resp.Reason != "exited" {
			t.Fatalf("reason = %q, want exited for no mailbox", resp.Reason)
		}

		resetRecadoMailbox(t, f, "manager")
		seedManagerMessage(t, f, "", "recado://local/other-agent", "complete", report)
		stdout, stderr, code = f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait (other sender) exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		if resp := parseWaitJSON(t, stdout); resp.Reason != "exited" {
			t.Fatalf("reason = %q, want exited for other sender", resp.Reason)
		}

		// Matching sender with kind=message and matching meta.report returns complete.
		resetRecadoMailbox(t, f, "manager")
		seedManagerMessage(t, f, "", "recado://local/"+name, "message", report)
		wantMessage := recadoShortID(t, f, "manager", defaultCompletionID)
		stdout, stderr, code = f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait (meta.report) exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		if resp := parseWaitJSON(t, stdout); resp.Reason != "complete" || resp.Message != wantMessage {
			t.Fatalf("reason = %q, message = %q; want complete and %q", resp.Reason, resp.Message, wantMessage)
		}
	})

	t.Run("report exists and agent idle for N seconds returns idle", func(t *testing.T) {
		f := newFixture(t)
		launched := launchLocalForWait(t, f, "watch")
		if err := os.WriteFile(launched.Report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		setRecadoAgent(t, f, launched.Name, launched.Name, "idle")
		stdout, stderr, code := f.run("wait", launched.Window, "--idle-seconds", "1")
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "idle" {
			t.Fatalf("reason = %q, want idle", resp.Reason)
		}
		assertNotContains(t, stdout, `"message":`)
	})

	t.Run("idle-seconds 0 matches by id and returns idle immediately", func(t *testing.T) {
		f := newFixture(t)
		window, _, name, report := seedWaitRecord(t, f, "idle0")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		setRecadoAgent(t, f, name, "other-name", "idle")
		stdout, stderr, code := f.run("wait", window, "--idle-seconds=0")
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "idle" {
			t.Fatalf("reason = %q, want idle", resp.Reason)
		}
	})

	t.Run("idle timer resets when agent becomes busy again", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "100")
		window, block, name, report := seedWaitRecord(t, f, "idlereset")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		setRecadoAgent(t, f, name, name, "idle")

		done := f.runAsync("wait", window, "--idle-seconds", "1")
		waitForCondition(t, "wait to observe the agent idle", func() bool {
			select {
			case res := <-done:
				t.Fatalf("wait exited before the agent became busy: exit %d; stdout:\n%s stderr:\n%s", res.code, res.stdout, res.stderr)
			default:
			}
			return rexBlockPollCount(f, block) >= 2
		})

		setRecadoAgent(t, f, name, name, "busy")
		busyPolls := rexBlockPollCount(f, block)
		waitForCondition(t, "wait to observe the agent busy", func() bool {
			return rexBlockPollCount(f, block) >= busyPolls+2
		})
		time.Sleep(1200 * time.Millisecond)
		select {
		case res := <-done:
			t.Fatalf("wait exited idle while the agent was busy: exit %d; stdout:\n%s stderr:\n%s", res.code, res.stdout, res.stderr)
		default:
		}

		idleSince := time.Now()
		setRecadoAgent(t, f, name, name, "idle")
		var res runResult
		select {
		case res = <-done:
		case <-time.After(testWaitTimeout):
			t.Fatal("wait did not return after idle reset")
		}
		if res.code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
		}
		if resp := parseWaitJSON(t, res.stdout); resp.Reason != "idle" {
			t.Fatalf("reason = %q, want idle", resp.Reason)
		}
		if elapsed := time.Since(idleSince); elapsed < time.Second {
			t.Fatalf("idle returned after %s; want a fresh idle window of at least 1s after the agent was busy", elapsed)
		}
	})

}

func TestWaitHarnessErrors(t *testing.T) {
	t.Parallel()

	t.Run("agy quota error returns harness-error", func(t *testing.T) {
		f := newFixture(t)
		window, _, name, _ := seedWaitRecord(t, f, "watch")
		f.writeFixtureFile("rex-capture", "Gemini Models\n\nquota has been exceeded. Please try again later.\n")
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "harness-error" {
			t.Fatalf("reason = %q, want harness-error", resp.Reason)
		}
		if resp.Line != "quota has been exceeded. Please try again later." {
			t.Fatalf("line = %q", resp.Line)
		}
		if resp.Name != name {
			t.Fatalf("name = %q, want %q", resp.Name, name)
		}
	})

	t.Run("harness error outranks exited without report", func(t *testing.T) {
		f := newFixture(t)
		window, block, _, _ := seedWaitRecord(t, f, "watch")
		f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)
		f.writeFixtureFile("rex-capture", "quota has been exceeded. Please try again later.\n")
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "harness-error" {
			t.Fatalf("reason = %q, want harness-error", resp.Reason)
		}
	})

	t.Run("claude folder trust prompt returns harness-error", func(t *testing.T) {
		f := newFixture(t)
		window, _, _, _ := seedWaitRecord(t, f, "watch")
		f.writeFixtureFile("rex-capture", "Do you trust this folder?\n 1. Yes, proceed\n 2. No, exit\n")
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "harness-error" || resp.Line != "Do you trust this folder?" {
			t.Fatalf("unexpected resp: %+v", resp)
		}
	})

	t.Run("test name containing pattern words keeps polling", func(t *testing.T) {
		f := newFixture(t)
		window, _, _, _ := seedWaitRecord(t, f, "watch")
		f.writeFixtureFile("rex-capture", "PASS test_retries_when_rate_limited\nPASS test_api_error_mapping (API Error 500 fixture)\nRunning 40 more tests...\n")
		f.writeFixtureFile("rex-alive-polls", "3\n")
		stdout, stderr, code := f.run("wait", window)
		if code == 0 {
			t.Fatalf("expected non-zero exit when exited without report; stdout:\n%s", stdout)
		}
		assertNotContains(t, stdout, "harness-error")
		assertContains(t, stderr, "exited without writing report")
		calls := strings.TrimSpace(f.readLog("rex-calls"))
		if calls != "4" {
			t.Fatalf("expected 4 block calls, got %q", calls)
		}
	})

	t.Run("grep hit containing pattern word keeps polling", func(t *testing.T) {
		f := newFixture(t)
		window, _, _, _ := seedWaitRecord(t, f, "watch")
		f.writeFixtureFile("rex-capture", "grep -n overloaded src/\nsrc/fn.ts:12: function is overloaded\nthinking...\n")
		f.writeFixtureFile("rex-alive-polls", "2\n")
		stdout, stderr, code := f.run("wait", window)
		if code == 0 {
			t.Fatalf("expected non-zero exit; stdout:\n%s", stdout)
		}
		assertNotContains(t, stdout, "harness-error")
		assertContains(t, stderr, "exited without writing report")
	})

	t.Run("framed API Error returns harness-error", func(t *testing.T) {
		f := newFixture(t)
		window, _, _, _ := seedWaitRecord(t, f, "watch")
		f.writeFixtureFile("rex-capture", "Working...\nAPI Error: 529 {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n")
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "harness-error" || !strings.HasPrefix(resp.Line, "API Error: 529") {
			t.Fatalf("unexpected resp: %+v", resp)
		}
	})

	t.Run("pi no API key returns harness-error", func(t *testing.T) {
		f := newFixture(t)
		window, block, _, _ := seedWaitRecord(t, f, "watch")
		f.writeFixtureFile("rex-capture", "Working...\nError: No API key found for opencode-go.\n\nUse /login to log into a provider via OAuth or API key. See:\n  /home/user/.pi/docs/providers.md\n")
		f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "harness-error" || resp.Line != "Error: No API key found for opencode-go." {
			t.Fatalf("unexpected resp: %+v", resp)
		}
	})

	t.Run("busy agent holds error line until it is not busy for the grace", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "5")
		f.setEnv("SUBAGENT_WAIT_ERROR_GRACE_MS", "60")
		window, block, name, _ := seedWaitRecord(t, f, "busyretry")
		line := "API Error: 429 rate limit exceeded"
		f.writeFixtureFile("rex-capture", "Working...\n"+line+"\n")
		setRecadoAgent(t, f, name, name, "busy")

		done := f.runAsync("wait", window)
		waitForCondition(t, "wait to query the busy agent", func() bool {
			select {
			case res := <-done:
				t.Fatalf("wait exited while agent was busy: exit %d; stdout:\n%s stderr:\n%s", res.code, res.stdout, res.stderr)
			default:
			}
			return rexBlockPollCount(f, block) >= 5
		})
		select {
		case res := <-done:
			t.Fatalf("wait exited after busy polls with a busy agent: exit %d; stdout:\n%s stderr:\n%s", res.code, res.stdout, res.stderr)
		default:
		}

		setRecadoAgent(t, f, name, name, "idle")
		select {
		case res := <-done:
			if res.code != 0 {
				t.Fatalf("wait exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
			}
			resp := parseWaitJSON(t, res.stdout)
			if resp.Reason != "harness-error" || resp.Line != line {
				t.Fatalf("unexpected resp: %+v", resp)
			}
		case <-time.After(testWaitTimeout):
			t.Fatal("wait did not end after the agent stopped being busy for the grace")
		}
	})

	t.Run("unregistered agent ends error line at once despite grace", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "5")
		f.setEnv("SUBAGENT_WAIT_ERROR_GRACE_MS", "3600000")
		window, block, _, _ := seedWaitRecord(t, f, "unregisteredretry")
		f.setRexProcessBlock(block, `{"last_exit":null}`)
		done := f.runAsync("wait", window)
		waitForCondition(t, "wait to poll before the error appears", func() bool {
			return strings.Contains(f.readLog("rex.log"), "block call")
		})
		line := "API Error: 429 rate limit exceeded"
		setRecadoAgent(t, f, "someone-else", "someone-else", "busy")
		f.writeFixtureFile("rex-capture", "Working...\n"+line+"\n")
		select {
		case res := <-done:
			if res.code != 0 {
				t.Fatalf("wait exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
			}
			resp := parseWaitJSON(t, res.stdout)
			if resp.Reason != "harness-error" || resp.Line != line {
				t.Fatalf("unexpected resp: %+v", resp)
			}
		case <-time.After(testWaitTimeout):
			t.Fatal("wait did not end at once for an unregistered agent")
		}
	})

	t.Run("agents query failure gets the grace instead of ending wait at once", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "5")
		f.setEnv("SUBAGENT_WAIT_ERROR_GRACE_MS", "3600000")
		window, block, _, _ := seedWaitRecord(t, f, "agentsfailretry")
		line := "API Error: 429 rate limit exceeded"
		breakRecadoRegistry(t, f)
		f.writeFixtureFile("rex-capture", "Working...\n"+line+"\n")
		f.setRexProcessBlock(block, `{"last_exit":null}`)
		done := f.runAsync("wait", window)
		waitForPollCountOrEarlyExit(t, done, f, block, 3)
		select {
		case res := <-done:
			t.Fatalf("wait exited at once when the agent listing failed: exit %d; stdout:\n%s stderr:\n%s", res.code, res.stdout, res.stderr)
		default:
		}
		healRecadoRegistry(t, f)
		select {
		case res := <-done:
			if res.code != 0 {
				t.Fatalf("wait exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
			}
			resp := parseWaitJSON(t, res.stdout)
			if resp.Reason != "harness-error" || resp.Line != line {
				t.Fatalf("unexpected resp: %+v", resp)
			}
		case <-time.After(testWaitTimeout):
			t.Fatal("wait did not end once recado agents answered with an unregistered agent")
		}
	})

	t.Run("agents query failure still ends after the grace", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "5")
		f.setEnv("SUBAGENT_WAIT_ERROR_GRACE_MS", "1")
		window, block, _, _ := seedWaitRecord(t, f, "agentsfailgrace")
		line := "API Error: 429 rate limit exceeded"
		breakRecadoRegistry(t, f)
		f.writeFixtureFile("rex-capture", "Working...\n"+line+"\n")
		f.setRexProcessBlock(block, `{"last_exit":null}`)
		done := f.runAsync("wait", window)
		select {
		case res := <-done:
			if res.code != 0 {
				t.Fatalf("wait exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
			}
			resp := parseWaitJSON(t, res.stdout)
			if resp.Reason != "harness-error" || resp.Line != line {
				t.Fatalf("unexpected resp: %+v", resp)
			}
		case <-time.After(testWaitTimeout):
			t.Fatal("wait did not end after the error grace when recado agents kept failing")
		}
	})

	t.Run("lone quota title before report is not a harness error", func(t *testing.T) {
		f := newFixture(t)
		window, _, _, _ := seedWaitRecord(t, f, "lonequotabefore")
		f.writeFixtureFile("rex-capture", "Quota limit reached  (Google AI Pro)\n")
		f.writeFixtureFile("rex-alive-polls", "2\n")
		stdout, stderr, code := f.run("wait", window)
		if code == 0 {
			t.Fatalf("expected non-zero exit when the process exits; stdout:\n%s", stdout)
		}
		assertNotContains(t, stdout, "harness-error")
		assertContains(t, stderr, "exited without writing report")
	})

	t.Run("Antigravity quota dialog before report returns harness-error while agent busy", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "5")
		f.setEnv("SUBAGENT_WAIT_ERROR_GRACE_MS", "3600000")
		window, block, name, _ := seedWaitRecord(t, f, "agyquota")
		line := "Quota limit reached  (Google AI Pro)"
		setRecadoAgent(t, f, name, name, "busy")
		f.writeFixtureFile("rex-capture", line+"\n> Upgrade to AI Ultra\n")
		f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "harness-error" || resp.Line != line {
			t.Fatalf("unexpected resp: %+v", resp)
		}
	})

	t.Run("Antigravity quota dialog below an older error line returns harness-error while agent busy", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "5")
		f.setEnv("SUBAGENT_WAIT_ERROR_GRACE_MS", "3600000")
		window, _, name, _ := seedWaitRecord(t, f, "agyquotaolder")
		line := "Quota limit reached  (Google AI Pro)"
		setRecadoAgent(t, f, name, name, "busy")
		f.writeFixtureFile("rex-capture", "API error: rate limit exceeded\nWorking...\n"+line+"\n> Upgrade to AI Ultra\n")
		done := f.runAsync("wait", window)
		select {
		case res := <-done:
			if res.code != 0 {
				t.Fatalf("wait exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
			}
			resp := parseWaitJSON(t, res.stdout)
			if resp.Reason != "harness-error" || resp.Line != line {
				t.Fatalf("unexpected resp: %+v", resp)
			}
		case <-time.After(testWaitTimeout):
			t.Fatal("wait did not end at once for an open quota dialog below an older error line")
		}
	})

	t.Run("Antigravity quota dialog after report returns harness-error", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "5")
		window, block, _, report := seedWaitRecord(t, f, "agyquotaafter")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		line := "Quota limit reached  (Google AI Pro)"
		f.writeFixtureFile("rex-capture", "Working...\n"+line+"\n> Upgrade to AI Ultra\n")
		f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "harness-error" || resp.Line != line {
			t.Fatalf("unexpected resp: %+v", resp)
		}
	})

	t.Run("completion after report wins over the quota dialog", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "5")
		window, block, name, report := seedWaitRecord(t, f, "quotacomplete")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		line := "Quota limit reached  (Google AI Pro)"
		f.writeFixtureFile("rex-capture", "Working...\n"+line+"\n> Upgrade to AI Ultra\n")
		seedManagerMessage(t, f, "", "recado://local/"+name, "complete", report)
		wantMessage := recadoShortID(t, f, "manager", defaultCompletionID)
		f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "complete" || resp.Message != wantMessage {
			t.Fatalf("unexpected resp: %+v, want message %q", resp, wantMessage)
		}
	})

	t.Run("lone quota title after report is not a quota error", func(t *testing.T) {
		f := newFixture(t)
		window, block, _, report := seedWaitRecord(t, f, "lonequotaafter")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.writeFixtureFile("rex-capture", "Working...\nQuota limit reached  (Google AI Pro)\n")
		f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "exited" {
			t.Fatalf("reason = %q, want exited", resp.Reason)
		}
	})

	t.Run("other harness error line after report keeps exited reason", func(t *testing.T) {
		f := newFixture(t)
		window, block, _, report := seedWaitRecord(t, f, "othererrorafter")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.writeFixtureFile("rex-capture", "Error: No API key found for opencode-go.\n")
		f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		if resp := parseWaitJSON(t, stdout); resp.Reason != "exited" || resp.Line != "" {
			t.Fatalf("unexpected resp: %+v", resp)
		}
	})

	t.Run("source code and report mentioning no API key keeps polling", func(t *testing.T) {
		f := newFixture(t)
		window, block, _, _ := seedWaitRecord(t, f, "watch")
		f.writeFixtureFile("rex-capture", "return `No API key found for ${providerDisplay}.\n\n${getProviderLoginHelp()}`;\nNo API key found for deepseek.\nThe report says: Error: No API key found for deepseek.\n")
		f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)
		stdout, stderr, code := f.run("wait", window)
		if code == 0 {
			t.Fatalf("expected non-zero exit; stdout:\n%s", stdout)
		}
		assertNotContains(t, stdout, "harness-error")
		assertContains(t, stderr, "exited without writing report")
	})

	t.Run("ordinary work screen plus exit fails without report", func(t *testing.T) {
		f := newFixture(t)
		window, block, _, _ := seedWaitRecord(t, f, "watch")
		f.writeFixtureFile("rex-capture", "Reading subagent/internal/wait/wait.go\n1500 lines\nbuilding the payload\n")
		f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)
		_, stderr, code := f.run("wait", window)
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "exited without writing report")
	})

	t.Run("scrolled off error line beyond 20 lines is ignored", func(t *testing.T) {
		f := newFixture(t)
		window, block, _, _ := seedWaitRecord(t, f, "watch")
		var b strings.Builder
		b.WriteString("quota exceeded\n")
		for i := 1; i <= 30; i++ {
			fmt.Fprintf(&b, "line %d\n", i)
		}
		b.WriteString("reading\n")
		f.writeFixtureFile("rex-capture", b.String())
		f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)
		_, stderr, code := f.run("wait", window)
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "exited without writing report")
	})
}

func TestWaitEnvProblemsCounting(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		body string
		want int
	}{
		{
			name: "counts only lines under Environment problems",
			body: "# env build report\n\nVerdict: done.\n\n## Environment problems\n\n`bun install` timed out after 300s: exit 124.\nrex window new failed: daemon unreachable.\n\n## Choices made\n\n- counted the counter itself.\n",
			want: 2,
		},
		{
			name: "none counts 0",
			body: "Verdict: done.\n\n## Environment problems\n\nnone\n",
			want: 0,
		},
		{
			name: "missing heading counts 0",
			body: "Verdict: done.\n\n## Pre-existing\n\n- flaky fixture.\n",
			want: 0,
		},
		{
			name: "none.",
			body: "Verdict: done.\n\n## Environment problems\n\nnone.\n",
			want: 0,
		},
		{
			name: "None found.",
			body: "Verdict: done.\n\n## Environment problems\n\nNone found.\n",
			want: 0,
		},
		{
			name: "_none_",
			body: "Verdict: done.\n\n## Environment problems\n\n_none_\n",
			want: 0,
		},
		{
			name: "no problems",
			body: "Verdict: done.\n\n## Environment problems\n\nno problems\n",
			want: 0,
		},
		{
			name: "- none",
			body: "Verdict: done.\n\n## Environment problems\n\n- none\n",
			want: 0,
		},
		{
			name: "- None",
			body: "Verdict: done.\n\n## Environment problems\n\n- None\n",
			want: 0,
		},
		{
			name: "fenced none",
			body: "Verdict: done.\n\n## Environment problems\n\n```\nnone\n```\n",
			want: 0,
		},
		{
			name: "real problem line counts 1",
			body: "Verdict: done.\n\n## Environment problems\n\nbun install timed out after 300s: exit 124.\n",
			want: 1,
		},
		{
			name: "crlf report counts 0",
			body: "Verdict: done.\r\n\r\n## Environment problems\r\n\r\n- none\r\n",
			want: 0,
		},
		{
			name: "heading on last line counts 0",
			body: "Verdict: done.\n\n## Environment problems\n",
			want: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			window, _, name, report := seedWaitRecord(t, f, "env")
			seedManagerMessage(t, f, "", "recado://local/"+name, "complete", report)
			if err := os.WriteFile(report, []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			stdout, stderr, code := f.run("wait", window)
			if code != 0 {
				t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
			}
			resp := parseWaitJSON(t, stdout)
			if resp.EnvProblems != tc.want {
				t.Fatalf("env_problems = %d, want %d; stdout:\n%s", resp.EnvProblems, tc.want, stdout)
			}
		})
	}
}

func TestWaitRexFailuresAndRecovery(t *testing.T) {
	t.Parallel()

	t.Run("single rex failure without report keeps polling until report and exit", func(t *testing.T) {
		f := newFixture(t)
		window, block, _, report := seedWaitRecord(t, f, "flakyrex")
		f.writeFixtureFile("rex-block-fail-once", "1")
		f.writeFixtureFile("rex-alive-polls", "2\n")

		done := f.runAsync("wait", window)

		waitForCondition(t, "at least 2 block calls in rex.log", func() bool {
			return strings.Count(f.readLog("rex.log"), "block call -b "+block+" process") >= 2
		})
		if err := os.WriteFile(report, []byte("Done.\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		res := <-done
		if res.code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
		}
		resp := parseWaitJSON(t, res.stdout)
		if resp.Reason != "exited" {
			t.Fatalf("reason = %q, want exited", resp.Reason)
		}
	})

	t.Run("single rex failure with report does not falsely return exited", func(t *testing.T) {
		f := newFixture(t)
		window, block, _, report := seedWaitRecord(t, f, "flakyreport")
		if err := os.WriteFile(report, []byte("Done.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.writeFixtureFile("rex-block-fail-once", "1")
		f.setRexProcessBlock(block, `{"last_exit":null}`)

		done := f.runAsync("wait", window)

		waitForCondition(t, "at least 3 block calls after failed call", func() bool {
			return strings.Count(f.readLog("rex.log"), "block call -b "+block+" process") >= 3
		})
		f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)

		res := <-done
		if res.code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
		}
		resp := parseWaitJSON(t, res.stdout)
		if resp.Reason != "exited" {
			t.Fatalf("reason = %q, want exited", resp.Reason)
		}
	})

	t.Run("gives up after rex stays unreachable for SUBAGENT_REX_TIMEOUT_MS", func(t *testing.T) {
		for _, withReport := range []bool{false, true} {
			name := "without_report"
			if withReport {
				name = "with_report"
			}
			t.Run(name, func(t *testing.T) {
				f := newFixture(t)
				f.setEnv("SUBAGENT_WAIT_POLL_MS", "10")
				f.setEnv("SUBAGENT_REX_TIMEOUT_MS", "50")
				window, _, _, report := seedWaitRecord(t, f, "rexdown")
				if withReport {
					if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				f.failRexServer("local")

				stdout, stderr, code := f.run("wait", window)
				if code == 0 {
					t.Fatalf("expected non-zero exit when rex stays unreachable; stdout:\n%s", stdout)
				}
				assertContains(t, stderr, "rex unreachable")
				if strings.Count(f.readLog("rex.log"), "block call") < 2 {
					t.Fatalf("expected multiple polls before giving up, got:\n%s", f.readLog("rex.log"))
				}
			})
		}
	})

	t.Run("rex recovery resets unreachable timeout window", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "10")
		f.setEnv("SUBAGENT_REX_TIMEOUT_MS", "100")
		window, _, _, report := seedWaitRecord(t, f, "rexreset")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		// Custom rex stub: fail call 1, answer running on call 2 after sleeping
		// past the 100 ms unreachable limit, keep answering on call 3, then
		// exit on call 4. Call 2 must reset the unreachable window: without the
		// reset, call 3 is observed unreachable even though rex answered.
		writeExe(t, filepath.Join(f.binDir, "rex"), `#!/bin/sh
set -eu
calls=1
if [ -f "$FIXTURE_DIR/rex-seq" ]; then
    calls=$(($(cat "$FIXTURE_DIR/rex-seq") + 1))
fi
printf '%s\n' "$calls" > "$FIXTURE_DIR/rex-seq"
printf 'call=%s %s\n' "$calls" "$*" >> "$FIXTURE_DIR/rex.log"
case "$calls" in
    1)
        printf 'Error: rex daemon unreachable\n' >&2
        exit 1
        ;;
    2)
        sleep 0.3
        printf '{"last_exit":null}\n'
        ;;
    3)
        printf '{"last_exit":null}\n'
        ;;
    *)
        printf '{"last_exit":{"exit_code":0}}\n'
        ;;
esac
`)

		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0 (recovery should reset timeout); stderr:\n%s\nrex.log:\n%s", code, stderr, f.readLog("rex.log"))
		}
		if resp := parseWaitJSON(t, stdout); resp.Reason != "exited" {
			t.Fatalf("reason = %q, want exited", resp.Reason)
		}
	})

	t.Run("block gone error from rex is treated as exited", func(t *testing.T) {
		f := newFixture(t)
		window, block, _, report := seedWaitRecord(t, f, "gone")
		if err := os.WriteFile(report, []byte("Done.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.writeFixtureFile("rex-block-err-"+block, fmt.Sprintf("Error: block target %q not found\n", block))
		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "exited" {
			t.Fatalf("reason = %q, want exited", resp.Reason)
		}
	})
}

func TestWaitStallDetectionGitignoreAndTrackedFiles(t *testing.T) {
	t.Parallel()

	t.Run("ignored, node_modules, and .git changes do not hide a stall", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "100")
		f.setEnv("SUBAGENT_STALL_CHECK_MS", "50")
		if err := os.WriteFile(filepath.Join(f.repoDir, ".gitignore"), []byte("ignored.log\nignored_dir/\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.repoDir, "tracked.txt"), []byte("hello\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitOutput(t, f.repoDir, "add", ".gitignore", "tracked.txt")
		gitOutput(t, f.repoDir, "-c", "user.email=subagent@test", "-c", "user.name=subagent", "commit", "-q", "-m", "add tracked and gitignore")
		if err := os.MkdirAll(filepath.Join(f.repoDir, "ignored_dir"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(f.repoDir, "node_modules", "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}

		window, _, _, _ := seedWaitRecord(t, f, "stallignored")

		ignoredPath := filepath.Join(f.repoDir, "ignored.log")
		ignoredDirFile := filepath.Join(f.repoDir, "ignored_dir", "out.log")
		nmFile := filepath.Join(f.repoDir, "node_modules", "pkg", "index.js")
		gitStamp := filepath.Join(f.repoDir, ".git", "test-stamp")
		wrapRexOnBlock(t, f, fmt.Sprintf(`
printf 'tick\n' >> %q
printf 'tick\n' >> %q
printf 'tick\n' >> %q
printf 'tick\n' >> %q`, ignoredPath, ignoredDirFile, nmFile, gitStamp))

		stdout, stderr, code := f.run("wait", window, "--stall-seconds", "1")

		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "stalled" {
			t.Fatalf("reason = %q, want stalled; stdout:\n%s", resp.Reason, stdout)
		}
	})

	t.Run("force-tracked file matching gitignore prevents stall", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "50")
		f.setEnv("SUBAGENT_STALL_CHECK_MS", "0")
		if err := os.WriteFile(filepath.Join(f.repoDir, ".gitignore"), []byte("forced.log\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		forcedPath := filepath.Join(f.repoDir, "forced.log")
		if err := os.WriteFile(forcedPath, []byte("init\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitOutput(t, f.repoDir, "add", ".gitignore")
		gitOutput(t, f.repoDir, "add", "-f", "forced.log")
		gitOutput(t, f.repoDir, "-c", "user.email=subagent@test", "-c", "user.name=subagent", "commit", "-q", "-m", "add forced file")

		window, block, _, report := seedWaitRecord(t, f, "stallforced")

		procFile := filepath.Join(f.root, "rex-process-"+block+".json")
		wrapStallRestartOnSecondPoll(t, f, forcedPath, report, procFile)

		stdout, stderr, code := f.run("wait", window, "--stall-seconds", "1")
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		if resp := parseWaitJSON(t, stdout); resp.Reason != "exited" {
			t.Fatalf("reason = %q, want exited", resp.Reason)
		}
	})

	t.Run("non-git worktree skips .git and node_modules and copes with deleted files", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "100")
		f.setEnv("SUBAGENT_STALL_CHECK_MS", "50")

		nonGitDir := filepath.Join(f.root, "nongit-wt")
		for _, sub := range []string{".git", "node_modules/pkg", "ephemeral"} {
			if err := os.MkdirAll(filepath.Join(nonGitDir, sub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(nonGitDir, "main.txt"), []byte("keep\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		window, _, _, _ := seedWaitRecordInDir(t, f, "nongit", nonGitDir)

		gitFile := filepath.Join(nonGitDir, ".git", "index")
		nmFile := filepath.Join(nonGitDir, "node_modules", "pkg", "x.js")
		ephemeralFile := filepath.Join(nonGitDir, "ephemeral", "tmp.txt")
		wrapRexOnBlock(t, f, fmt.Sprintf(`
printf 'tick\n' > %q
printf 'tick\n' > %q
printf 'tick\n' > %q
rm -f %q`, gitFile, nmFile, ephemeralFile, ephemeralFile))

		stdout, stderr, code := f.run("wait", window, "--stall-seconds", "1")
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		if resp := parseWaitJSON(t, stdout); resp.Reason != "stalled" {
			t.Fatalf("reason = %q, want stalled", resp.Reason)
		}
	})

	t.Run("nested repository and submodule changes prevent stall", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "50")
		f.setEnv("SUBAGENT_STALL_CHECK_MS", "0")
		sub := filepath.Join(f.root, "subrepo")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		gitOutput(t, sub, "init", "-q")
		gitOutput(t, sub, "-c", "user.email=subagent@test", "-c", "user.name=subagent", "commit", "-q", "--allow-empty", "-m", "sub")
		gitOutput(t, f.repoDir, "-c", "user.email=subagent@test", "-c", "user.name=subagent", "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", sub, "mod")
		nested := filepath.Join(f.repoDir, "mod", "nested")
		if err := os.MkdirAll(nested, 0o755); err != nil {
			t.Fatal(err)
		}
		gitOutput(t, nested, "init", "-q")
		work := filepath.Join(nested, "work.txt")
		if err := os.WriteFile(work, []byte("init\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		window, block, _, report := seedWaitRecord(t, f, "stallnested")
		procFile := filepath.Join(f.root, "rex-process-"+block+".json")
		wrapStallRestartOnSecondPoll(t, f, work, report, procFile)

		stdout, stderr, code := f.run("wait", window, "--stall-seconds", "1")
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		if resp := parseWaitJSON(t, stdout); resp.Reason != "exited" {
			t.Fatalf("reason = %q, want exited", resp.Reason)
		}
	})

	t.Run("one file change restarts the stall time despite a future-dated file", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_WAIT_POLL_MS", "50")
		f.setEnv("SUBAGENT_STALL_CHECK_MS", "0")
		futurePath := filepath.Join(f.repoDir, "from-the-future.txt")
		if err := os.WriteFile(futurePath, []byte("future\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		future := time.Now().Add(24 * time.Hour)
		if err := os.Chtimes(futurePath, future, future); err != nil {
			t.Fatal(err)
		}
		tracked := filepath.Join(f.repoDir, "tracked.txt")
		if err := os.WriteFile(tracked, []byte("init\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitOutput(t, f.repoDir, "add", "tracked.txt")
		gitOutput(t, f.repoDir, "-c", "user.email=subagent@test", "-c", "user.name=subagent", "commit", "-q", "-m", "add tracked")
		window, block, _, report := seedWaitRecord(t, f, "stallrestart")
		procFile := filepath.Join(f.root, "rex-process-"+block+".json")
		wrapStallRestartOnSecondPoll(t, f, tracked, report, procFile)

		stdout, stderr, code := f.run("wait", window, "--stall-seconds", "1")
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		if resp := parseWaitJSON(t, stdout); resp.Reason != "exited" {
			t.Fatalf("reason = %q, want exited (file change must restart the 1 s stall time)", resp.Reason)
		}
	})

	t.Run("stall-seconds 0 disables stall detection", func(t *testing.T) {
		f := newFixture(t)
		window, block, _, report := seedWaitRecord(t, f, "stalloff")
		f.writeFixtureFile("rex-alive-polls", "3\n")

		done := f.runAsync("wait", window, "--stall-seconds", "0")

		waitForCondition(t, "2 block calls", func() bool {
			return strings.Count(f.readLog("rex.log"), "block call -b "+block+" process") >= 2
		})
		if err := os.WriteFile(report, []byte("Done.\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		res := <-done
		if res.code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", res.code, res.stderr)
		}
		resp := parseWaitJSON(t, res.stdout)
		if resp.Reason != "exited" {
			t.Fatalf("reason = %q, want exited", resp.Reason)
		}
	})
}

func TestWaitRemoteHostAndValidation(t *testing.T) {
	t.Parallel()

	t.Run("remote host record without report exits with exited error", func(t *testing.T) {
		f := newFixture(t)
		f.seedRecord("", stateRecord{
			Window: "win-rpi-1",
			Block:  "blk-rpi-1",
			Name:   "subagent-build-remote",
			Stage:  "build",
			Item:   "remote",
			Caller: "recado://local/manager",
			CWD:    f.repoDir,
			Host:   "rpi",
			Report: filepath.Join(f.repoDir, ".agents", "reports", "remote-build.md"),
		})
		f.setRexProcessBlock("blk-rpi-1", `{"last_exit":{"exit_code":0}}`)
		_, stderr, code := f.run("wait", "win-rpi-1")
		if code == 0 {
			t.Fatalf("expected non-zero exit for remote wait")
		}
		assertContains(t, stderr, "exited without writing report")
		lines := strings.Split(strings.TrimSpace(stderr), "\n")
		if len(lines) != 1 {
			t.Fatalf("expected one-line error, got:\n%s", stderr)
		}
	})

	t.Run("validation errors and help", func(t *testing.T) {
		f := newFixture(t)

		stdout, stderr, code := f.run("wait", "--help")
		if code != 0 || !strings.Contains(stdout, "subagent wait") {
			t.Fatalf("wait --help failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		assertContains(t, stdout, "--after ID")

		cases := []struct {
			args []string
			want string
		}{
			{[]string{"wait"}, "wait needs a WINDOW"},
			{[]string{"wait", "--idle-seconds"}, "wait: --idle-seconds needs a value"},
			{[]string{"wait", "--after"}, "wait: --after needs a value"},
			{[]string{"wait", "--after="}, "wait: --after needs a value"},
			{[]string{"wait", "--idle-seconds", "-1", "win-1"}, "wait: --idle-seconds takes a non-negative integer, not -1"},
			{[]string{"wait", "--stall-seconds", "abc", "win-1"}, "wait: --stall-seconds takes a non-negative integer, not abc"},
			{[]string{"wait", "--idle-seconds", "9223372037", "win-1"}, "wait: --idle-seconds must be at most 9223372036 seconds, not 9223372037"},
			{[]string{"wait", "--stall-seconds", "9223372037", "win-1"}, "wait: --stall-seconds must be at most 9223372036 seconds, not 9223372037"},
			{[]string{"wait", "--idle-seconds", "99999999999999999999", "win-1"}, "wait: --idle-seconds must be at most 9223372036 seconds, not 99999999999999999999"},
			{[]string{"wait", "--bogus", "win-1"}, "wait: unexpected option: --bogus"},
			{[]string{"wait", "win-1", "extra"}, "wait: unexpected argument: extra"},
		}
		for _, tc := range cases {
			_, stderr, code := f.run(tc.args...)
			if code == 0 {
				t.Fatalf("args %v unexpectedly succeeded", tc.args)
			}
			assertContains(t, stderr, tc.want)
		}
		for _, flag := range []string{"--idle-seconds", "--stall-seconds"} {
			_, stderr, code := f.run("wait", flag, "9223372036")
			if code == 0 || !strings.Contains(stderr, "wait needs a WINDOW") {
				t.Fatalf("%s 9223372036 should be accepted before target validation: code=%d stderr=%q", flag, code, stderr)
			}
		}
	})

	t.Run("incomplete window state fails", func(t *testing.T) {
		f := newFixture(t)
		f.seedRecord("", stateRecord{
			Window: "win-bad",
			Name:   "subagent-build-bad",
			Host:   "local",
		})
		_, stderr, code := f.run("wait", "win-bad")
		if code == 0 {
			t.Fatalf("expected non-zero exit for incomplete state")
		}
		assertContains(t, stderr, "incomplete window state for win-bad")
	})

	t.Run("resolves recado://HOST/<name> and rejects unknown/malformed recado targets", func(t *testing.T) {
		f := newFixture(t)
		f.writeMachinesTOML("[machines.rpi]\nkind = \"ssh\"\ntarget = \"pi-ssh\"\n")
		_, _, name, report := seedWaitRecord(t, f, "recado-local")
		if err := os.WriteFile(report, []byte("## Report\nok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		seedManagerMessage(t, f, "", "recado://local/"+name, "complete", report)
		wantMessage := recadoShortID(t, f, "manager", defaultCompletionID)

		stdout, stderr, code := f.run("wait", "recado://local/"+name)
		if code != 0 {
			t.Fatalf("wait recado://local exit=%d stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Name != name || resp.Reason != "complete" || resp.Message != wantMessage {
			t.Fatalf("unexpected wait response: %+v, want message %q", resp, wantMessage)
		}

		f.seedRecord("win-rpi.json", stateRecord{
			Window: "win-rpi",
			Block:  "blk-rpi",
			Name:   "subagent-build-remote",
			Caller: "recado://local/manager",
			CWD:    f.repoDir,
			Host:   "rpi",
			Report: filepath.Join(f.repoDir, ".agents", "reports", "remote.md"),
		})
		remoteReportPath := filepath.Join(f.repoDir, ".agents", "reports", "remote.md")
		if err := os.WriteFile(remoteReportPath, []byte("Remote report.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.setRexProcessBlock("blk-rpi", `{"last_exit":{"exit_code":0}}`)
		stdout, stderr, code = f.run("wait", "recado://rpi/subagent-build-remote")
		if code != 0 {
			t.Fatalf("wait recado://rpi exit=%d stderr:\n%s", code, stderr)
		}
		if resp := parseWaitJSON(t, stdout); resp.Name != "subagent-build-remote" || resp.Reason != "exited" {
			t.Fatalf("unexpected wait response: %+v", resp)
		}

		for _, bad := range []string{"recado://other-machine/" + name, "recado://local/" + name + "/", "recado://local"} {
			_, stderr, code = f.run("wait", bad)
			if code == 0 {
				t.Fatalf("expected non-zero exit for %q", bad)
			}
			assertContains(t, stderr, "unknown window or Subagent name")
		}
	})
}

func TestWaitIgnoredSignalsDoNotStopWait(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		sig  syscall.Signal
	}{
		{name: "SIGHUP", sig: syscall.SIGHUP},
		{name: "SIGINT", sig: syscall.SIGINT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.setEnv("SUBAGENT_WAIT_POLL_MS", "20")
			window, block, _, report := seedWaitRecord(t, f, "ignored-signal")
			f.setRexProcessBlock(block, `{"last_exit":null}`)

			cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf("trap '' HUP INT TERM; exec '%s' subagent wait '%s'", binaryPath, window))
			cmd.Dir = f.repoDir
			cmd.Env = f.buildEnv()
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			proc := startCmd(t, cmd)
			waitForCondition(t, "wait to poll rex", func() bool {
				return strings.Contains(f.readLog("rex.log"), "block call -b "+block+" process")
			})
			basePolls := strings.Count(f.readLog("rex.log"), "block call -b "+block+" process")
			if err := cmd.Process.Signal(tc.sig); err != nil {
				t.Fatalf("send %s: %v", tc.name, err)
			}
			waitForCondition(t, "two more polls after ignored "+tc.name, func() bool {
				select {
				case <-proc.done:
					t.Fatalf("wait exited after ignored %s: %v\nstderr:\n%s", tc.name, proc.err, stderr.String())
				default:
				}
				return strings.Count(f.readLog("rex.log"), "block call -b "+block+" process") >= basePolls+2
			})
			if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			f.setRexProcessBlock(block, `{"last_exit":{"exit_code":0}}`)
			if err := proc.wait(); err != nil {
				t.Fatalf("wait failed after ignored %s: %v\nstderr:\n%s", tc.name, err, stderr.String())
			}
			if got := parseWaitJSON(t, stdout.String()); got.Reason != "exited" {
				t.Fatalf("reason = %q, want exited", got.Reason)
			}
		})
	}
}

func TestWaitReadsStoredStateWithoutRecadoOnPath(t *testing.T) {
	t.Run("completes from a stored message", func(t *testing.T) {
		f := newFixture(t)
		window, block, name, report := seedWaitRecord(t, f, "norecado-complete")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		seedManagerMessage(t, f, "", "recado://local/"+name, "complete", report)
		wantMessage := recadoShortID(t, f, "manager", defaultCompletionID)
		f.setRexProcessBlock(block, `{"last_exit":null}`)
		setPathWithoutRecado(t, f)

		stdout, stderr, code := f.run("wait", window)
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		resp := parseWaitJSON(t, stdout)
		if resp.Reason != "complete" || resp.Message != wantMessage {
			t.Fatalf("reason = %q, message = %q; want complete and %q", resp.Reason, resp.Message, wantMessage)
		}
	})

	t.Run("returns idle from the registry", func(t *testing.T) {
		f := newFixture(t)
		window, block, name, report := seedWaitRecord(t, f, "norecado-idle")
		if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		setRecadoAgent(t, f, name, name, "idle")
		f.setRexProcessBlock(block, `{"last_exit":null}`)
		setPathWithoutRecado(t, f)

		stdout, stderr, code := f.run("wait", window, "--idle-seconds", "0")
		if code != 0 {
			t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		if resp := parseWaitJSON(t, stdout); resp.Reason != "idle" {
			t.Fatalf("reason = %q, want idle", resp.Reason)
		}
	})
}

func TestWaitCompletionReadLeavesMessageClaimable(t *testing.T) {
	f := newFixture(t)
	window, block, name, report := seedWaitRecord(t, f, "peekclaim")
	if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	seedManagerMessage(t, f, "", "recado://local/"+name, "complete", report)
	f.setRexProcessBlock(block, `{"last_exit":null}`)

	stdout, stderr, code := f.run("wait", window)
	if code != 0 {
		t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	if resp := parseWaitJSON(t, stdout); resp.Reason != "complete" {
		t.Fatalf("reason = %q, want complete", resp.Reason)
	}

	st := fixtureRecadoStore(t, f)
	claimable, err := st.Mailbox("manager", store.MailboxOptions{ClaimableOnly: true})
	if err != nil {
		t.Fatalf("read claimable messages: %v", err)
	}
	if len(claimable) != 1 || claimable[0].Envelope.ID != defaultCompletionID || claimable[0].State != store.StateStored {
		t.Fatalf("after wait peek: claimable = %+v, want the stored completion %s", claimable, defaultCompletionID)
	}
	claimed, err := st.Mailbox("manager", store.MailboxOptions{Claim: true})
	if err != nil {
		t.Fatalf("claim stored completion: %v", err)
	}
	if len(claimed) != 1 || claimed[0].Envelope.ID != defaultCompletionID || claimed[0].State != store.StateQueued {
		t.Fatalf("claim = %+v, want queued completion %s", claimed, defaultCompletionID)
	}
	msgs, err := st.Messages("manager")
	if err != nil {
		t.Fatalf("read mailbox after claim: %v", err)
	}
	if len(msgs) != 1 || msgs[0].State != store.StateQueued {
		t.Fatalf("mailbox after claim = %+v, want queued completion", msgs)
	}
}

func TestWaitSurvivesDamagedMailboxLine(t *testing.T) {
	f := newFixture(t)
	window, block, name, report := seedWaitRecord(t, f, "damagedmail")
	if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	seedManagerMessage(t, f, "", "recado://local/"+name, "complete", report)
	appendDamagedMailboxLine(t, f, "manager")
	setRecadoAgent(t, f, name, name, "idle")
	f.setRexProcessBlock(block, `{"last_exit":null}`)

	stdout, stderr, code := f.run("wait", window, "--idle-seconds", "0")
	if code != 0 {
		t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	if resp := parseWaitJSON(t, stdout); resp.Reason != "idle" {
		t.Fatalf("reason = %q, want idle", resp.Reason)
	}
}

func TestWaitSurvivesDamagedRegistryEntry(t *testing.T) {
	f := newFixture(t)
	window, block, name, report := seedWaitRecord(t, f, "damagedreg")
	if err := os.WriteFile(report, []byte("Summary\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	setRecadoAgent(t, f, name, name, "idle")
	writeDamagedRecadoRegistryEntry(t, f, "damagedpeer")
	f.setRexProcessBlock(block, `{"last_exit":null}`)

	stdout, stderr, code := f.run("wait", window, "--idle-seconds", "0")
	if code != 0 {
		t.Fatalf("wait exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	if resp := parseWaitJSON(t, stdout); resp.Reason != "idle" {
		t.Fatalf("reason = %q, want idle", resp.Reason)
	}
}

func TestWaitRemoteFinalCopyFailureClearsWhenAgentContinues(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.setEnv("SUBAGENT_WAIT_POLL_MS", "10")
	rf.setEnv("SUBAGENT_REMOTE_REPORT_POLL_MS", "20")
	rf.setEnv("SUBAGENT_REX_TIMEOUT_MS", "100")
	resp := launchRemoteForReturn(t, rf, "w")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Done.\n")
	rf.setRexProcessBlock(resp.Block, `{"last_exit":null}`)
	rf.writeFixtureFile("recado-agents-rpi.json", fmt.Sprintf(`{"agents":[{"id":%q,"address":"recado://rpi/%s","name":%q,"state":"idle","live":true}]}`, rec.Name, rec.Name, rec.Name))

	sshPath := filepath.Join(rf.binDir, "ssh")
	orig, err := os.ReadFile(sshPath)
	if err != nil {
		t.Fatalf("read ssh stub: %v", err)
	}
	writeExe(t, sshPath, fmt.Sprintf(`#!/bin/sh
case "$*" in *'exit 3; fi; cat'*)
    echo x >>"$FIXTURE_DIR/copies"
    if [ "$(wc -l <"$FIXTURE_DIR/copies")" -eq 2 ]; then
        printf '{"agents":[{"id":%q,"address":"recado://rpi/%s","name":%q,"state":"busy","live":true}]}\n' >"$FIXTURE_DIR/recado-agents-rpi.json"
        exit 255
    fi
    ;;
esac
`, rec.Name, rec.Name, rec.Name)+string(orig))

	done := rf.runAsync("wait", rec.Name, "--idle-seconds", "0")

	copies := func() int {
		return strings.Count(rf.readLog("copies"), "x\n")
	}
	waitForCondition(t, "second copy to fail", func() bool { return copies() >= 2 })

	basePolls := strings.Count(rf.readLog("rex.log"), "rpi block call -b "+resp.Block+" process")
	waitForCondition(t, "wait to keep polling after the failed final copy", func() bool {
		select {
		case res := <-done:
			t.Fatalf("wait ended after a failed final copy while the agent was working: code=%d stdout=%s stderr=%s",
				res.code, res.stdout, res.stderr)
		default:
		}
		return strings.Count(rf.readLog("rex.log"), "rpi block call -b "+resp.Block+" process") >= basePolls+15
	})

	rf.writeFixtureFile("recado-agents-rpi.json", fmt.Sprintf(`{"agents":[{"id":%q,"address":"recado://rpi/%s","name":%q,"state":"idle","live":true}]}`, rec.Name, rec.Name, rec.Name))
	var res runResult
	select {
	case res = <-done:
	case <-time.After(testWaitTimeout):
		t.Fatal("wait did not finish after the agent became idle")
	}
	if res.code != 0 {
		t.Fatalf("wait exit = %d, stderr:\n%s", res.code, res.stderr)
	}
	if got := parseWaitJSON(t, res.stdout); got.Reason != "idle" {
		t.Fatalf("reason = %q, want idle", got.Reason)
	}
	if data, err := os.ReadFile(rec.Report); err != nil || string(data) != "Done.\n" {
		t.Fatalf("local report = %q, err=%v", data, err)
	}
}

func TestWaitGoodCopyStopsCopyFailureTimer(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.setEnv("SUBAGENT_WAIT_POLL_MS", "10")
	rf.setEnv("SUBAGENT_REMOTE_REPORT_POLL_MS", "10")
	rf.setEnv("SUBAGENT_REX_TIMEOUT_MS", "200")
	resp := launchRemoteForReturn(t, rf, "w")
	rec := rf.onlyRecord()
	rf.setRexProcessBlock(resp.Block, `{"last_exit":null}`)
	rf.failSSHTarget("pi-ssh")

	done := rf.runAsync("wait", rec.Name)
	copyCalls := func() int {
		return strings.Count(rf.readLog("ssh.log"), "exit 3; fi; cat")
	}
	waitForCondition(t, "first copy to fail", func() bool { return copyCalls() >= 1 })
	if err := os.Remove(filepath.Join(rf.root, "ssh-fail-pi-ssh")); err != nil {
		t.Fatalf("remove ssh fail: %v", err)
	}
	waitForCondition(t, "a good copy after the failure", func() bool {
		select {
		case res := <-done:
			t.Fatalf("wait ended before the good copy: code=%d stdout=%s stderr=%s", res.code, res.stdout, res.stderr)
		default:
		}
		return copyCalls() >= 2
	})

	baseCopies := copyCalls()
	waitForCondition(t, "copies past the old failure timeout", func() bool {
		select {
		case res := <-done:
			t.Fatalf("wait failed after a good copy stopped the copy failure timer: code=%d stdout=%s stderr=%s", res.code, res.stdout, res.stderr)
		default:
		}
		return copyCalls() >= baseCopies+25
	})

	writeRemoteReport(t, rec.RemoteReport, "Done.\n")
	rf.setRexProcessBlock(resp.Block, `{"last_exit":{"exit_code":0}}`)
	var res runResult
	select {
	case res = <-done:
	case <-time.After(testWaitTimeout):
		t.Fatal("wait did not finish after the report appeared")
	}
	if res.code != 0 {
		t.Fatalf("wait exit = %d, stderr:\n%s", res.code, res.stderr)
	}
	if got := parseWaitJSON(t, res.stdout); got.Reason != "exited" {
		t.Fatalf("reason = %q, want exited", got.Reason)
	}
	if data, err := os.ReadFile(rec.Report); err != nil || string(data) != "Done.\n" {
		t.Fatalf("local report = %q, err=%v", data, err)
	}
}
