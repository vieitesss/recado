package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/skill"
	"github.com/vieitesss/recado/internal/store"
)

func testCodexHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	return home
}

func TestCodexAgentIDIsTheSessionTail(t *testing.T) {
	codexID := func(thread string) string {
		id, _ := (&Codex{}).SessionID([]string{"CODEX_THREAD_ID=" + thread})
		return id
	}
	first := "01a2231d-2d78-7922-9df2-27c155547f35"
	second := "01a2231d-b7a5-75c2-bc9e-e34da12e2b17"
	if got, want := codexID(first), "55547f35"; got != want {
		t.Errorf("SessionID(%q) = %q, want %q", first, got, want)
	}
	if got, want := codexID(second), "a12e2b17"; got != want {
		t.Errorf("SessionID(%q) = %q, want %q", second, got, want)
	}
	if codexID(first) == codexID(second) {
		t.Fatal("two sessions sharing a prefix got the same recado id, so one would take the other's mailbox")
	}
	if got, want := codexID("01A2231D-2D78-7922-9DF2-27C155547F35"), "55547f35"; got != want {
		t.Errorf("SessionID of an upper-case id = %q, want the lower-case %q", got, want)
	}
	if got, want := codexID("  abcd1234  "), "abcd1234"; got != want {
		t.Errorf("SessionID of a short id = %q, want %q", got, want)
	}
}

func TestCodexSessionID(t *testing.T) {
	codex := &Codex{}
	const thread = "01a22324-725f-7730-8039-0d61749eea77"
	cases := []struct {
		name string
		env  []string
		want string
		ok   bool
	}{
		{"nothing", []string{"HOME=/tmp"}, "", false},
		{"thread id", []string{"CODEX_THREAD_ID=" + thread}, "749eea77", true},
		{"session id fallback", []string{"CODEX_SESSION_ID=" + thread}, "749eea77", true},
		{"thread id wins", []string{"CODEX_THREAD_ID=01a2231d-2d78-7922-9df2-27c155547f35", "CODEX_SESSION_ID=" + thread}, "55547f35", true},
		{"empty thread id", []string{"CODEX_THREAD_ID="}, "", false},
		{"invalid thread id", []string{"CODEX_THREAD_ID=!!!"}, "", false},
		{"inherited address ignored", []string{"RECADO_HARNESS=pi", "RECADO_ADDR=parent", "CODEX_THREAD_ID=" + thread}, "749eea77", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id, ok := codex.SessionID(c.env)
			if id != c.want || ok != c.ok {
				t.Errorf("SessionID(%q) = %q, %v; want %q, %v", c.env, id, ok, c.want, c.ok)
			}
		})
	}
}

func TestDefaultRegistersCodex(t *testing.T) {
	h, ok := Default().Lookup("codex")
	if !ok {
		t.Fatal("Default does not register codex")
	}
	if h.QueuesWhileBusy() {
		t.Error("Codex must never be pushed to mid-turn: a queued message becomes a new turn after it")
	}
	if single, ok := h.(SingleSession); !ok || single.SingleSession() {
		t.Error("Codex must not report one session per process: hooks run under the shared app-server, so every session has its parent's pid and a new id supersedes nothing")
	}
	hooks, ok := h.(Hooks)
	if !ok || !hooks.FailOpen() {
		t.Error("a broken Codex hook must not block the user's session")
	}
	if shims, err := h.Shims(); err != nil || len(shims) != 0 {
		t.Errorf("Shims = %d files, %v; want none: Codex is installed through its hooks file", len(shims), err)
	}
	if _, ok := h.(Settings); !ok {
		t.Error("Codex is not installed through its hooks file")
	}
}

