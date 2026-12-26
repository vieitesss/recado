package main

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

func newClaudeApp(t *testing.T) *app {
	t.Helper()
	for _, name := range []string{"CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_ENV_FILE", "RECADO_HARNESS", "RECADO_MANAGER"} {
		t.Setenv(name, "")
	}
	return &app{
		Root:       filepath.Join(t.TempDir(), "state"),
		Harnesses:  harness.Set{&harness.Claude{Home: t.TempDir()}},
		Machines:   testMachines(t),
		startRelay: testRelayStarter,
	}
}

func listenInbox(t *testing.T) (string, <-chan []string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "recado")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "inbox.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	lines := make(chan []string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			lines <- nil
			return
		}
		defer conn.Close()
		data, _ := io.ReadAll(conn)
		lines <- strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}()
	return sock, lines
}

func listenDrainingInbox(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "recado")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "inbox.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, _ = io.Copy(io.Discard, conn)
				_ = conn.Close()
			}()
		}
	}()
	return sock
}

func receiveInbox(t *testing.T, lines <-chan []string) []string {
	t.Helper()
	select {
	case got := <-lines:
		return got
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Claude's socket to receive a frame")
		return nil
	}
}

type stopDecision struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func TestClaudeStopHookReopensTheTurnWithWhatWaited(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "claude", "session-start")
	mustExec(t, a, "", "hook", "claude", "turn-start")

	t.Setenv("RECADO_ADDR", "asker")
	mustExec(t, a, "", "ask", "worker", "first question")
	mustExec(t, a, "", "send", "worker", "second message")

	t.Setenv("RECADO_ADDR", "worker")
	got := mustExec(t, a, "", "hook", "claude", "turn-end", "--hold")
	decision := decode[stopDecision](t, got)
	if decision.Decision != "block" {
		t.Fatalf("Stop decision = %q, want block so the turn continues", decision.Decision)
	}
	reason := decision.Reason
	if n := strings.Count(reason, "[recado] from asker"); n != 2 {
		t.Fatalf("reason holds %d messages, want both:\n%s", n, reason)
	}
	first, second := strings.Index(reason, "first question"), strings.Index(reason, "second message")
	if first < 0 || second < 0 || first > second {
		t.Errorf("reason is not in order:\n%s", reason)
	}
	if !strings.Contains(reason, "reply with: recado reply") {
		t.Errorf("reason dropped the question's reply hint:\n%s", reason)
	}

	mustExec(t, a, "", "hook", "claude", "turn-start")
	if got := mustExec(t, a, "", "hook", "claude", "turn-end", "--hold"); got != "" {
		t.Errorf("Stop with nothing waiting = %q, want no output, so nothing blocks the stop", got)
	}
}

func TestClaudeTurnStartReadsOnlyTheMessagesItsPromptContains(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	sock := listenDrainingInbox(t)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", sock)
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "claude", "session-start")

	t.Setenv("RECADO_ADDR", "asker")
	var shorts []string
	for _, body := range []string{"first waiting", "second waiting"} {
		out := strings.TrimSpace(mustExec(t, a, "", "send", "worker", body))
		shorts = append(shorts, strings.Fields(out)[0])
	}
	for _, short := range shorts {
		if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" queued" {
			t.Fatalf("after send, status = %q; want queued", got)
		}
	}

	t.Setenv("RECADO_ADDR", "worker")
	const session = `"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee"`
	turnStart := `{` + session + `,"hook_event_name":"UserPromptSubmit","prompt":"<task-notification><task-id>bhqnfqv2s</task-id></task-notification>"}`
	mustExec(t, a, turnStart, "hook", "claude", "turn-start")
	for _, short := range shorts {
		if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" stored" {
			t.Errorf("after a turn start whose prompt lacks the message, status = %q; want stored so Stop can hand it over", got)
		}
	}

	stop := `{` + session + `,"hook_event_name":"Stop"}`
	decision := decode[stopDecision](t, mustExec(t, a, stop, "hook", "claude", "turn-end", "--hold"))
	if decision.Decision != "block" || !strings.Contains(decision.Reason, "first waiting") || !strings.Contains(decision.Reason, "second waiting") {
		t.Fatalf("Stop decision = %+v; want both waiting messages handed over", decision)
	}

	prompt, err := json.Marshal(decision.Reason)
	if err != nil {
		t.Fatal(err)
	}
	continuation := `{` + session + `,"hook_event_name":"UserPromptSubmit","prompt":` + string(prompt) + `}`
	mustExec(t, a, continuation, "hook", "claude", "turn-start")
	for _, short := range shorts {
		if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" read" {
			t.Errorf("after the continuation prompt includes the message, status = %q; want read", got)
		}
	}
}

