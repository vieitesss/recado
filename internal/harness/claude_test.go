package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/skill"
	"github.com/vieitesss/recado/internal/store"
)

func claudeLines(t *testing.T) (string, <-chan []string) {
	t.Helper()
	sock := filepath.Join(socketDir(t), "cc.sock")
	return sock, collect(t, sock)
}

func decodeLine(t *testing.T, line string) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("socket line %q is not JSON: %v", line, err)
	}
	return got
}

func TestClaudePushWritesOneUserTurnFrame(t *testing.T) {
	sock, lines := claudeLines(t)
	want := "[recado] from asker · message (id v6t7)\nline one\nline two"
	agent := store.Agent{ID: "worker", Harness: "claude", Endpoint: sock}
	if err := (&Claude{}).Push(agent, Outgoing{Text: want}); err != nil {
		t.Fatal(err)
	}

	got := <-lines
	if len(got) != 1 {
		t.Fatalf("socket received %d lines, want one frame per push: %q", len(got), got)
	}
	frame := decodeLine(t, got[0])
	if len(frame) != 2 || frame["type"] != "user" {
		t.Fatalf("frame = %v, want {type: user, message: ...}", frame)
	}
	message, ok := frame["message"].(map[string]any)
	if !ok || len(message) != 2 {
		t.Fatalf("frame message = %v, want a role and a content", frame["message"])
	}
	if message["role"] != "user" || message["content"] != want {
		t.Errorf("message = %v, want role user and the rendered text", message)
	}
}

func TestClaudePushAuthenticatesWhenTheSessionPublishedAToken(t *testing.T) {
	sock, lines := claudeLines(t)
	agent := store.Agent{ID: "worker", Harness: "claude", Endpoint: sock, Token: "s3cret"}
	if err := (&Claude{}).Push(agent, Outgoing{Text: "hi"}); err != nil {
		t.Fatal(err)
	}

	got := <-lines
	if len(got) != 2 {
		t.Fatalf("socket received %d lines, want the auth line and the frame: %q", len(got), got)
	}
	if auth := decodeLine(t, got[0]); len(auth) != 2 || auth["type"] != "auth" || auth["token"] != "s3cret" {
		t.Errorf("first line = %v, want the session's auth token", auth)
	}
	if frame := decodeLine(t, got[1]); frame["type"] != "user" {
		t.Errorf("second line = %v, want the user frame", frame)
	}
}

func TestClaudePushFailsInsteadOfDropping(t *testing.T) {
	if err := (&Claude{}).Push(store.Agent{ID: "worker", Harness: "claude"}, Outgoing{Text: "hi"}); err == nil || !strings.Contains(err.Error(), "messaging socket") {
		t.Fatalf("Push without an endpoint = %v, want an error naming the messaging socket", err)
	}

	sock := filepath.Join(socketDir(t), "gone.sock")
	agent := store.Agent{ID: "worker", Harness: "claude", Endpoint: sock}
	if err := (&Claude{}).Push(agent, Outgoing{Text: "hi"}); err == nil {
		t.Fatal("Push to a socket nobody listens on succeeded")
	}
}

func TestDefaultRegistersClaude(t *testing.T) {
	h, ok := Default().Lookup("claude")
	if !ok {
		t.Fatal("Default does not register claude")
	}
	if h.QueuesWhileBusy() {
		t.Error("Claude Code must never be pushed to mid-turn: its socket delivers inside the running turn")
	}
	if shims, err := h.Shims(); err != nil || len(shims) != 0 {
		t.Errorf("Shims = %d files, %v; want none: Claude Code is installed through its settings file", len(shims), err)
	}
}

func TestClaudeHookSettings(t *testing.T) {
	fakeClaude(t, "2.1.335")
	home := t.TempDir()
	hooks, err := (&Claude{Home: home}).HookSettings()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".claude", "settings.json")
	if hooks.Path != want {
		t.Errorf("settings path = %s, want %s", hooks.Path, want)
	}
	wantEntries := []skill.HookEntry{
		{Event: "SessionStart", Command: "recado hook claude session-start --store"},
		{Event: "UserPromptSubmit", Command: "recado hook claude turn-start"},
		{Event: "Stop", Command: "recado hook claude turn-end --hold"},
		{Event: "StopFailure", Command: "recado hook claude turn-end"},
		{Event: "Notification", Matcher: "permission_prompt", Command: "recado hook claude asking"},
		{Event: "PostToolUse", Command: "recado hook claude resumed"},
		{Event: "PostToolUseFailure", Command: "recado hook claude resumed"},
		{Event: "Interrupt", Command: "recado hook claude turn-end"},
	}
	entries := hooks.Wanted()
	if len(entries) != len(wantEntries) {
		t.Fatalf("Wanted = %+v, want %+v", entries, wantEntries)
	}
	for i, want := range wantEntries {
		if entries[i] != want {
			t.Errorf("entry %d = %+v, want %+v", i, entries[i], want)
		}
		if !strings.HasPrefix(want.Command, hooks.Prefix) {
			t.Errorf("%q does not start with the prefix %q, so remove could not recognise it", want.Command, hooks.Prefix)
		}
	}
}

