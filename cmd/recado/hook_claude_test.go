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
)

func newClaudeApp(t *testing.T) *app {
	t.Helper()
	for _, name := range []string{"CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_ENV_FILE", "RECADO_HARNESS"} {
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
		Pushed  []string  `json:"pushed"`
		Pending []message `json:"pending"`
	}](t, mustExec(t, a, "", "hook", "claude", "session-start", "--store", "--json"))
	if len(out.Pending) != 0 {
		t.Errorf("session start handed back %d messages, want none", len(out.Pending))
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
