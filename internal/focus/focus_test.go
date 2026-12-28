package focus_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/vieitesss/recado/internal/focus"
)

func TestJumpFocusesBlockAndShowsSessionInTheApp(t *testing.T) {
	var calls [][]string
	run := func(args ...string) ([]byte, []byte, error) {
		calls = append(calls, append([]string(nil), args...))
		switch {
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "--", "block-1"}):
			return []byte(`{"session_id":"session:abc","block":{"window_id":"win-1"}}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
			return []byte(`{"clients":[{"client_id":"app-1","info":{"kind":"app","name":"studio"},"connection_state":"connected","session_ids":["session:abc"]}]}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "-C", "app-1", "do", "session.select", "session_id=session:abc", "window_id=win-1"}):
			return nil, nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "focus", "--", "block-1"}):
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
		{"--autostart=false", "block", "inspect", "--json", "--", "block-1"},
		{"--autostart=false", "client", "ls", "--json"},
		{"--autostart=false", "-C", "app-1", "do", "session.select", "session_id=session:abc", "window_id=win-1"},
		{"--autostart=false", "block", "focus", "--", "block-1"},
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Errorf("rex calls:\n got %q\nwant %q", calls, wantCalls)
	}
}
