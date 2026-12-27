package store_test

import (
	"fmt"
	"io"
	"maps"
	"os"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

// The first session start moves the gone agents out of the way. After it, the
// entries read by a session start, a listing and a send by name do not grow with
// the number of gone agents.
func TestGoneAgentsCostNoEntryReads(t *testing.T) {
	reads := func(gone int) map[string]int {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		register := func(id, name string, pid int) {
			t.Helper()
			err := st.Register(store.Agent{ID: id, Name: name, Harness: "fake", PID: pid, Started: time.Now().UTC()})
			if err != nil {
				t.Fatal(err)
			}
		}
		for i := range gone {
			register(fmt.Sprintf("gone-%04d", i), "target", deadPID)
		}
		register("target-1", "target", os.Getppid())
		svc := &deliver.Service{Store: st, Harnesses: harness.Set{&harness.Fake{Dir: t.TempDir(), Single: true}}}
		sessionStart := func() {
			t.Helper()
			err := svc.Hook(
				store.Agent{ID: "sender-1", Name: "sender", Harness: "fake", PID: os.Getpid(), Started: time.Now().UTC()},
				harness.HookPlan{Event: "session-start"}, io.Discard, false,
				func(io.Writer, []store.Message, []store.Message, bool) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
		}
		sessionStart()

		n := 0
		store.OnEntryRead(st, func() { n++ })
		count := func(do func()) int {
			n = 0
			do()
			return n
		}
		return map[string]int{
			"session start": count(sessionStart),
			"agents": count(func() {
				if _, _, err := st.List(nil); err != nil {
					t.Fatal(err)
				}
			}),
			"send by name": count(func() {
				to, err := st.ResolveRecipient("target")
				if err != nil {
					t.Fatal(err)
				}
				env, err := envelope.New(addr.Local("sender-1"), addr.Local(to.ID), "info", "hi", nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := svc.Send(env, nil); err != nil {
					t.Fatal(err)
				}
			}),
		}
	}
	if few, many := reads(1), reads(30); !maps.Equal(few, many) {
		t.Errorf("entry reads with 1 gone agent %v, with 30 %v", few, many)
	}
}
