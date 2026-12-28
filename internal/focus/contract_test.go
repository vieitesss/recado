package focus

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/testenv"
)

// The rex calls of focus, against the installed rex. No Rex app is connected to
// the private server, so showing the session in one is left out.
func TestContractJump(t *testing.T) {
	testenv.RexServer(t)
	ctx := context.Background()
	session, window, block := testenv.RexWindow(t, "contract", "exec sleep 300")
	target := Target{ID: "worker", Name: "build", Block: block}
	rex := pathRunner(ctx)

	clients, err := listClients(rex)
	isCLI := func(c client) bool { return c.ClientID != "" && c.Info.Kind == "cli" && c.Info.Name != "" }
	if err != nil || !slices.ContainsFunc(clients, isCLI) {
		t.Errorf("rex client ls --json: want clients[] with client_id, info.kind and info.name, the calling CLI among them, got %+v, %v", clients, err)
	}
	if _, err := Jump(ctx, target, "", nil); err == nil || err.Error() != "no Rex app is connected" {
		t.Errorf("rex block inspect --json -s %s: want session_id, then no app in rex client ls, got %v", block, err)
	}

	missing := Target{ID: "worker", Name: "build", Block: "block:00000000-0000-0000-0000-000000000000"}
	if _, err := Jump(ctx, missing, "", nil); err == nil || err.Error() != "agent build's Rex block no longer exists" {
		t.Errorf(`rex block inspect on a block that isn't there: want a failing exit saying "block ... not found", got %v`, err)
	}

	// withApp answers for a connected app and leaves the other calls to rex.
	// beforeFocus runs just before rex block focus.
	var selected []string
	withApp := func(beforeFocus func()) Runner {
		return func(args ...string) ([]byte, []byte, error) {
			switch {
			case slices.Contains(args, "client"):
				return []byte(`{"clients":[{"client_id":"app-1","info":{"kind":"app"}}]}`), nil, nil
			case slices.Contains(args, "session.select"):
				selected = args
				return nil, nil, nil
			case slices.Contains(args, "focus"):
				beforeFocus()
			}
			return rex(args...)
		}
	}
	got, err := Jump(ctx, target, "", withApp(func() {}))
	if err != nil || got.Session != session {
		t.Errorf("rex block inspect, then rex block focus -s %s: want session_id %s and exit 0, got %+v, %v", block, session, got, err)
	}
	if !slices.Contains(selected, "window_id="+window) {
		t.Errorf("rex block inspect --json -s %s: want block.window_id %s, selected %q", block, window, selected)
	}

	closeWindow := func() {
		if _, stderr, err := rex("--autostart=false", "window", "close", window); err != nil {
			t.Fatalf("rex window close %s: %v: %s", window, err, stderr)
		}
	}
	_, err = Jump(ctx, target, "", withApp(closeWindow))
	if err == nil || !strings.HasPrefix(err.Error(), "agent build's Rex block no longer exists;") {
		t.Errorf(`rex block focus on a block that isn't there: want a failing exit saying "block ... not found", got %v`, err)
	}
}