func TestClaudeStopHookHandsBackAQueuedMessageNoPromptConfirmed(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	sock := listenDrainingInbox(t)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", sock)
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "claude", "session-start")

	t.Setenv("RECADO_ADDR", "asker")
	out := strings.TrimSpace(mustExec(t, a, "", "send", "worker", "stuck queued"))
	short := strings.Fields(out)[0]
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" queued" {
		t.Fatalf("after send, status = %q; want queued", got)
	}

	t.Setenv("RECADO_ADDR", "worker")
	stop := `{"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee","hook_event_name":"Stop","stop_hook_active":false}`
	decision := decode[stopDecision](t, mustExec(t, a, stop, "hook", "claude", "turn-end", "--hold"))
	if decision.Decision != "block" || !strings.Contains(decision.Reason, "stuck queued") {
		t.Fatalf("Stop decision = %+v; want the queued message handed back", decision)
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" read" {
		t.Errorf("after Stop handed the message over, status = %q; want read", got)
	}

	next := `{"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee","hook_event_name":"Stop","stop_hook_active":true}`
	if got := mustExec(t, a, next, "hook", "claude", "turn-end", "--hold"); got != "" {
		t.Errorf("Stop after the hand-over = %q; want silence so the session can stop", got)
	}
}

func TestClaudeStopHookDeliversNothingWhenNothingWaited(t *testing.T) {
	a := newClaudeApp(t)
	sock, lines := listenInbox(t)
	t.Setenv("RECADO_ADDR", "worker")
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", sock)
	mustExec(t, a, "", "hook", "claude", "session-start")
	mustExec(t, a, "", "hook", "claude", "turn-start")
	if got := mustExec(t, a, "", "hook", "claude", "turn-end", "--hold"); got != "" {
		t.Fatalf("Stop = %q, want no output", got)
	}

	t.Setenv("RECADO_ADDR", "asker")
	mustExec(t, a, "", "ask", "worker", "are you there?")

	got := receiveInbox(t, lines)
	if len(got) != 1 {
		t.Fatalf("socket received %q, want one frame", got)
	}
	frame := decode[struct {
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	}](t, got[0])
	if frame.Type != "user" || frame.Message.Role != "user" {
		t.Fatalf("frame = %+v, want a user turn", frame)
	}
	if !strings.HasPrefix(frame.Message.Content, "[recado] from asker") || !strings.Contains(frame.Message.Content, "are you there?") {
		t.Errorf("frame content = %q, want the rendered question", frame.Message.Content)
	}
}

func TestClaudeSessionStartKeepsABacklogItCannotPush(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "claude", "session-start")

	t.Setenv("RECADO_ADDR", "asker")
	short := strings.TrimSpace(strings.Fields(mustExec(t, a, "", "ask", "worker", "backlog"))[0])

	t.Setenv("RECADO_ADDR", "worker")
	out := decode[struct {
		Pushed []string  `json:"pushed"`
		Stored []message `json:"pending"`
	}](t, mustExec(t, a, "", "hook", "claude", "session-start", "--store", "--json"))
	if len(out.Stored) != 0 {
		t.Errorf("session start handed back %d messages, want none", len(out.Stored))
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" stored" {
		t.Errorf("status = %q, want the backlog still stored", got)
	}

	mustExec(t, a, "", "hook", "claude", "turn-start")
	if got := mustExec(t, a, "", "hook", "claude", "turn-end", "--hold"); !strings.Contains(got, "backlog") {
		t.Errorf("Stop = %q, want the stored message as the next turn", got)
	}
}

