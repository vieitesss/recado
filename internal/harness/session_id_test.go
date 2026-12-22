package harness

import (
	"encoding/json"
	"strings"
	"testing"
)

// Agent ids name mailboxes on disk, so every harness must keep turning a
// session id into the same one. An empty id means the adapter reports none.
func TestShortSessionIDOfEveryHarness(t *testing.T) {
	for _, tc := range []struct {
		name               string
		raw                string
		claude, agy, codex string
	}{
		{"dashes", "01a2231d-2d78-7922-9df2-27c155547f35", "01a2231d", "01a2231d", "55547f35"},
		{"dashes below the cut", "ab-cd-12", "abcd12", "abcd12", "abcd12"},
		{"upper case", "01A2231D-2D78-7922-9DF2-27C155547F35", "", "", "55547f35"},
		// Claude Code alone does not trim its session id.
		{"surrounding spaces", "  01a2231d-2d78-7922-9df2-27c155547f35  ", "", "01a2231d", "55547f35"},
		{"surrounding spaces and short", " abc ", "", "abc", "abc"},
		{"trailing space", "01a2231d-2d78 ", "01a2231d", "01a2231d", "231d2d78"},
		{"exactly eight", "abcd1234", "abcd1234", "abcd1234", "abcd1234"},
		{"fewer than eight", "abc", "abc", "abc", "abc"},
		{"empty", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]string{"session_id": tc.raw, "conversationId": tc.raw})
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range []struct {
				name  string
				hooks Hooks
				want  string
			}{
				{"claude", &Claude{}, tc.claude},
				{"agy", &Agy{}, tc.agy},
				{"codex", &Codex{}, tc.codex},
			} {
				plan, err := h.hooks.PrepareHook(HookRequest{Event: "turn-start", Input: strings.NewReader(string(payload))})
				if err != nil || plan.AgentID != h.want {
					t.Errorf("%s hook id of %q = %q, %v; want %q", h.name, tc.raw, plan.AgentID, err, h.want)
				}
			}
			for _, h := range []struct {
				name   string
				signal SessionSignal
				env    string
				want   string
			}{
				{"agy", &Agy{}, "ANTIGRAVITY_CONVERSATION_ID", tc.agy},
				{"codex", &Codex{}, "CODEX_THREAD_ID", tc.codex},
			} {
				id, ok := h.signal.SessionID([]string{h.env + "=" + tc.raw})
				if id != h.want || ok != (h.want != "") {
					t.Errorf("%s SessionID of %q = %q, %v; want %q", h.name, tc.raw, id, ok, h.want)
				}
			}
		})
	}
}