func fakePS(t *testing.T) int {
	t.Helper()
	const claudePIDinTable = 999999
	parent := os.Getppid()
	bin := t.TempDir()
	script := "#!/bin/sh\n" + fmt.Sprintf("echo '%d %d /bin/sh'\necho '%d 1 claude'\n", parent, claudePIDinTable, claudePIDinTable)
	if err := os.WriteFile(filepath.Join(bin, "ps"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return claudePIDinTable
}

func TestClaudeStartReadsTheSessionsOwnEnvironment(t *testing.T) {
	wantPID := fakePS(t)
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env")
	env := []string{
		"CLAUDE_CODE_MESSAGING_SOCKET=/tmp/cc-socks/1.sock",
		"CLAUDE_CODE_MESSAGING_TOKEN=s3cret",
		"CLAUDE_ENV_FILE=" + envFile,
	}
	agent := store.Agent{ID: "sub-1", Harness: "claude", PID: 1}
	if err := (&Claude{}).start(&agent, env); err != nil {
		t.Fatal(err)
	}
	if agent.Endpoint != "/tmp/cc-socks/1.sock" {
		t.Errorf("endpoint = %q, want the session's messaging socket", agent.Endpoint)
	}
	if agent.Token != "s3cret" {
		t.Errorf("token = %q, want the session's token", agent.Token)
	}
	if agent.State != store.AgentIdle || agent.StateTS == "" {
		t.Errorf("state = %q at %q, want the fresh session recorded idle", agent.State, agent.StateTS)
	}
	if agent.PID != wantPID {
		t.Errorf("pid = %d, want the claude process %d, not the hook's parent", agent.PID, wantPID)
	}
	want := "export RECADO_ADDR=sub-1\nexport RECADO_HARNESS=claude\n"
	if got, err := os.ReadFile(envFile); err != nil || string(got) != want {
		t.Errorf("session env file = %q, %v; want %q", got, err, want)
	}
}

func TestClaudeStartWithoutAMessagingSocket(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	agent := store.Agent{ID: "sub-1", Harness: "claude", PID: 1}
	if err := (&Claude{}).start(&agent, []string{"HOME=/tmp"}); err != nil {
		t.Fatal(err)
	}
	if agent.Endpoint != "" {
		t.Errorf("endpoint = %q, want none: the session published no socket", agent.Endpoint)
	}
	if agent.PID != 1 {
		t.Errorf("pid = %d, want the pid it had: there was no claude process to follow", agent.PID)
	}
}

func fakeClaude(t *testing.T, version string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\necho '" + version + " (Claude Code)'\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

func TestClaudeCheck(t *testing.T) {
	t.Run("claude not on PATH", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		err := (&Claude{Home: t.TempDir()}).Check()
		if err == nil || !strings.Contains(err.Error(), "PATH") {
			t.Fatalf("Check = %v, want a missing-binary error", err)
		}
	})

	t.Run("older than the first release with messaging", func(t *testing.T) {
		fakeClaude(t, "2.1.210")
		err := (&Claude{Home: t.TempDir()}).Check()
		if err == nil || !strings.Contains(err.Error(), "older than 2.1.224") {
			t.Fatalf("Check = %v, want a too-old error", err)
		}
	})

	t.Run("hooks missing, then current", func(t *testing.T) {
		fakeClaude(t, "2.1.310")
		claude := &Claude{Home: t.TempDir()}
		if err := claude.Check(); err == nil || !strings.Contains(err.Error(), "recado skill setup") {
			t.Fatalf("Check with no hooks = %v, want an install hint", err)
		}
		hooks, err := claude.HookSettings()
		if err != nil {
			t.Fatal(err)
		}
		if err := hooks.Install(); err != nil {
			t.Fatal(err)
		}
		if err := claude.Check(); err != nil {
			t.Fatalf("Check with current hooks = %v, want nil", err)
		}
	})

	t.Run("newer than the release the frame is proven on", func(t *testing.T) {
		fakeClaude(t, "2.1.400")
		claude := &Claude{Home: t.TempDir()}
		hooks, err := claude.HookSettings()
		if err != nil {
			t.Fatal(err)
		}
		if err := hooks.Install(); err != nil {
			t.Fatal(err)
		}
		err = claude.Check()
		if err == nil || !strings.Contains(err.Error(), "2.1.310") {
			t.Fatalf("Check = %v, want the proven version named", err)
		}
	})
}

func TestClaudeAncestorSkipsTheShell(t *testing.T) {
	table := map[int]process{
		100: {parent: 1, command: "claude"},
		200: {parent: 100, command: "/bin/sh"},
		300: {parent: 200, command: "recado"},
	}
	if got := claudeAncestor(300, table); got != 100 {
		t.Errorf("claudeAncestor = %d, want the claude process 100 behind the shell", got)
	}
	if got := claudeAncestor(200, table); got != 100 {
		t.Errorf("claudeAncestor = %d, want 100", got)
	}
	noClaude := map[int]process{300: {parent: 200, command: "recado"}, 200: {parent: 1, command: "/bin/sh"}}
	if got := claudeAncestor(300, noClaude); got != 0 {
		t.Errorf("claudeAncestor = %d, want none", got)
	}
	loop := map[int]process{300: {parent: 300, command: "recado"}}
	if got := claudeAncestor(300, loop); got != 0 {
		t.Errorf("claudeAncestor = %d on a loop, want none", got)
	}
}

func TestClaudeAgentIDFromHookInput(t *testing.T) {
	claude := &Claude{}
	agentID := func(input string) string {
		t.Helper()
		plan, err := claude.PrepareHook(HookRequest{Input: strings.NewReader(input)})
		if err != nil {
			t.Fatal(err)
		}
		return plan.AgentID
	}
	input := `{"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee","cwd":"/tmp","hook_event_name":"SessionStart"}`
	if id := agentID(input); id != "01a177db" {
		t.Errorf("AgentID = %q; want the session id without dashes, shortened to eight characters", id)
	}
	if id := agentID(`{"cwd":"/tmp"}`); id != "" {
		t.Errorf("AgentID = %q; the session reported no session_id", id)
	}
	if id := agentID(""); id != "" {
		t.Errorf("AgentID = %q from empty input", id)
	}
}

func TestClaudeHookReadsTheSessionFromItsInput(t *testing.T) {
	for _, tc := range []struct{ input, id string }{
		{`{"session_id":"abcd1234","stop_hook_active":"invalid"}`, "abcd1234"},
		{`{"session_id":42,"stop_hook_active":true}`, ""},
	} {
		plan, err := (&Claude{}).PrepareHook(HookRequest{Event: "turn-end", Hold: true, Input: strings.NewReader(tc.input)})
		if err != nil || plan.AgentID != tc.id {
			t.Errorf("PrepareHook(%s) = id %q, %v; want %q", tc.input, plan.AgentID, err, tc.id)
		}
	}
}

func TestClaudeHookSkipsOnlyTheFieldOfUnexpectedType(t *testing.T) {
	claude := &Claude{}
	t.Run("prompt", func(t *testing.T) {
		plan, err := claude.PrepareHook(HookRequest{Event: "turn-start", Input: strings.NewReader(`{"session_id":"abcd1234","prompt":42}`)})
		if err != nil {
			t.Fatal(err)
		}
		if plan.AgentID != "abcd1234" {
			t.Errorf("AgentID = %q, want abcd1234", plan.AgentID)
		}
		if plan.TurnPrompt != nil {
			t.Errorf("TurnPrompt = %q, want it not reported", *plan.TurnPrompt)
		}
	})
	t.Run("hook_event_name", func(t *testing.T) {
		plan, err := claude.PrepareHook(HookRequest{Event: "turn-start", Input: strings.NewReader(`{"session_id":"abcd1234","hook_event_name":7,"prompt":"hi"}`)})
		if err != nil {
			t.Fatal(err)
		}
		if plan.AgentID != "abcd1234" {
			t.Errorf("AgentID = %q, want abcd1234", plan.AgentID)
		}
		if plan.TurnPrompt == nil || *plan.TurnPrompt != "hi" {
			t.Errorf("TurnPrompt = %v, want hi", plan.TurnPrompt)
		}
	})
	t.Run("model and source", func(t *testing.T) {
		plan, err := claude.PrepareHook(HookRequest{Event: "session-start", Input: strings.NewReader(`{"session_id":"abcd1234","source":7,"model":9}`)})
		if err != nil {
			t.Fatal(err)
		}
		if plan.AgentID != "abcd1234" {
			t.Errorf("AgentID = %q, want abcd1234", plan.AgentID)
		}
		if plan.KeepSession {
			t.Error("KeepSession = true from a source that is not a string")
		}
		plan, err = claude.PrepareHook(HookRequest{Event: "session-start", Input: strings.NewReader(`{"session_id":"abcd1234","source":"compact","model":9}`)})
		if err != nil {
			t.Fatal(err)
		}
		if plan.AgentID != "abcd1234" || !plan.KeepSession {
			t.Errorf("plan = id %q keep %v, want abcd1234 and compact kept", plan.AgentID, plan.KeepSession)
		}
	})
	t.Run("agent_id", func(t *testing.T) {
		plan, err := claude.PrepareHook(HookRequest{Event: "turn-end", Hold: true, Input: strings.NewReader(`{"session_id":"abcd1234","hook_event_name":"StopFailure","agent_id":7}`)})
		if err != nil {
			t.Fatal(err)
		}
		if plan.AgentID != "abcd1234" || plan.Ignore || plan.TurnEnd != TurnEndIdle {
			t.Errorf("plan = id %q ignore %v end %v, want abcd1234, not ignored, idle", plan.AgentID, plan.Ignore, plan.TurnEnd)
		}
	})
	t.Run("session_id", func(t *testing.T) {
		plan, err := claude.PrepareHook(HookRequest{Event: "turn-end", Input: strings.NewReader(`{"session_id":42,"hook_event_name":"StopFailure"}`)})
		if err != nil {
			t.Fatal(err)
		}
		if plan.AgentID != "" || plan.TurnEnd != TurnEndIdle {
			t.Errorf("plan = id %q end %v, want no id and idle", plan.AgentID, plan.TurnEnd)
		}
	})
}

func TestClaudeHookDialect(t *testing.T) {
	claude := &Claude{}
	for _, tc := range []struct {
		name    string
		req     HookRequest
		want    HookResponse
		wantEnd TurnEnd
	}{
		{"session start", HookRequest{Event: "session-start", Store: true}, HookResponse{}, TurnEndDrain},
		{"turn start", HookRequest{Event: "turn-start"}, HookResponse{}, TurnEndDrain},
		{"stop holds the turn", HookRequest{Event: "turn-end", Hold: true}, HookResponse{StopDecision: "block"}, TurnEndHold},
		{"stop without --hold", HookRequest{Event: "turn-end"}, HookResponse{}, TurnEndDrain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.Input = strings.NewReader(`{"session_id":"abcd1234"}`)
			plan, err := claude.PrepareHook(tc.req)
			if err != nil {
				t.Fatal(err)
			}
			if plan.Response != tc.want || plan.TurnEnd != tc.wantEnd {
				t.Errorf("plan = response %+v turn end %v, want response %+v turn end %v", plan.Response, plan.TurnEnd, tc.want, tc.wantEnd)
			}
		})
	}
}

func TestClaudeHookRecordsTheReportedModel(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	input := `{"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee","hook_event_name":"SessionStart","model":"claude-sonnet-4-5"}`
	plan, err := (&Claude{}).PrepareHook(HookRequest{Event: "session-start", Input: strings.NewReader(input), Env: []string{"HOME=/tmp"}})
	if err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "01a177db", Harness: "claude"}
	if err := plan.Configure(&agent); err != nil {
		t.Fatal(err)
	}
	if agent.Model != "claude-sonnet-4-5" {
		t.Errorf("model = %q, want the model the session start reported", agent.Model)
	}

	compactInput := `{"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee","hook_event_name":"SessionStart","source":"compact"}`
	compact, err := (&Claude{}).PrepareHook(HookRequest{Event: "session-start", Input: strings.NewReader(compactInput), Env: []string{"HOME=/tmp"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := compact.Configure(&agent); err != nil {
		t.Fatal(err)
	}
	if agent.Model != "claude-sonnet-4-5" {
		t.Errorf("model after compaction = %q, want the recorded model kept", agent.Model)
	}
}

func TestClaudeWhoseChildKeepsTheOutputOpenIsRead(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\necho '2.1.335 (Claude Code)'\n/bin/sleep 3 &\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	claude := &Claude{Home: t.TempDir()}

	if err := claude.Check(); err != nil && strings.Contains(err.Error(), "claude --version") {
		t.Errorf("Check = %v, want the release it printed to be read", err)
	}
	hooks, err := claude.HookSettings()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(hooks.Wanted(), func(e skill.HookEntry) bool { return e.Event == "Interrupt" }) {
		t.Error("Interrupt is not wanted from a claude whose release has it")
	}
}

func TestClaudeThatDoesNotAnswerIsUnreadable(t *testing.T) {
	bin := t.TempDir()
	// sleep is the shell's child and keeps its stdout open after the shell is
	// killed.
	script := "#!/bin/sh\necho '2.1.335 (Claude Code)'\n/bin/sleep 30\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	claude := &Claude{Home: t.TempDir()}

	start := time.Now()
	err := claude.Check()
	if err == nil || !strings.Contains(err.Error(), "claude --version") {
		t.Errorf("Check = %v, want the version reported unreadable", err)
	}
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("Check took %s, want it to give up on claude", took)
	}
	hooks, err := claude.HookSettings()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range hooks.Wanted() {
		if entry.Event == "Interrupt" {
			t.Error("Interrupt is wanted from a claude whose release could not be read")
		}
	}
}