func TestClaudeSessionStartPushesABacklogWhenTheSessionTakesMessages(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "claude", "session-start")

	t.Setenv("RECADO_ADDR", "asker")
	mustExec(t, a, "", "send", "worker", "backlog")

	sock, lines := listenInbox(t)
	t.Setenv("RECADO_ADDR", "worker")
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", sock)
	mustExec(t, a, "", "hook", "claude", "session-start")
	if got := receiveInbox(t, lines); len(got) != 1 || !strings.Contains(got[0], "backlog") {
		t.Errorf("socket received %q, want the backlog", got)
	}
}

func TestClaudeSessionStartNamesTheAgentFromItsHookInput(t *testing.T) {
	a := newClaudeApp(t)
	envFile := filepath.Join(t.TempDir(), "env")
	t.Setenv("RECADO_ADDR", "")
	t.Setenv("CLAUDE_ENV_FILE", envFile)

	input := `{"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee","cwd":"/tmp","hook_event_name":"SessionStart","source":"startup"}`
	mustExec(t, a, input, "hook", "claude", "session-start")
	if got := mustExec(t, a, "", "agents"); !strings.Contains(got, "01a177db") {
		t.Errorf("agents = %q, want the session id as the agent id", got)
	}
	want := "export RECADO_ADDR=01a177db\nexport RECADO_HARNESS=claude\n"
	if got, err := os.ReadFile(envFile); err != nil || string(got) != want {
		t.Errorf("session env file = %q, %v; want %q", got, err, want)
	}

	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, input, "hook", "claude", "session-start")
	if got := mustExec(t, a, "", "agents"); !strings.Contains(got, "worker") {
		t.Errorf("agents = %q, want the name the user gave the session", got)
	}
}

func TestFailedClaudeHooksDoNotBlockTheHuman(t *testing.T) {
	for _, event := range []string{"session-start", "turn-start", "turn-end"} {
		t.Run(event, func(t *testing.T) {
			a := newClaudeApp(t)
			t.Setenv("RECADO_ADDR", "")
			_, err := exec(t, a, "", "hook", "claude", event)
			if code := exitCode(err); code != 1 {
				t.Fatalf("a failed %s: exit %d, want 1, so Claude Code is not told to block (err %v)", event, code, err)
			}
			if err == nil || !strings.Contains(err.Error(), "agent id") {
				t.Errorf("the failure = %v, want the notice naming its cause", err)
			}
		})
	}

	t.Run("another harness keeps the usage error", func(t *testing.T) {
		a := &app{Root: filepath.Join(t.TempDir(), "state"), Harnesses: harness.Set{&harness.Fake{}}}
		t.Setenv("RECADO_ADDR", "")
		if _, err := exec(t, a, "", "hook", "fake", "turn-start"); exitCode(err) != 2 {
			t.Errorf("a failed fake hook: exit %d, want 2 (err %v)", exitCode(err), err)
		}
	})
}

func TestClaudeStopHookEndingAHandOverRecordsIdle(t *testing.T) {
	a := newClaudeApp(t)
	sock, lines := listenInbox(t)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", sock)
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "claude", "session-start")
	mustExec(t, a, "", "hook", "claude", "turn-start")

	t.Setenv("RECADO_ADDR", "asker")
	mustExec(t, a, "", "send", "worker", "waiting")
	t.Setenv("RECADO_ADDR", "worker")
	if got := mustExec(t, a, "", "hook", "claude", "turn-end", "--hold"); !strings.Contains(got, "waiting") {
		t.Fatalf("Stop = %q, want the waiting message", got)
	}

	cont := `{"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee","hook_event_name":"Stop","stop_hook_active":true}`
	if out := mustExec(t, a, cont, "hook", "claude", "turn-end", "--hold"); out != "" {
		t.Errorf("Stop of a hand-over turn = %q, want no output", out)
	}

	t.Setenv("RECADO_ADDR", "asker")
	mustExec(t, a, "", "send", "worker", "after the hand-over")
	select {
	case <-lines:
	case <-time.After(2 * time.Second):
		t.Fatal("the message was not pushed: the session stayed busy after the hand-over turn")
	}
}