func TestCodexHookSettings(t *testing.T) {
	home := t.TempDir()
	hooks, err := (&Codex{Home: home}).HookSettings()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "hooks.json"); hooks.Path != want {
		t.Errorf("hooks path = %s, want %s", hooks.Path, want)
	}
	wantEntries := []skill.HookEntry{
		{Event: "SessionStart", Command: "recado hook codex session-start --store"},
		{Event: "UserPromptSubmit", Command: "recado hook codex turn-start"},
		{Event: "Stop", Command: "recado hook codex turn-end --hold"},
		{Event: "Interrupt", Command: "recado hook codex interrupt"},
		{Event: "SessionEnd", Command: "recado hook codex session-end"},
		{Event: "PermissionRequest", Command: "recado hook codex asking"},
		{Event: "PostToolUse", Command: "recado hook codex resumed"},
	}
	if len(hooks.Entries) != len(wantEntries) {
		t.Fatalf("Entries = %+v, want %+v", hooks.Entries, wantEntries)
	}
	for i, want := range wantEntries {
		if hooks.Entries[i] != want {
			t.Errorf("entry %d = %+v, want %+v", i, hooks.Entries[i], want)
		}
		if !strings.HasPrefix(want.Command, hooks.Prefix) {
			t.Errorf("%q does not start with the prefix %q, so remove could not recognise it", want.Command, hooks.Prefix)
		}
	}
}

func TestCodexHookSettingsFollowsCodexHome(t *testing.T) {
	home := testCodexHome(t)
	hooks, err := (&Codex{}).HookSettings()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "hooks.json"); hooks.Path != want {
		t.Errorf("hooks path = %s, want $CODEX_HOME/hooks.json %s", hooks.Path, want)
	}

	explicit := t.TempDir()
	hooks, err = (&Codex{Home: explicit}).HookSettings()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(explicit, "hooks.json"); hooks.Path != want {
		t.Errorf("hooks path = %s, want the explicit codex home %s", hooks.Path, want)
	}
}

