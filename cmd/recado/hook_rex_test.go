package main

import (
	"path/filepath"
	"syscall"
	"testing"

	"github.com/vieitesss/recado/internal/store"
)

func TestTurnHooksRunRexOnlyToRegisterTheirAgent(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("REX_BLOCK", "block-1")
	calls := 0
	a.rex = func(...string) ([]byte, error) {
		calls++
		// rex can take seconds: a delivery to this agent must not wait for it.
		lock := filepath.Join(a.Root, "mail", "*", "delivery.lock")
		paths, err := filepath.Glob(lock)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			f, err := store.LockFile(path, 0, syscall.LOCK_EX|syscall.LOCK_NB)
			if err != nil {
				t.Errorf("rex ran with a delivery lock held: %v", err)
				continue
			}
			store.Unlock(f)
		}
		return []byte(`{"session_id":"session:abc"}`), nil
	}

	for _, tc := range []struct {
		agent, event string
		calls        int
	}{
		{"worker", "session-start", 1},
		{"worker", "turn-start", 0},
		{"worker", "turn-end", 0},
		{"late-start", "turn-start", 1},
		{"late-start", "turn-end", 0},
		{"late-end", "turn-end", 1},
	} {
		t.Setenv("RECADO_ADDR", tc.agent)
		calls = 0
		mustExec(t, a, "", "hook", "fake", tc.event)
		if calls != tc.calls {
			t.Errorf("%s %s ran rex %d times, want %d", tc.agent, tc.event, calls, tc.calls)
		}
	}

	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"worker", "late-start", "late-end"} {
		agent, err := st.Lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		if agent.RexSession != "session:abc" || agent.RexBlock != "block-1" {
			t.Errorf("%s records rex_session %q, rex_block %q; want session:abc, block-1", id, agent.RexSession, agent.RexBlock)
		}
	}
}