func TestClaudeHooksFindTheAgentInTheirOwnInput(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_ADDR", "")
	input := `{"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee","hook_event_name":"UserPromptSubmit"}`

	mustExec(t, a, input, "hook", "claude", "session-start")
	mustExec(t, a, input, "hook", "claude", "turn-start")

	t.Setenv("RECADO_ADDR", "asker")
	mustExec(t, a, "", "send", "01a177db", "held while busy")
	t.Setenv("RECADO_ADDR", "")
	got := mustExec(t, a, input, "hook", "claude", "turn-end", "--hold")
	if !strings.Contains(got, "held while busy") {
		t.Errorf("Stop = %q, want the message waiting for the turn to end", got)
	}
}

const claudeSession = `"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee"`

func claudeEntry(t *testing.T, a *app, id string) store.Agent {
	t.Helper()
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	agent, err := st.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	return agent
}

func sendTo(t *testing.T, a *app, id, body string) string {
	t.Helper()
	t.Setenv("RECADO_ADDR", "asker")
	short := strings.Fields(mustExec(t, a, "", "send", id, body))[0]
	t.Setenv("RECADO_ADDR", id)
	return short
}

func wantStatus(t *testing.T, a *app, short, state string) {
	t.Helper()
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" "+state {
		t.Errorf("status = %q, want %s", got, state)
	}
}

// Claude Code runs SessionStart again after it compacts a session's context, in
// the middle of a turn or between turns.
func TestClaudeCompactionChangesNeitherStateNorMailbox(t *testing.T) {
	for _, tc := range []struct {
		name string
		busy bool
		want store.AgentState
	}{
		{"mid-turn", true, store.AgentBusy},
		{"between turns", false, store.AgentIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newClaudeApp(t)
			t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
			t.Setenv("RECADO_ADDR", "worker")
			mustExec(t, a, "", "hook", "claude", "session-start")
			if tc.busy {
				mustExec(t, a, "", "hook", "claude", "turn-start")
			}
			// The session has no inbox yet, so this is stored even while idle.
			short := sendTo(t, a, "worker", "waiting")
			before := claudeEntry(t, a, "worker")

			envFile := filepath.Join(t.TempDir(), "env")
			t.Setenv("CLAUDE_ENV_FILE", envFile)
			t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", listenDrainingInbox(t))
			compact := `{` + claudeSession + `,"hook_event_name":"SessionStart","source":"compact"}`
			out := mustExec(t, a, compact, "hook", "claude", "session-start", "--store", "--json")
			report := decode[struct {
				Pushed []string  `json:"pushed"`
				Stored []message `json:"pending"`
			}](t, out)
			if len(report.Pushed) != 0 || len(report.Stored) != 0 {
				t.Errorf("compaction reported %s, want nothing pushed or stored", out)
			}
			wantStatus(t, a, short, "stored")
			after := claudeEntry(t, a, "worker")
			if after.State != tc.want || after.StateTS != before.StateTS {
				t.Errorf("state = %s at %s, want %s at %s", after.State, after.StateTS, tc.want, before.StateTS)
			}
			want := "export RECADO_ADDR=worker\nexport RECADO_HARNESS=claude\n"
			if got, err := os.ReadFile(envFile); err != nil || string(got) != want {
				t.Errorf("session env file = %q, %v; want %q", got, err, want)
			}
		})
	}
}

// A compaction is no report that the turn is over, so a session recado first
// hears of from one must not be pushed to.
func TestClaudeCompactionOfAnUnknownSessionIsNotIdle(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", listenDrainingInbox(t))
	t.Setenv("RECADO_ADDR", "worker")
	compact := `{` + claudeSession + `,"hook_event_name":"SessionStart","source":"compact"}`
	mustExec(t, a, compact, "hook", "claude", "session-start", "--store")

	wantStatus(t, a, sendTo(t, a, "worker", "mid-turn"), "stored")
}

