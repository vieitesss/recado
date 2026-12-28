package deliver

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

const (
	goldenStopMessageID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	goldenBlockStop     = "{\"decision\":\"block\",\"reason\":\"[recado] from asker · message (id 5fav)\\nplease look\"}\n"
	goldenContinueStop  = "{\"decision\":\"continue\",\"reason\":\"[recado] from asker · message (id 5fav)\\nplease look\"}\n"
	goldenAgyEmpty      = "{}\n"
)

func goldenStopEnvelope(t *testing.T, to string) envelope.Envelope {
	t.Helper()
	ts, err := time.Parse(time.RFC3339Nano, "2026-01-02T03:04:05.000Z")
	if err != nil {
		t.Fatal(err)
	}
	return envelope.Envelope{
		V:    1,
		ID:   goldenStopMessageID,
		TS:   ts,
		From: addr.Local("asker"),
		To:   addr.Local(to),
		Kind: envelope.KindMessage,
		Body: "please look",
	}
}

func adapterStopOutput(t *testing.T, h harness.Harness, req harness.HookRequest, agentID string, stored bool, jsonOut bool) string {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := h.(harness.Hooks).PrepareHook(req)
	if err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: agentID, Harness: h.Name(), PID: os.Getpid()}
	if plan.Process > 0 {
		agent.PID = plan.Process
	}
	if err := st.Register(agent); err != nil {
		t.Fatal(err)
	}
	if err := st.SetState(agentID, store.AgentBusy); err != nil {
		t.Fatal(err)
	}
	if stored {
		if _, err := st.Append(agentID, goldenStopEnvelope(t, agentID), false); err != nil {
			t.Fatal(err)
		}
	}
	ts, err := time.Parse(time.RFC3339Nano, "2026-01-02T03:04:05.000Z")
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{Store: st, Harnesses: harness.Set{h}, Now: func() time.Time { return ts }}
	var out bytes.Buffer
	if err := svc.Hook(agent, plan, &out, jsonOut, writeStored); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestAdapterStopOutputGolden(t *testing.T) {
	for _, tc := range []struct {
		name      string
		h         harness.Harness
		input     string
		agentID   string
		want      string
		wantEmpty string
	}{
		{
			name:      "claude",
			h:         &harness.Claude{Home: t.TempDir()},
			input:     `{"session_id":"abcd1234"}`,
			agentID:   "abcd1234",
			want:      goldenBlockStop,
			wantEmpty: "",
		},
		{
			name:      "codex",
			h:         &harness.Codex{Home: t.TempDir()},
			input:     `{"session_id":"01a2231d-2d78-7922-9df2-27c15554abcd"}`,
			agentID:   "5554abcd",
			want:      goldenBlockStop,
			wantEmpty: "",
		},
		{
			name:      "agy",
			h:         &harness.Agy{Home: t.TempDir()},
			input:     `{"conversationId":"abcd1234-309e-4f0b-bf0c-6a0aa1262060"}`,
			agentID:   "abcd1234",
			want:      goldenContinueStop,
			wantEmpty: goldenAgyEmpty,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := func() harness.HookRequest {
				return harness.HookRequest{Event: "turn-end", Hold: true, Input: strings.NewReader(tc.input)}
			}
			if got := adapterStopOutput(t, tc.h, req(), tc.agentID, true, false); got != tc.want {
				t.Errorf("Stop with stored = %q, want %q", got, tc.want)
			}
			if got := adapterStopOutput(t, tc.h, req(), tc.agentID, false, false); got != tc.wantEmpty {
				t.Errorf("empty Stop = %q, want %q", got, tc.wantEmpty)
			}
		})
	}
}

func TestAdapterStopNotesALateMessage(t *testing.T) {
	h := harness.Harness(&harness.Claude{Home: t.TempDir()})
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	req := harness.HookRequest{Event: "turn-end", Hold: true, Input: strings.NewReader(`{"session_id":"abcd1234"}`)}
	plan, err := h.(harness.Hooks).PrepareHook(req)
	if err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "abcd1234", Harness: h.Name(), PID: os.Getpid()}
	if plan.Process > 0 {
		agent.PID = plan.Process
	}
	if err := st.Register(agent); err != nil {
		t.Fatal(err)
	}
	if err := st.SetState(agent.ID, store.AgentBusy); err != nil {
		t.Fatal(err)
	}
	sent := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	env := goldenStopEnvelope(t, agent.ID)
	env.TS = sent
	if _, err := st.Append(agent.ID, env, false); err != nil {
		t.Fatal(err)
	}
	svc := &Service{Store: st, Harnesses: harness.Set{h}, Now: func() time.Time { return sent.Add(3 * 24 * time.Hour) }}
	var out bytes.Buffer
	if err := svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	want := `{"decision":"block","reason":"[recado] from asker · message · sent 3 days ago (id 5fav)\nplease look"}` + "\n"
	if got := out.String(); got != want {
		t.Errorf("Stop = %q, want %q", got, want)
	}
}

func TestAgyHookEmptyResponseGolden(t *testing.T) {
	h := &harness.Agy{Home: t.TempDir()}
	const input = `{"conversationId":"abcd1234-309e-4f0b-bf0c-6a0aa1262060"}`
	for _, event := range []string{"session-start", "turn-start", "turn-end"} {
		t.Run(event, func(t *testing.T) {
			req := harness.HookRequest{Event: event, Input: strings.NewReader(input), Store: event == "session-start"}
			if got := adapterStopOutput(t, h, req, "abcd1234", false, true); got != goldenAgyEmpty {
				t.Errorf("%s output = %q, want %q", event, got, goldenAgyEmpty)
			}
		})
	}
	t.Run("user canceled", func(t *testing.T) {
		req := harness.HookRequest{Event: "turn-end", Hold: true, Input: strings.NewReader(`{"conversationId":"abcd1234-309e-4f0b-bf0c-6a0aa1262060","terminationReason":"USER_CANCELED"}`)}
		if got := adapterStopOutput(t, h, req, "abcd1234", true, false); got != goldenAgyEmpty {
			t.Errorf("USER_CANCELED Stop = %q, want %q", got, goldenAgyEmpty)
		}
	})
}
