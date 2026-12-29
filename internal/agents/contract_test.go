package agents

import (
	"context"
	"testing"

	"github.com/vieitesss/recado/internal/testenv"
)

// The rex calls of the agent listing and registration, against the installed rex.
func TestContractRexSessions(t *testing.T) {
	testenv.RexServer(t)
	ctx := context.Background()
	session, _, block := testenv.RexWindow(t, "contract", "exec sleep 300")
	want := rexSession{ID: session, Label: "contract"}
	var rex Rex // the rex on PATH

	if labels := rex.labels(ctx); labels[session] != want.Label {
		t.Errorf("rex ls --json: want sessions[] with session_id %s and label %q, got %v", session, want.Label, labels)
	}
	if got, ok := rex.blockSession(ctx, block); !ok || got != want {
		t.Errorf("rex session inspect %s --json: want the block's session_id and label %+v, got %+v, %v", block, want, got, ok)
	}
	const missing = "block:00000000-0000-0000-0000-000000000000"
	if got, ok := rex.blockSession(ctx, missing); ok {
		t.Errorf("rex session inspect %s --json: want a failing exit for a block that isn't there, got %+v", missing, got)
	}
}