// Stop does not run for these turns, so their own hooks end them.
func TestClaudeInterruptedAndFailedTurnsRecordIdle(t *testing.T) {
	for event, fields := range map[string]string{
		"StopFailure": `"error":"rate_limit"`,
		"Interrupt":   `"source":"user","reason":"stop"`,
	} {
		t.Run(event, func(t *testing.T) {
			a := newClaudeApp(t)
			t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
			t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", listenDrainingInbox(t))
			t.Setenv("RECADO_ADDR", "worker")
			mustExec(t, a, "", "hook", "claude", "session-start")
			mustExec(t, a, "", "hook", "claude", "turn-start")
			waiting := sendTo(t, a, "worker", "waiting")

			input := `{` + claudeSession + `,"hook_event_name":"` + event + `",` + fields + `}`
			if out := mustExec(t, a, input, "hook", "claude", "turn-end"); out != "" {
				t.Errorf("%s hook wrote %q, want nothing: Claude Code ignores it", event, out)
			}
			wantStatus(t, a, waiting, "stored")
			if got := claudeEntry(t, a, "worker").State; got != store.AgentIdle {
				t.Errorf("state = %s, want idle", got)
			}
			wantStatus(t, a, sendTo(t, a, "worker", "after"), "queued")
		})
	}
}

// Compaction can be the first hook recado hears from a new process of a session.
func TestClaudeCompactionRecordsTheProcessItRunsIn(t *testing.T) {
	for _, state := range []store.AgentState{store.AgentBusy, store.AgentIdle} {
		t.Run(string(state), func(t *testing.T) {
			a := newClaudeApp(t)
			t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
			t.Setenv("RECADO_ADDR", "worker")
			mustExec(t, a, "", "hook", "claude", "session-start")
			want := claudeEntry(t, a, "worker")

			st, err := a.store()
			if err != nil {
				t.Fatal(err)
			}
			gone := want
			gone.PID, gone.ProcStart = 1<<30, "gone"
			gone.Endpoint, gone.Token = "gone.sock", "gone-token"
			gone.State = state
			if err := st.Rewrite(gone); err != nil {
				t.Fatal(err)
			}

			sock := listenDrainingInbox(t)
			t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", sock)
			t.Setenv("CLAUDE_CODE_MESSAGING_TOKEN", "new-token")
			compact := `{` + claudeSession + `,"hook_event_name":"SessionStart","source":"compact"}`
			mustExec(t, a, compact, "hook", "claude", "session-start", "--store")

			got := claudeEntry(t, a, "worker")
			if got.PID != want.PID || got.ProcStart != want.ProcStart || got.Endpoint != sock || got.Token != "new-token" {
				t.Errorf("entry = pid %d start %q endpoint %q token %q, want pid %d start %q endpoint %q token new-token",
					got.PID, got.ProcStart, got.Endpoint, got.Token, want.PID, want.ProcStart, sock)
			}
			if got.State != state || got.StateTS != gone.StateTS {
				t.Errorf("state = %s at %s, want %s at %s", got.State, got.StateTS, state, gone.StateTS)
			}
		})
	}
}

// A source recado cannot read says nothing about how the session began.
func TestClaudeSessionStartWithASourceThatIsNotAStringRegisters(t *testing.T) {
	for name, source := range map[string]string{"number": `5`, "object": `{"kind":"startup"}`} {
		t.Run(name, func(t *testing.T) {
			a := newClaudeApp(t)
			t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
			t.Setenv("RECADO_ADDR", "")

			input := `{` + claudeSession + `,"hook_event_name":"SessionStart","source":` + source + `}`
			mustExec(t, a, input, "hook", "claude", "session-start")

			if got := claudeEntry(t, a, "01a177db").State; got != store.AgentIdle {
				t.Errorf("state = %s, want the session registered idle", got)
			}
		})
	}
}

// A subagent's failed turn leaves the session's own turn running.
func TestClaudeSubagentStopFailureChangesNothing(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", listenDrainingInbox(t))
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "claude", "session-start")
	mustExec(t, a, "", "hook", "claude", "turn-start")
	waiting := sendTo(t, a, "worker", "waiting")
	before := claudeEntry(t, a, "worker")

	input := `{` + claudeSession + `,"hook_event_name":"StopFailure","agent_id":"a1b2","error":"rate_limit"}`
	if out := mustExec(t, a, input, "hook", "claude", "turn-end"); out != "" {
		t.Errorf("hook wrote %q, want nothing", out)
	}

	wantStatus(t, a, waiting, "stored")
	if got := claudeEntry(t, a, "worker"); got.State != before.State || got.StateTS != before.StateTS {
		t.Errorf("state = %s at %s, want %s at %s", got.State, got.StateTS, before.State, before.StateTS)
	}
}