func TestCodexHookSettingsPreserveTheUsersHooks(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "hooks.json")
	user := `{
  "hooks": {
    "SessionStart": [
      {"hooks": [{"type": "command", "command": "~/.codex/hooks/logger.sh"}]}
    ],
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "~/.codex/hooks/guard.sh", "timeout": 5}]}
    ]
  }
}`
	if err := os.WriteFile(path, []byte(user), 0o644); err != nil {
		t.Fatal(err)
	}
	hooks, err := (&Codex{Home: home}).HookSettings()
	if err != nil {
		t.Fatal(err)
	}
	if err := hooks.Install(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("hooks.json after install is not JSON: %v\n%s", err, data)
	}
	commands := func(event string) []string {
		var out []string
		for _, group := range got.Hooks[event] {
			for _, h := range group.Hooks {
				out = append(out, h.Command)
			}
		}
		return out
	}
	if groups := got.Hooks["PreToolUse"]; len(groups) != 1 || groups[0].Matcher != "Bash" || len(groups[0].Hooks) != 1 || groups[0].Hooks[0].Command != "~/.codex/hooks/guard.sh" || groups[0].Hooks[0].Timeout != 5 {
		t.Errorf("PreToolUse = %+v, want the user's entry untouched", got.Hooks["PreToolUse"])
	}
	if got := commands("SessionStart"); len(got) != 2 || got[0] != "~/.codex/hooks/logger.sh" || got[1] != "recado hook codex session-start --store" {
		t.Errorf("SessionStart commands = %q, want the user's logger then recado's session start", got)
	}
	for _, cmd := range []string{
		"recado hook codex turn-start",
		"recado hook codex turn-end --hold",
		"recado hook codex interrupt",
		"recado hook codex asking",
		"recado hook codex resumed",
	} {
		if !strings.Contains(string(data), cmd) {
			t.Errorf("hooks.json holds no %q:\n%s", cmd, data)
		}
	}
	if state, err := hooks.Inspect(); err != nil || state != skill.Current {
		t.Errorf("Inspect = %v, %v; want current", state, err)
	}
	if removed, err := hooks.Remove(); err != nil || !removed {
		t.Fatalf("Remove = %v, %v; want true, nil", removed, err)
	}
	if data, err = os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"~/.codex/hooks/logger.sh", "~/.codex/hooks/guard.sh", `"matcher"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("after remove hooks.json lost %q:\n%s", want, data)
		}
	}
	if strings.Contains(string(data), "recado hook codex") {
		t.Errorf("after remove hooks.json still holds recado's entries:\n%s", data)
	}
}

const fourCodexHooks = `{
  "hooks": {
    "SessionStart": [
      {"hooks": [{"type": "command", "command": "recado hook codex session-start --store"}]}
    ],
    "UserPromptSubmit": [
      {"hooks": [{"type": "command", "command": "recado hook codex turn-start"}]}
    ],
    "Stop": [
      {"hooks": [
        {"type": "command", "command": "recado hook codex turn-end --hold"}
      ]}
    ],
    "Interrupt": [
      {"hooks": [{"type": "command", "command": "recado hook codex interrupt"}]}
    ],
    "SessionEnd": [
      {"hooks": [{"type": "command", "command": "~/.codex/hooks/end-log.sh", "timeout": 5}]}
    ],
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "~/.codex/hooks/guard.sh", "timeout": 5}]}
    ]
  }
}`

func TestCodexHookSettingsUpgradesAFourEntryFile(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "hooks.json")
	if err := os.WriteFile(path, []byte(fourCodexHooks), 0o644); err != nil {
		t.Fatal(err)
	}
	hooks, err := (&Codex{Home: home}).HookSettings()
	if err != nil {
		t.Fatal(err)
	}
	if state, err := hooks.Inspect(); err != nil || state != skill.Outdated {
		t.Fatalf("Inspect before upgrade = %v, %v; want outdated", state, err)
	}
	if err := hooks.Install(); err != nil {
		t.Fatal(err)
	}
	if state, err := hooks.Inspect(); err != nil || state != skill.Current {
		t.Fatalf("Inspect after upgrade = %v, %v; want current", state, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("hooks.json after upgrade is not JSON: %v\n%s", err, data)
	}
	commands := func(event string) []string {
		var out []string
		for _, group := range got.Hooks[event] {
			for _, hook := range group.Hooks {
				out = append(out, hook.Command)
			}
		}
		return out
	}
	for _, cmd := range []string{
		"recado hook codex session-start --store",
		"recado hook codex turn-start",
		"recado hook codex turn-end --hold",
		"recado hook codex interrupt",
		"recado hook codex session-end",
	} {
		if !strings.Contains(string(data), cmd) {
			t.Errorf("upgraded hooks.json holds no %q:\n%s", cmd, data)
		}
	}
	if got := commands("SessionEnd"); len(got) != 2 || got[0] != "~/.codex/hooks/end-log.sh" || got[1] != "recado hook codex session-end" {
		t.Errorf("SessionEnd commands = %q, want the user's end hook then recado's session end", got)
	}
	if groups := got.Hooks["PreToolUse"]; len(groups) != 1 || groups[0].Matcher != "Bash" || len(groups[0].Hooks) != 1 || groups[0].Hooks[0].Command != "~/.codex/hooks/guard.sh" || groups[0].Hooks[0].Timeout != 5 {
		t.Errorf("PreToolUse = %+v, want the user's guard untouched", got.Hooks["PreToolUse"])
	}
	var oldWithoutTimeout int
	for _, group := range got.Hooks["Stop"] {
		for _, hook := range group.Hooks {
			if hook.Command == "recado hook codex turn-end --hold" {
				oldWithoutTimeout = hook.Timeout
			}
		}
	}
	if oldWithoutTimeout != 0 {
		t.Errorf("the existing Stop hook gained timeout %d; the four old entries must stay unchanged", oldWithoutTimeout)
	}
	if removed, err := hooks.Remove(); err != nil || !removed {
		t.Fatalf("Remove after upgrade = %v, %v; want true, nil", removed, err)
	}
	left, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"~/.codex/hooks/end-log.sh", "~/.codex/hooks/guard.sh", `"matcher"`} {
		if !strings.Contains(string(left), want) {
			t.Errorf("after remove hooks.json lost %q:\n%s", want, left)
		}
	}
	if strings.Contains(string(left), "recado hook codex") {
		t.Errorf("after remove hooks.json still holds recado's entries:\n%s", left)
	}
}

const fiveCodexHooks = `{
  "hooks": {
    "SessionStart": [
      {"hooks": [{"type": "command", "command": "recado hook codex session-start --store"}]}
    ],
    "UserPromptSubmit": [
      {"hooks": [{"type": "command", "command": "recado hook codex turn-start"}]}
    ],
    "Stop": [
      {"hooks": [{"type": "command", "command": "recado hook codex turn-end --hold"}]}
    ],
    "Interrupt": [
      {"hooks": [{"type": "command", "command": "recado hook codex interrupt"}]}
    ],
    "SessionEnd": [
      {"hooks": [{"type": "command", "command": "recado hook codex session-end"}]}
    ],
    "PostToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "~/.codex/hooks/format.sh", "timeout": 5}]}
    ]
  }
}`

func TestCodexHookSettingsUpgradesAFiveEntryFileWithTheUsersPostToolUse(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "hooks.json")
	if err := os.WriteFile(path, []byte(fiveCodexHooks), 0o644); err != nil {
		t.Fatal(err)
	}
	hooks, err := (&Codex{Home: home}).HookSettings()
	if err != nil {
		t.Fatal(err)
	}
	if state, err := hooks.Inspect(); err != nil || state != skill.Outdated {
		t.Fatalf("Inspect before upgrade = %v, %v; want outdated", state, err)
	}
	if err := hooks.Install(); err != nil {
		t.Fatal(err)
	}
	if state, err := hooks.Inspect(); err != nil || state != skill.Current {
		t.Fatalf("Inspect after upgrade = %v, %v; want current", state, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("hooks.json after upgrade is not JSON: %v\n%s", err, data)
	}
	commands := func(event string) []string {
		var out []string
		for _, group := range got.Hooks[event] {
			for _, hook := range group.Hooks {
				out = append(out, hook.Command)
			}
		}
		return out
	}
	for event, want := range map[string]string{
		"SessionStart":     "recado hook codex session-start --store",
		"UserPromptSubmit": "recado hook codex turn-start",
		"Stop":             "recado hook codex turn-end --hold",
		"Interrupt":        "recado hook codex interrupt",
		"SessionEnd":       "recado hook codex session-end",
	} {
		if got := commands(event); len(got) != 1 || got[0] != want {
			t.Errorf("%s commands = %q, want the single command %q", event, got, want)
		}
		if !strings.Contains(string(data), `"`+want+`"`) {
			t.Errorf("upgraded hooks.json changed the command string for %s, want %q:\n%s", event, want, data)
		}
	}
	if got := commands("PermissionRequest"); len(got) != 1 || got[0] != "recado hook codex asking" {
		t.Errorf("PermissionRequest commands = %q, want recado's asking", got)
	}
	if groups := got.Hooks["PermissionRequest"]; len(groups) != 1 || groups[0].Matcher != "" || len(groups[0].Hooks) != 1 || groups[0].Hooks[0].Type != "command" {
		t.Errorf("PermissionRequest = %+v, want one matcherless command hook", groups)
	}
	if got := commands("PostToolUse"); len(got) != 2 || got[0] != "~/.codex/hooks/format.sh" || got[1] != "recado hook codex resumed" {
		t.Errorf("PostToolUse commands = %q, want the user's formatter then recado's resumed", got)
	}
	if groups := got.Hooks["PostToolUse"]; len(groups) != 2 || groups[0].Matcher != "Bash" || len(groups[0].Hooks) != 1 || groups[0].Hooks[0].Timeout != 5 {
		t.Errorf("PostToolUse = %+v, want the user's matcher group first with its timeout", groups)
	}
	if removed, err := hooks.Remove(); err != nil || !removed {
		t.Fatalf("Remove after upgrade = %v, %v; want true, nil", removed, err)
	}
	left, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(left), "~/.codex/hooks/format.sh") || strings.Contains(string(left), "recado hook codex") {
		t.Errorf("after remove hooks.json should keep only the user's PostToolUse:\n%s", left)
	}
}

const codexSessionInput = `{"session_id":"01a2231d-2d78-7922-9df2-27c155547f35","transcript_path":"/tmp/rollout.jsonl","cwd":"/tmp/my-project","hook_event_name":"SessionStart","model":"gpt-6-luna","permission_mode":"bypassPermissions","source":"startup"}`

func TestCodexHookPlanForEveryEvent(t *testing.T) {
	const thread = "01a2231d-2d78-7922-9df2-27c155547f35"
	cases := []struct {
		name          string
		req           HookRequest
		wantEvent     string
		wantKeep      bool
		wantTurnEnd   TurnEnd
		wantResponse  HookResponse
		wantSilent    bool
		wantConfigure bool
	}{
		{
			name:          "session start",
			req:           HookRequest{Event: "session-start", Store: true},
			wantEvent:     "session-start",
			wantKeep:      true,
			wantConfigure: true,
		},
		{
			name:          "session start without --store",
			req:           HookRequest{Event: "session-start"},
			wantEvent:     "session-start",
			wantConfigure: true,
		},
		{
			name:          "turn start",
			req:           HookRequest{Event: "turn-start"},
			wantEvent:     "turn-start",
			wantConfigure: true,
		},
		{
			name:          "stop holds the turn",
			req:           HookRequest{Event: "turn-end", Hold: true},
			wantEvent:     "turn-end",
			wantTurnEnd:   TurnEndHold,
			wantResponse:  HookResponse{StopDecision: "block"},
			wantConfigure: true,
		},
		{
			name:          "stop without --hold drains",
			req:           HookRequest{Event: "turn-end"},
			wantEvent:     "turn-end",
			wantConfigure: true,
		},
		{
			name:          "interrupt keeps the session busy",
			req:           HookRequest{Event: "interrupt"},
			wantEvent:     "turn-end",
			wantTurnEnd:   TurnEndBusy,
			wantConfigure: true,
		},
		{
			name:          "session end is silent",
			req:           HookRequest{Event: "session-end"},
			wantEvent:     "session-end",
			wantSilent:    true,
			wantConfigure: true,
		},
		{
			name:       "permission request reports asking",
			req:        HookRequest{Event: "asking"},
			wantEvent:  "asking",
			wantSilent: true,
		},
		{
			name:       "post tool use reports resumed",
			req:        HookRequest{Event: "resumed"},
			wantEvent:  "resumed",
			wantSilent: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.req.Input = strings.NewReader(codexSessionInput)
			c.req.Env = []string{"CODEX_HOME=" + t.TempDir()}
			plan, err := (&Codex{}).PrepareHook(c.req)
			if err != nil {
				t.Fatal(err)
			}
			if plan.Event != c.wantEvent {
				t.Errorf("Event = %q, want %q", plan.Event, c.wantEvent)
			}
			if plan.KeepStored != c.wantKeep {
				t.Errorf("KeepStored = %v, want %v", plan.KeepStored, c.wantKeep)
			}
			if plan.TurnEnd != c.wantTurnEnd {
				t.Errorf("TurnEnd = %v, want %v", plan.TurnEnd, c.wantTurnEnd)
			}
			if plan.Response != c.wantResponse {
				t.Errorf("Response = %+v, want %+v", plan.Response, c.wantResponse)
			}
			if plan.Silent != c.wantSilent {
				t.Errorf("Silent = %v, want %v", plan.Silent, c.wantSilent)
			}
			if plan.AgentID != "55547f35" {
				t.Errorf("AgentID = %q, want the session tail 55547f35", plan.AgentID)
			}
			if plan.ThreadID != thread {
				t.Errorf("ThreadID = %q, want the full session id %q", plan.ThreadID, thread)
			}
			if (plan.Configure != nil) != c.wantConfigure {
				t.Errorf("Configure set = %v, want %v", plan.Configure != nil, c.wantConfigure)
			}
			if plan.Configure == nil {
				return
			}
			agent := store.Agent{ID: "55547f35", Harness: "codex", PID: 1, CWD: "/Users/me/.codex", Name: ".codex"}
			if err := plan.Configure(&agent); err != nil {
				t.Fatal(err)
			}
			if agent.Endpoint != thread {
				t.Errorf("endpoint = %q, want the full session id %q: codex queue rejects the short id", agent.Endpoint, thread)
			}
			if agent.CWD != "/tmp/my-project" || agent.Name != "my-project" {
				t.Errorf("cwd=%q name=%q, want /tmp/my-project and my-project", agent.CWD, agent.Name)
			}
			if agent.PID != os.Getppid() {
				t.Errorf("pid = %d, want the hook's parent %d, which is Codex's shared app-server", agent.PID, os.Getppid())
			}
			if agent.State != store.AgentIdle || agent.StateTS == "" {
				t.Errorf("state = %q at %q, want the session recorded idle", agent.State, agent.StateTS)
			}
			if agent.Model != "gpt-6-luna" {
				t.Errorf("model = %q, want the model its hook input reported", agent.Model)
			}
		})
	}
}

func TestCodexPromptStateHookWithoutASessionIDIsIgnored(t *testing.T) {
	for _, event := range []string{"asking", "resumed"} {
		for _, input := range []string{"", "{}", `{"session_id":42}`, "{not json", `{"session_id":"!!!"}`} {
			plan, err := (&Codex{}).PrepareHook(HookRequest{Event: event, Input: strings.NewReader(input)})
			if err != nil {
				t.Fatalf("%s PrepareHook(%q): %v", event, input, err)
			}
			if !plan.Ignore || !plan.Silent || plan.AgentID != "" || plan.Configure != nil || plan.Event != event {
				t.Errorf("%s PrepareHook(%q) = %+v, want an ignored silent plan for %s with no agent id or configure", event, input, plan, event)
			}
		}
	}
}

func TestCodexHookInputWithoutASessionID(t *testing.T) {
	for _, input := range []string{"", `{"cwd":"/tmp"}`, `{"session_id":42}`} {
		plan, err := (&Codex{}).PrepareHook(HookRequest{Event: "turn-end", Hold: true, Input: strings.NewReader(input)})
		if err != nil {
			t.Fatal(err)
		}
		if plan.AgentID != "" {
			t.Errorf("PrepareHook(%q) AgentID = %q, want none: the input named no session", input, plan.AgentID)
		}
		agent := store.Agent{ID: "55547f35", Harness: "codex", Endpoint: "01a2231d-2d78-7922-9df2-27c155547f35", Model: "gpt-6-luna"}
		if err := plan.Configure(&agent); err != nil {
			t.Fatal(err)
		}
		if want := "01a2231d-2d78-7922-9df2-27c155547f35"; agent.Endpoint != want {
			t.Errorf("PrepareHook(%q) endpoint = %q, want the recorded %q kept", input, agent.Endpoint, want)
		}
		if agent.Model != "gpt-6-luna" {
			t.Errorf("PrepareHook(%q) model = %q, want the recorded model kept", input, agent.Model)
		}
	}
}

func fakeCodex(t *testing.T, stdout, stderr string, exit int) string {
	t.Helper()
	bin := t.TempDir()
	logFile := filepath.Join(bin, "call.log")
	outFile := filepath.Join(bin, "stdout")
	errFile := filepath.Join(bin, "stderr")
	for path, content := range map[string]string{outFile: stdout, errFile: stderr} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\nwhile IFS= read -r line || [ -n \"$line\" ]; do printf '%%s\\n' \"$line\"; done < %q\nwhile IFS= read -r line || [ -n \"$line\" ]; do printf '%%s\\n' \"$line\" >&2; done < %q\nexit %d\n", logFile, outFile, errFile, exit)
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return logFile
}

func TestCodexPushQueuesIntoTheThread(t *testing.T) {
	logFile := fakeCodex(t, "Queued message 1 for thread 01a2231d-2d78-7922-9df2-27c155547f35.\n", "", 0)
	agent := store.Agent{ID: "55547f35", Harness: "codex", Endpoint: "01a2231d-2d78-7922-9df2-27c155547f35"}
	if err := (&Codex{}).Push(agent, Outgoing{Text: "hello from recado"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	want := "queue\n--thread\n01a2231d-2d78-7922-9df2-27c155547f35\n--message\nhello from recado\n"
	if string(got) != want {
		t.Errorf("codex argv = %q, want %q", got, want)
	}
}

func TestCodexPushFailsInsteadOfDropping(t *testing.T) {
	if err := (&Codex{}).Push(store.Agent{ID: "worker", Harness: "codex"}, Outgoing{Text: "hi"}); err == nil || !strings.Contains(err.Error(), "no thread id") {
		t.Fatalf("Push without an endpoint = %v, want an error naming the thread id", err)
	}

	fakeCodex(t, "", "Error: No active session found matching '55547f35'.", 1)
	agent := store.Agent{ID: "55547f35", Harness: "codex", Endpoint: "01a2231d-2d78-7922-9df2-27c155547f35"}
	err := (&Codex{}).Push(agent, Outgoing{Text: "hi"})
	if err == nil || !strings.Contains(err.Error(), "No active session found") {
		t.Fatalf("Push with a failing codex = %v, want stderr surfaced", err)
	}

	t.Setenv("PATH", t.TempDir())
	if err := (&Codex{}).Push(agent, Outgoing{Text: "hi"}); err == nil || !strings.Contains(err.Error(), "PATH") {
		t.Fatalf("Push without codex on PATH = %v, want a missing-binary error", err)
	}
}

func TestCodexCheck(t *testing.T) {
	t.Run("codex not on PATH", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		if err := (&Codex{Home: t.TempDir()}).Check(); err == nil || !strings.Contains(err.Error(), "PATH") {
			t.Fatalf("Check = %v, want a missing-binary error", err)
		}
	})

	t.Run("broken wrapper surfaces the version failure", func(t *testing.T) {
		fakeCodex(t, "", "spawn /opt/homebrew/lib/vendor/codex ENOENT", 1)
		err := (&Codex{Home: t.TempDir()}).Check()
		if err == nil || !strings.Contains(err.Error(), "codex --version") || !strings.Contains(err.Error(), "ENOENT") {
			t.Fatalf("Check = %v, want the concrete --version failure", err)
		}
	})

	t.Run("version it cannot read", func(t *testing.T) {
		fakeCodex(t, "codex 0.160.1\n", "", 0)
		if err := (&Codex{Home: t.TempDir()}).Check(); err == nil || !strings.Contains(err.Error(), "codex-cli") {
			t.Fatalf("Check = %v, want the shape it expected", err)
		}
	})

	t.Run("older than queue and the interrupt hook", func(t *testing.T) {
		fakeCodex(t, "codex-cli 0.148.0\n", "", 0)
		if err := (&Codex{Home: t.TempDir()}).Check(); err == nil || !strings.Contains(err.Error(), "older than 0.150.0") {
			t.Fatalf("Check = %v, want a too-old error", err)
		}
	})

	t.Run("hooks missing, then current", func(t *testing.T) {
		fakeCodex(t, "codex-cli 0.160.1\n", "", 0)
		codex := &Codex{Home: t.TempDir()}
		if err := codex.Check(); err == nil || !strings.Contains(err.Error(), "recado skill setup") || !strings.Contains(err.Error(), "/hooks") {
			t.Fatalf("Check with no hooks = %v, want an install and trust hint", err)
		}
		hooks, err := codex.HookSettings()
		if err != nil {
			t.Fatal(err)
		}
		if err := hooks.Install(); err != nil {
			t.Fatal(err)
		}
		err = codex.Check()
		if err == nil || !strings.Contains(err.Error(), "trust") || !strings.Contains(err.Error(), "/hooks") {
			t.Fatalf("Check with current hooks = %v, want the trust reminder: Codex runs no hook it has not reviewed", err)
		}
		if strings.Contains(err.Error(), "recado skill setup") {
			t.Errorf("Check with current hooks = %v, want no install hint: the hooks are installed", err)
		}
	})

	t.Run("newer than the release pushes are proven on", func(t *testing.T) {
		fakeCodex(t, "codex-cli 0.166.0\n", "", 0)
		codex := &Codex{Home: t.TempDir()}
		hooks, err := codex.HookSettings()
		if err != nil {
			t.Fatal(err)
		}
		if err := hooks.Install(); err != nil {
			t.Fatal(err)
		}
		if err := codex.Check(); err == nil || !strings.Contains(err.Error(), "0.160.1") {
			t.Fatalf("Check = %v, want the proven version named", err)
		}
	})
}

func TestCodexVersionParsing(t *testing.T) {
	for _, c := range []struct{ out, want string }{
		{"codex-cli 0.160.1\n", "0.160.1"},
		{"codex-cli 0.148.0", "0.148.0"},
		{"codex-cli 0.166.0-rc.1\n", "0.166.0-rc.1"},
		{"codex-cli\n", ""},
		{"0.160.1\n", ""},
		{"", ""},
	} {
		if got := codexVersion(c.out); got != c.want {
			t.Errorf("codexVersion(%q) = %q, want %q", c.out, got, c.want)
		}
	}
}
