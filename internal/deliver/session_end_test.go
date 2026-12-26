package deliver

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

func codexSessionHarness(t *testing.T) (*Service, *store.Store, *harness.Codex) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	codex := &harness.Codex{Home: t.TempDir()}
	return &Service{Store: st, Harnesses: harness.Set{codex}}, st, codex
}

func TestHookCodexSessionEndReturnsQueuedToStoredWithoutOutput(t *testing.T) {
	svc, st, codex := codexSessionHarness(t)
	const (
		thread = "01a22336-0000-7000-8000-969a76713fa4"
		id     = "76713fa4"
	)
	if err := st.Register(store.Agent{
		ID:       id,
		Harness:  "codex",
		Endpoint: thread,
		PID:      os.Getppid(),
		State:    store.AgentIdle,
	}); err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("asker"), addr.Local(id), envelope.KindMessage, "waiting", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(id, env, true); err != nil {
		t.Fatal(err)
	}
	plan, err := codex.PrepareHook(harness.HookRequest{
		Event: "session-end",
		Input: strings.NewReader(`{"session_id":"` + thread + `","reason":"other"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	agent := store.Agent{ID: id, Harness: "codex", Endpoint: thread, PID: os.Getppid()}
	if err := svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatalf("session-end Hook = %v, want nil", err)
	}
	if out.Len() != 0 {
		t.Errorf("session-end output = %q, want nothing", out.String())
	}
	got, err := st.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Retired || got.Live() {
		t.Errorf("entry after session-end = %+v, want retired and not live", got)
	}
	msg, err := st.Resolve(id, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msg.State != store.StateStored {
		t.Errorf("message state after session-end = %q, want stored", msg.State)
	}
}

func TestHookTurnRevivesRetiredCodexThreadOnly(t *testing.T) {
	const (
		thread = "01a22336-0000-7000-8000-969a76713fa4"
		id     = "76713fa4"
	)
	t.Run("codex", func(t *testing.T) {
		svc, st, codex := codexSessionHarness(t)
		if err := st.Register(store.Agent{
			ID:       id,
			Harness:  "codex",
			Endpoint: thread,
			PID:      os.Getppid(),
			State:    store.AgentIdle,
			Retired:  true,
		}); err != nil {
			t.Fatal(err)
		}
		plan, err := codex.PrepareHook(harness.HookRequest{
			Event: "turn-start",
			Input: strings.NewReader(`{"session_id":"` + thread + `"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		agent := store.Agent{ID: id, Harness: "codex", Endpoint: thread, PID: os.Getppid()}
		if err := svc.Hook(agent, plan, io.Discard, false, writeStored); err != nil {
			t.Fatal(err)
		}
		got, err := st.Lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Retired || !got.Live() {
			t.Errorf("codex entry after its turn hook = %+v, want the same thread live again", got)
		}
	})
	t.Run("claude stays retired", func(t *testing.T) {
		st, err := store.Open(filepath.Join(t.TempDir(), "state"))
		if err != nil {
			t.Fatal(err)
		}
		claude := &harness.Claude{Home: t.TempDir()}
		svc := &Service{Store: st, Harnesses: harness.Set{claude}}
		const claudeID = "aaaa1111"
		if err := st.Register(store.Agent{
			ID:      claudeID,
			Harness: "claude",
			PID:     os.Getpid(),
			State:   store.AgentIdle,
			Retired: true,
		}); err != nil {
			t.Fatal(err)
		}
		plan, err := claude.PrepareHook(harness.HookRequest{
			Event: "turn-start",
			Input: strings.NewReader(`{"session_id":"aaaa1111-0000-7000-8000-000000000000"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		agent := store.Agent{ID: claudeID, Harness: "claude", PID: os.Getpid()}
		if err := svc.Hook(agent, plan, io.Discard, false, writeStored); err != nil {
			t.Fatal(err)
		}
		got, err := st.Lookup(claudeID)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Retired {
			t.Errorf("claude entry after its turn hook = %+v, want it still retired: a single-session process does not unretire it", got)
		}
	})
}