func TestClaudePromptNotificationsAskAndToolUseResumes(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("RECADO_ADDR", "")
	const id = "01a177db"
	start := `{` + claudeSession + `,"hook_event_name":"SessionStart","source":"startup"}`
	prompt := `{` + claudeSession + `,"hook_event_name":"UserPromptSubmit","prompt":"hello"}`
	notification := `{` + claudeSession + `,"hook_event_name":"Notification","notification_type":"permission_prompt","message":"Claude needs your permission"}`
	postTool := `{` + claudeSession + `,"hook_event_name":"PostToolUse","tool_name":"Bash"}`
	postToolFailure := `{` + claudeSession + `,"hook_event_name":"PostToolUseFailure","tool_name":"Bash","agent_id":"a1b2","error":"failed"}`
	stopFailure := `{` + claudeSession + `,"hook_event_name":"StopFailure","error":"rate_limit"}`

	mustExec(t, a, start, "hook", "claude", "session-start")
	idle := claudeEntry(t, a, id)
	if out := mustExec(t, a, notification, "hook", "claude", "asking"); out != "" {
		t.Errorf("asking on idle wrote %q, want nothing", out)
	}
	if got := claudeEntry(t, a, id); got.State != store.AgentIdle || got.StateTS != idle.StateTS {
		t.Errorf("asking on idle = %s at %s, want idle at %s", got.State, got.StateTS, idle.StateTS)
	}
	mustExec(t, a, prompt, "hook", "claude", "turn-start")
	busy := claudeEntry(t, a, id)
	if out := mustExec(t, a, postTool, "hook", "claude", "resumed"); out != "" {
		t.Errorf("resumed on busy wrote %q, want nothing", out)
	}
	if got := claudeEntry(t, a, id); got.State != store.AgentBusy || got.StateTS != busy.StateTS {
		t.Errorf("resumed on busy = %s at %s, want busy at %s", got.State, got.StateTS, busy.StateTS)
	}

	waiting := sendTo(t, a, id, "waiting")
	t.Setenv("RECADO_ADDR", "")
	if out := mustExec(t, a, notification, "hook", "claude", "asking"); out != "" {
		t.Errorf("asking wrote %q, want nothing", out)
	}
	asking := claudeEntry(t, a, id)
	if asking.State != store.AgentAsking {
		t.Fatalf("state after Notification = %q, want asking", asking.State)
	}
	wantStatus(t, a, waiting, "stored")
	second := sendTo(t, a, id, "while asking")
	t.Setenv("RECADO_ADDR", "")
	wantStatus(t, a, second, "stored")
	if out := mustExec(t, a, notification, "hook", "claude", "asking"); out != "" {
		t.Errorf("second asking wrote %q, want nothing", out)
	}
	if got := claudeEntry(t, a, id); got.State != store.AgentAsking || got.StateTS != asking.StateTS {
		t.Errorf("second asking = %s at %s, want asking at %s", got.State, got.StateTS, asking.StateTS)
	}

	if out := mustExec(t, a, postToolFailure, "hook", "claude", "resumed"); out != "" {
		t.Errorf("resumed after tool failure wrote %q, want nothing", out)
	}
	if got := claudeEntry(t, a, id); got.State != store.AgentBusy {
		t.Errorf("state after PostToolUseFailure = %q, want busy", got.State)
	}
	mustExec(t, a, notification, "hook", "claude", "asking")
	if out := mustExec(t, a, postTool, "hook", "claude", "resumed"); out != "" {
		t.Errorf("resumed after tool use wrote %q, want nothing", out)
	}
	if got := claudeEntry(t, a, id); got.State != store.AgentBusy {
		t.Errorf("state after PostToolUse = %q, want busy", got.State)
	}
	mustExec(t, a, notification, "hook", "claude", "asking")
	if out := mustExec(t, a, stopFailure, "hook", "claude", "turn-end"); out != "" {
		t.Errorf("turn failure wrote %q, want nothing", out)
	}
	if got := claudeEntry(t, a, id); got.State != store.AgentIdle {
		t.Errorf("state after StopFailure = %q, want idle", got.State)
	}
	wantStatus(t, a, waiting, "stored")

	for _, event := range []string{"asking", "resumed"} {
		if out := mustExec(t, a, `{}`, "hook", "claude", event); out != "" {
			t.Errorf("%s with no session id wrote %q, want nothing", event, out)
		}
	}
	if got := claudeEntry(t, a, id); got.State != store.AgentIdle {
		t.Errorf("state after ignored events = %q, want idle", got.State)
	}
}

