package deliver

import (
	"bytes"
	"errors"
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
		// Pin the hook's process so a real claude running the tests cannot replace the entry.
		plan.Process = os.Getpid()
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

func codexSessionHookPlan(t *testing.T, codex *harness.Codex, event, thread string) harness.HookPlan {
	t.Helper()
	plan, err := codex.PrepareHook(harness.HookRequest{
		Event: event,
		Input: strings.NewReader(`{"session_id":"` + thread + `","reason":"other"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestHookCodexSessionEndReturnsMessagesFirstWhenRetiringEntryFails(t *testing.T) {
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
	agents := filepath.Join(st.Root(), "agents")
	entryErr := errors.New("entry write failed")
	st.Fsync = func(f *os.File) error {
		if filepath.Dir(f.Name()) == agents {
			return entryErr
		}
		return f.Sync()
	}
	plan := codexSessionHookPlan(t, codex, "session-end", thread)
	agent := store.Agent{ID: id, Harness: "codex", Endpoint: thread, PID: os.Getppid()}
	var out bytes.Buffer
	if err := svc.Hook(agent, plan, &out, false, writeStored); !errors.Is(err, entryErr) {
		t.Fatalf("session-end with an unwritable entry = %v, want %v", err, entryErr)
	}
	if out.Len() != 0 {
		t.Errorf("session-end output = %q, want nothing", out.String())
	}
	msg, err := st.Resolve(id, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msg.State != store.StateStored {
		t.Errorf("message state after a failed retirement = %q, want stored", msg.State)
	}
	got, err := st.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Retired {
		t.Errorf("entry after a failed retirement = %+v, want still live", got)
	}
}

func TestHookCodexTurnAfterArchiveLeavesOneLiveEntry(t *testing.T) {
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
	agent := store.Agent{ID: id, Harness: "codex", Endpoint: thread, PID: os.Getppid()}
	if err := svc.Hook(agent, codexSessionHookPlan(t, codex, "session-end", thread), io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if err := st.ArchiveGone(""); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(st.Root(), "agents", id+".json")
	archived := filepath.Join(st.Root(), "agents", "gone", id+".json")
	if _, err := os.Stat(archived); err != nil {
		t.Fatalf("entry before turn-start: %v", err)
	}
	if _, err := os.Stat(active); !os.IsNotExist(err) {
		t.Fatalf("active entry after archiving = %v, want none", err)
	}
	if err := svc.Hook(agent, codexSessionHookPlan(t, codex, "turn-start", thread), io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(active); err != nil {
		t.Errorf("active entry after turn-start: %v", err)
	}
	if _, err := os.Stat(archived); !os.IsNotExist(err) {
		t.Errorf("archived entry after turn-start = %v, want none", err)
	}
	got, err := st.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Retired || !got.Live() {
		t.Errorf("entry after turn-start = %+v, want live", got)
	}
}

func TestHookCodexLateSessionEndOnArchivedEntryLeavesOneGoneEntry(t *testing.T) {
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
	agent := store.Agent{ID: id, Harness: "codex", Endpoint: thread, PID: os.Getppid()}
	if err := svc.Hook(agent, codexSessionHookPlan(t, codex, "session-end", thread), io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if err := st.ArchiveGone(""); err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("asker"), addr.Local(id), envelope.KindMessage, "late", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(id, env, true); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := svc.Hook(agent, codexSessionHookPlan(t, codex, "session-end", thread), &out, false, writeStored); err != nil {
		t.Fatalf("late session-end on archived entry = %v, want nil", err)
	}
	if out.Len() != 0 {
		t.Errorf("late session-end output = %q, want nothing", out.String())
	}
	active := filepath.Join(st.Root(), "agents", id+".json")
	archived := filepath.Join(st.Root(), "agents", "gone", id+".json")
	if _, err := os.Stat(active); !os.IsNotExist(err) {
		t.Errorf("active entry after late session-end = %v, want none", err)
	}
	if _, err := os.Stat(archived); err != nil {
		t.Errorf("archived entry after late session-end: %v", err)
	}
	got, err := st.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Retired || got.Live() {
		t.Errorf("entry after late session-end = %+v, want gone", got)
	}
	msg, err := st.Resolve(id, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msg.State != store.StateStored {
		t.Errorf("queued message after late session-end = %q, want stored", msg.State)
	}
}

func codexPushLog(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "codex.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$CODEX_LOG\"\n"
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CODEX_LOG", log)
	return log
}

func TestHookCodexTurnRevivesRetiredEntryForAnotherThread(t *testing.T) {
	svc, st, codex := codexSessionHarness(t)
	const (
		oldThread = "01a22336-0000-7000-8000-969a76713fa4"
		newThread = "01a22336-1111-7111-8111-969a1234abcd"
		id        = "76713fa4"
	)
	if err := st.Register(store.Agent{
		ID:       id,
		Harness:  "codex",
		Endpoint: oldThread,
		PID:      os.Getppid(),
		State:    store.AgentIdle,
		Retired:  true,
	}); err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: id, Harness: "codex", Endpoint: newThread, PID: os.Getppid()}
	start, err := codex.PrepareHook(harness.HookRequest{
		Event: "turn-start",
		Input: strings.NewReader(`{"session_id":"` + newThread + `"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Hook(agent, start, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	got, err := st.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Retired || !got.Live() {
		t.Fatalf("entry after the new thread's turn-start = %+v, want live again", got)
	}
	if got.Endpoint != newThread {
		t.Errorf("endpoint after the new thread's turn-start = %q, want %q", got.Endpoint, newThread)
	}

	env, err := envelope.New(addr.Local("asker"), addr.Local(id), envelope.KindMessage, "waiting", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(id, env, true); err != nil {
		t.Fatal(err)
	}
	lateEnd, err := codex.PrepareHook(harness.HookRequest{
		Event: "session-end",
		Input: strings.NewReader(`{"session_id":"` + oldThread + `","reason":"other"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Hook(agent, lateEnd, io.Discard, false, writeStored); err != nil {
		t.Fatalf("old thread's late session-end = %v, want nil", err)
	}
	got, err = st.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Retired || !got.Live() {
		t.Errorf("entry after the old thread's late session-end = %+v, want the new thread still live", got)
	}
	if got.Endpoint != newThread {
		t.Errorf("endpoint after the old thread's late session-end = %q, want %q", got.Endpoint, newThread)
	}
	msg, err := st.Resolve(id, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msg.State != store.StateQueued {
		t.Errorf("message after the old thread's late session-end = %q, want queued", msg.State)
	}

	log := codexPushLog(t)
	end, err := codex.PrepareHook(harness.HookRequest{
		Event: "turn-end",
		Input: strings.NewReader(`{"session_id":"` + newThread + `"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Hook(agent, end, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	pushed, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	args := string(pushed)
	if !strings.Contains(args, "--thread\n"+newThread+"\n") {
		t.Errorf("codex push args = %q, want the new thread %q", args, newThread)
	}
	if strings.Contains(args, oldThread) {
		t.Errorf("codex push args = %q, want nothing queued into the old thread %q", args, oldThread)
	}
}

func TestHookCodexTurnOnLiveEntryKeepsItsEndpoint(t *testing.T) {
	svc, st, codex := codexSessionHarness(t)
	const (
		thread = "01a22336-0000-7000-8000-969a76713fa4"
		other  = "01a22336-1111-7111-8111-969a1234abcd"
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
	plan, err := codex.PrepareHook(harness.HookRequest{
		Event: "turn-start",
		Input: strings.NewReader(`{"session_id":"` + other + `"}`),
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
	if got.Retired || got.Endpoint != thread {
		t.Errorf("entry after a turn hook naming another thread = %+v, want it live with endpoint %q", got, thread)
	}
}

func TestHookCodexSessionEndLeavesEntryOfAnotherPIDNamespace(t *testing.T) {
	svc, st, codex := codexSessionHarness(t)
	const (
		thread           = "01a22336-0000-7000-8000-969a76713fa4"
		id               = "76713fa4"
		foreignNamespace = "pid:[foreign-namespace]"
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
	foreign, err := st.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	foreign.PIDNamespace = foreignNamespace
	if err := st.Rewrite(foreign); err != nil {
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
	agent := store.Agent{ID: id, Harness: "codex", Endpoint: thread, PID: os.Getppid()}
	if err := svc.Hook(agent, plan, io.Discard, false, writeStored); err != nil {
		t.Fatalf("session-end over a foreign namespace = %v, want nil", err)
	}
	got, err := st.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Retired || got.State != store.AgentIdle || got.PIDNamespace != foreignNamespace {
		t.Errorf("entry after session-end = %+v, want the foreign namespace entry still live and idle", got)
	}
	msg, err := st.Resolve(id, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msg.State != store.StateQueued {
		t.Errorf("queued message after session-end = %q, want queued", msg.State)
	}
}
