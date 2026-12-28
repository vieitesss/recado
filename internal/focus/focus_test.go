package focus_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/focus"
)

func TestJumpFocusesBlockAndShowsSessionInTheApp(t *testing.T) {
	var calls [][]string
	run := func(args ...string) ([]byte, []byte, error) {
		calls = append(calls, append([]string(nil), args...))
		switch {
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}):
			return []byte(`{"session_id":"session:abc","block":{"window_id":"win-1"}}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
			return []byte(`{"clients":[{"client_id":"app-1","info":{"kind":"app","name":"studio"},"connection_state":"connected","session_ids":["session:abc"]}]}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "-C", "app-1", "do", "session.select", "session_id=session:abc", "window_id=win-1"}):
			return nil, nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "focus", "-s", "block-1", "--", "block-1"}):
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("unexpected rex call %q", args)
	}

	res, err := focus.Jump(context.Background(), focus.Target{ID: "worker", Name: "build", Block: "block-1"}, "", run)
	if err != nil {
		t.Fatalf("Jump: %v", err)
	}
	want := focus.Result{Agent: "worker", Name: "build", Block: "block-1", Session: "session:abc", Client: "app-1"}
	if res != want {
		t.Errorf("Result = %+v, want %+v", res, want)
	}
	wantCalls := [][]string{
		{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"},
		{"--autostart=false", "client", "ls", "--json"},
		{"--autostart=false", "-C", "app-1", "do", "session.select", "session_id=session:abc", "window_id=win-1"},
		{"--autostart=false", "block", "focus", "-s", "block-1", "--", "block-1"},
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Errorf("rex calls:\n got %q\nwant %q", calls, wantCalls)
	}
}

func TestCleanRemovesFormatCharacters(t *testing.T) {
	if got, want := focus.Clean("build\u202e-worker\u2066x"), "build-workerx"; got != want {
		t.Errorf("Clean = %q, want %q", got, want)
	}
}

func TestJumpIgnoresClientsThatAreNotApps(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client string
	}{
		{"other kind", `{"client_id":"other-1","info":{"kind":"viewer","name":"other"}}`},
		{"no kind", `{"client_id":"plain-1","info":{"name":"plain"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			run := func(args ...string) ([]byte, []byte, error) {
				calls = append(calls, append([]string(nil), args...))
				switch {
				case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}):
					return []byte(`{"session_id":"session:abc","block":{}}`), nil, nil
				case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
					return []byte(`{"clients":[` + tc.client + `]}`), nil, nil
				}
				return nil, nil, fmt.Errorf("unexpected rex call %q", args)
			}
			_, err := focus.Jump(context.Background(), focus.Target{ID: "worker", Name: "build", Block: "block-1"}, "", run)
			if err == nil {
				t.Fatal("Jump with no Rex app succeeded, want failure")
			}
			if !strings.Contains(err.Error(), "no Rex app is connected") {
				t.Errorf("err = %v, want no Rex app is connected", err)
			}
			if len(calls) != 2 {
				t.Errorf("rex calls = %q, want only inspect and client ls", calls)
			}
		})
	}
}

func TestJumpNonBlockNotFoundIsNotAMissingBlock(t *testing.T) {
	var calls [][]string
	run := func(args ...string) ([]byte, []byte, error) {
		calls = append(calls, append([]string(nil), args...))
		if reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}) {
			return nil, []byte("Error: session target session-1 not found\n"), fmt.Errorf("exit status 1")
		}
		return nil, nil, fmt.Errorf("unexpected rex call %q", args)
	}
	_, err := focus.Jump(context.Background(), focus.Target{ID: "worker", Name: "build", Block: "block-1"}, "", run)
	if err == nil {
		t.Fatal("Jump on a non-block not found error succeeded, want failure")
	}
	if strings.Contains(err.Error(), "block no longer exists") {
		t.Errorf("err = %v, want it not to report a missing Rex block", err)
	}
	if !strings.Contains(err.Error(), "rex server does not answer: session target session-1 not found") {
		t.Errorf("err = %v, want the rex error passed on", err)
	}
	if len(calls) != 1 {
		t.Errorf("rex calls = %q, want only inspect", calls)
	}
}

func TestJumpInspectWithoutSessionIDFails(t *testing.T) {
	var calls [][]string
	run := func(args ...string) ([]byte, []byte, error) {
		calls = append(calls, append([]string(nil), args...))
		if reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}) {
			return []byte(`{"block":{"window_id":"win-1"}}`), nil, nil
		}
		return nil, nil, fmt.Errorf("unexpected rex call %q", args)
	}
	_, err := focus.Jump(context.Background(), focus.Target{ID: "worker", Name: "build", Block: "block-1"}, "", run)
	if err == nil {
		t.Fatal("Jump with inspect output missing session_id succeeded, want failure")
	}
	if !strings.Contains(err.Error(), "cannot read Rex block inspect output") {
		t.Errorf("err = %v, want cannot read Rex block inspect output", err)
	}
	if len(calls) != 1 {
		t.Errorf("rex calls = %q, want only inspect", calls)
	}
}