func TestClaudePromptStateHooksStaySilentWhenStateFails(t *testing.T) {
	start := `{` + claudeSession + `,"hook_event_name":"SessionStart","source":"startup"}`
	prompt := `{` + claudeSession + `,"hook_event_name":"UserPromptSubmit","prompt":"hello"}`
	notification := `{` + claudeSession + `,"hook_event_name":"Notification","notification_type":"permission_prompt"}`
	postTool := `{` + claudeSession + `,"hook_event_name":"PostToolUse","tool_name":"Bash"}`
	stop := `{` + claudeSession + `,"hook_event_name":"Stop"}`
	setup := func(t *testing.T) *app {
		t.Helper()
		a := newClaudeApp(t)
		t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
		t.Setenv("RECADO_ADDR", "")
		mustExec(t, a, start, "hook", "claude", "session-start")
		mustExec(t, a, prompt, "hook", "claude", "turn-start")
		return a
	}

	t.Run("read-only state directory", func(t *testing.T) {
		a := setup(t)
		readOnly := func(on bool) {
			t.Helper()
			dirMode, fileMode := os.FileMode(0o700), os.FileMode(0o600)
			if on {
				dirMode, fileMode = 0o500, 0o400
			}
			if err := setTreeModes(a.Root, dirMode, fileMode); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { _ = setTreeModes(a.Root, 0o700, 0o600) })

		readOnly(true)
		if out, err := exec(t, a, notification, "hook", "claude", "asking"); err != nil || out != "" {
			t.Fatalf("asking on a read-only state dir = %q, %v; want exit 0 and no output", out, err)
		}
		readOnly(false)
		if got := claudeEntry(t, a, "01a177db").State; got != store.AgentBusy {
			t.Errorf("state after failed asking = %q, want busy", got)
		}

		mustExec(t, a, notification, "hook", "claude", "asking")
		if got := claudeEntry(t, a, "01a177db").State; got != store.AgentAsking {
			t.Fatalf("state before resumed = %q, want asking", got)
		}
		readOnly(true)
		if out, err := exec(t, a, postTool, "hook", "claude", "resumed"); err != nil || out != "" {
			t.Fatalf("resumed on a read-only state dir = %q, %v; want exit 0 and no output", out, err)
		}
		readOnly(false)
		if got := claudeEntry(t, a, "01a177db").State; got != store.AgentAsking {
			t.Errorf("state after failed resumed = %q, want asking", got)
		}

		readOnly(true)
		if _, err := exec(t, a, stop, "hook", "claude", "turn-end"); err == nil {
			t.Errorf("turn-end on a read-only state dir succeeded, want its error reported")
		}
	})

	t.Run("damaged entry", func(t *testing.T) {
		a := setup(t)
		if err := os.WriteFile(filepath.Join(a.Root, "agents", "01a177db.json"), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, event := range []string{"asking", "resumed"} {
			if out, err := exec(t, a, notification, "hook", "claude", event); err != nil || out != "" {
				t.Errorf("%s over a damaged entry = %q, %v; want exit 0 and no output", event, out, err)
			}
		}
	})
}

func setTreeModes(root string, dirMode, fileMode os.FileMode) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.Chmod(path, dirMode)
		}
		return os.Chmod(path, fileMode)
	})
}
