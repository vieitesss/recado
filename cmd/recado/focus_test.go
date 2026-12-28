package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/focus"
)

type fakeFocusRex struct {
	calls [][]string
	run   func(args []string) (stdout, stderr []byte, err error)
}

func (f *fakeFocusRex) runner() focus.Runner {
	return func(args ...string) ([]byte, []byte, error) {
		f.calls = append(f.calls, slices.Clone(args))
		return f.run(args)
	}
}

func successfulJumpRex(calls *[][]string) focus.Runner {
	return func(args ...string) ([]byte, []byte, error) {
		*calls = append(*calls, slices.Clone(args))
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
}

func liveAgent(id, name, block string) string {
	return fmt.Sprintf(`{"harness":"fake","pid":%d,"name":%q,"cwd":"/work/%s","rex_block":%q}`, os.Getpid(), name, id, block)
}

func TestFocusShowsAgentInRexApp(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	var calls [][]string
	a.focusRex = successfulJumpRex(&calls)

	out, err := exec(t, a, "", "focus", "worker")
	if err != nil {
		t.Fatalf("focus: %v", err)
	}
	if got, want := out, "focused build (worker)\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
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

func TestFocusFindsABlockInAnotherRexSession(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	t.Setenv("REX_BLOCK", "block-other")
	t.Setenv("REX_CLIENT", "")

	dir := t.TempDir()
	body := `#!/bin/sh
set -eu
if [ "${1:-}" = "--autostart=false" ]; then shift; fi
cmd=${1:-}
sub=${2:-}
case "$cmd $sub" in
"block inspect"|"block focus")
	shift 2
	scope=
	while [ "$#" -gt 0 ]; do
		case "$1" in
		-s) scope=${2:-}; shift 2 ;;
		--) shift; break ;;
		*) shift ;;
		esac
	done
	block=${1:-}
	if [ -n "$scope" ]; then
		if [ "$scope" != "block-1" ]; then
			printf 'Error: block target "%s" not found: session scope: no open block has ID "%s"\n' "$block" "$block" >&2
			exit 3
		fi
	elif [ -n "${REX_BLOCK:-}" ] && [ "$block" != "$REX_BLOCK" ]; then
		printf 'Error: block target "%s" not found\n' "$block" >&2
		exit 3
	fi
	if [ "$cmd" = "block" ] && [ "$sub" = "inspect" ]; then
		printf '{"session_id":"session:abc","block":{"window_id":"win-1"}}\n'
	fi
	;;
"client ls")
	printf '{"clients":[{"client_id":"app-1","info":{"kind":"app","name":"studio"},"session_ids":["session:abc"]}]}\n'
	;;
"-C app-1")
	;;
*)
	printf 'unexpected rex call: %s\n' "$*" >&2
	exit 1
	;;
esac
`
	if err := writeExecutable(filepath.Join(dir, "rex"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	out, err := exec(t, a, "", "focus", "worker")
	if err != nil {
		t.Fatalf("focus with REX_BLOCK of another session: %v", err)
	}
	if got, want := out, "focused build (worker)\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

func TestFocusJSONReportsTheJump(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	var calls [][]string
	a.focusRex = successfulJumpRex(&calls)

	out, err := exec(t, a, "", "focus", "--json", "worker")
	if err != nil {
		t.Fatalf("focus --json: %v", err)
	}
	got := decode[struct {
		Agent   string `json:"agent"`
		Name    string `json:"name"`
		Block   string `json:"block"`
		Session string `json:"session"`
		Client  string `json:"client"`
	}](t, out)
	if got.Agent != "worker" || got.Name != "build" || got.Block != "block-1" || got.Session != "session:abc" || got.Client != "app-1" {
		t.Errorf("json = %+v", got)
	}
	if strings.TrimSpace(out) == "focused build (worker)" {
		t.Errorf("--json printed the text line: %q", out)
	}
}

func TestFocusResolvesAgentLikeSend(t *testing.T) {
	for _, arg := range []string{"worker", "build", "work", "rker", "recado://local/worker"} {
		t.Run(arg, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
			var calls [][]string
			a.focusRex = successfulJumpRex(&calls)

			out, err := exec(t, a, "", "focus", arg)
			if err != nil {
				t.Fatalf("focus %s: %v", arg, err)
			}
			if got, want := out, "focused build (worker)\n"; got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
			if len(calls) != 4 {
				t.Errorf("rex calls = %q, want the four jump calls", calls)
			}
		})
	}
}

func TestFocusUnknownAgentIsUsageError(t *testing.T) {
	a, _ := newTestApp(t, false)
	calls := 0
	a.focusRex = func(...string) ([]byte, []byte, error) {
		calls++
		return nil, nil, fmt.Errorf("unexpected rex call")
	}
	_, err := exec(t, a, "", "focus", "ghost")
	if exitCode(err) != 2 {
		t.Fatalf("focus unknown: exit %d, want 2 (err %v)", exitCode(err), err)
	}
	if !strings.Contains(err.Error(), "unknown agent") {
		t.Errorf("err = %v, want unknown agent", err)
	}
	if calls != 0 {
		t.Errorf("unknown agent ran rex %d times, want 0", calls)
	}
}

func TestFocusAmbiguousAgentIsUsageError(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "a-one", liveAgent("a-one", "build", "block-1"))
	writeAgent(t, a, "b-two", liveAgent("b-two", "build", "block-2"))
	calls := 0
	a.focusRex = func(...string) ([]byte, []byte, error) {
		calls++
		return nil, nil, fmt.Errorf("unexpected rex call")
	}
	_, err := exec(t, a, "", "focus", "build")
	if exitCode(err) != 2 {
		t.Fatalf("focus ambiguous: exit %d, want 2 (err %v)", exitCode(err), err)
	}
	for _, part := range []string{"ambiguous agent name", "a-one", "b-two"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("err = %v, want it to contain %q", err, part)
		}
	}
	if calls != 0 {
		t.Errorf("ambiguous agent ran rex %d times, want 0", calls)
	}
}

func TestFocusGoneAgentFailsWithoutRex(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", fmt.Sprintf(`{"harness":"fake","pid":%d,"name":"build","rex_block":"block-1"}`, deadPID))
	calls := 0
	a.focusRex = func(...string) ([]byte, []byte, error) {
		calls++
		return nil, nil, fmt.Errorf("unexpected rex call")
	}
	_, err := exec(t, a, "", "focus", "worker")
	if exitCode(err) != 1 {
		t.Fatalf("focus gone: exit %d, want 1 (err %v)", exitCode(err), err)
	}
	if !strings.Contains(err.Error(), "gone") {
		t.Errorf("err = %v, want gone", err)
	}
	if calls != 0 {
		t.Errorf("gone agent ran rex %d times, want 0", calls)
	}
}

func TestFocusAgentWithoutRexBlockFailsWithoutRex(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", fmt.Sprintf(`{"harness":"fake","pid":%d,"name":"build"}`, os.Getpid()))
	calls := 0
	a.focusRex = func(...string) ([]byte, []byte, error) {
		calls++
		return nil, nil, fmt.Errorf("unexpected rex call")
	}
	_, err := exec(t, a, "", "focus", "worker")
	if exitCode(err) != 1 {
		t.Fatalf("focus without block: exit %d, want 1 (err %v)", exitCode(err), err)
	}
	if !strings.Contains(err.Error(), "no recorded Rex block") {
		t.Errorf("err = %v, want no recorded Rex block", err)
	}
	if calls != 0 {
		t.Errorf("agent without block ran rex %d times, want 0", calls)
	}
}

func TestFocusAgentOnAnotherMachineFailsWithoutContact(t *testing.T) {
	for _, arg := range []string{"rpi/worker", "recado://rpi/worker"} {
		t.Run(arg, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			calls := 0
			a.focusRex = func(...string) ([]byte, []byte, error) {
				calls++
				return nil, nil, fmt.Errorf("unexpected rex call")
			}
			_, err := exec(t, a, "", "focus", arg)
			if exitCode(err) != 1 {
				t.Fatalf("focus remote: exit %d, want 1 (err %v)", exitCode(err), err)
			}
			for _, part := range []string{"rpi", "other Machines yet"} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("err = %v, want it to contain %q", err, part)
				}
			}
			if calls != 0 {
				t.Errorf("remote agent ran rex %d times, want 0", calls)
			}
		})
	}
}

func TestFocusWithoutRexInstalledFails(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	t.Setenv("PATH", t.TempDir())
	_, err := exec(t, a, "", "focus", "worker")
	if exitCode(err) != 1 {
		t.Fatalf("focus without rex: exit %d, want 1 (err %v)", exitCode(err), err)
	}
	if !strings.Contains(err.Error(), "rex is not installed") {
		t.Errorf("err = %v, want rex is not installed", err)
	}
}

func TestFocusRexServerFailureInspectsOnly(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		return nil, []byte("Error: no Rex server is listening\n"), fmt.Errorf("exit status 1")
	}}
	a.focusRex = f.runner()
	_, err := exec(t, a, "", "focus", "worker")
	if exitCode(err) != 1 {
		t.Fatalf("focus server down: exit %d, want 1 (err %v)", exitCode(err), err)
	}
	for _, part := range []string{"rex server does not answer", "no Rex server is listening"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("err = %v, want it to contain %q", err, part)
		}
	}
	want := [][]string{{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("rex calls = %q, want only inspect %q", f.calls, want)
	}
}

func TestFocusMissingBlockFailsAfterInspectOnly(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		return nil, []byte("Error: block target \"block-1\" not found: session scope: no open block has ID \"block-1\"\n"), fmt.Errorf("exit status 1")
	}}
	a.focusRex = f.runner()
	_, err := exec(t, a, "", "focus", "worker")
	if exitCode(err) != 1 {
		t.Fatalf("focus missing block: exit %d, want 1 (err %v)", exitCode(err), err)
	}
	if !strings.Contains(err.Error(), "Rex block no longer exists") {
		t.Errorf("err = %v, want Rex block no longer exists", err)
	}
	want := [][]string{{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("rex calls = %q, want only inspect %q", f.calls, want)
	}
}

func TestFocusWithoutRexAppFailsBeforeChangingAnything(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		switch len(args) {
		case 8:
			return []byte(`{"session_id":"session:abc","block":{"window_id":"win-1"}}`), nil, nil
		case 4:
			return []byte(`{"clients":[{"client_id":"cli-1","info":{"kind":"cli","name":"rex"}}]}`), nil, nil
		}
		return nil, nil, fmt.Errorf("unexpected rex call %q", args)
	}}
	a.focusRex = f.runner()
	_, err := exec(t, a, "", "focus", "worker")
	if exitCode(err) != 1 {
		t.Fatalf("focus without app: exit %d, want 1 (err %v)", exitCode(err), err)
	}
	if !strings.Contains(err.Error(), "no Rex app is connected") {
		t.Errorf("err = %v, want no Rex app is connected", err)
	}
	want := [][]string{
		{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"},
		{"--autostart=false", "client", "ls", "--json"},
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("rex calls = %q, want only inspect and client ls %q", f.calls, want)
	}
}

func TestFocusAppRefusalPassesOnItsMessage(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		switch {
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}):
			return []byte(`{"session_id":"session:abc","block":{"window_id":"win-1"}}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
			return []byte(`{"clients":[{"client_id":"app-1","info":{"kind":"app","name":"studio"}}]}`), nil, nil
		case len(args) > 4 && args[1] == "-C":
			return nil, []byte("Error: remote control is disabled for app-1\n"), fmt.Errorf("exit status 1")
		}
		return nil, nil, fmt.Errorf("unexpected rex call %q", args)
	}}
	a.focusRex = f.runner()
	_, err := exec(t, a, "", "focus", "worker")
	if exitCode(err) != 1 {
		t.Fatalf("focus refused: exit %d, want 1 (err %v)", exitCode(err), err)
	}
	if got, want := err.Error(), "remote control is disabled for app-1"; got != want {
		t.Errorf("err = %q, want %q", got, want)
	}
	if len(f.calls) != 3 || reflect.DeepEqual(f.calls[2], []string{"--autostart=false", "block", "focus", "-s", "block-1", "--", "block-1"}) {
		t.Errorf("rex calls = %q, want no block focus after the app refused", f.calls)
	}
}

func TestFocusSeveralAppsUsesTheOneAttachedToTheSession(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		switch {
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}):
			return []byte(`{"session_id":"session:abc","block":{"window_id":"win-1"}}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
			return []byte(`{"clients":[{"client_id":"app-1","info":{"kind":"app","name":"one"},"session_ids":["session:other"]},{"client_id":"app-2","info":{"kind":"app","name":"two"},"session_ids":["session:abc"]},{"client_id":"cli","info":{"kind":"cli","name":"rex"}}]}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "-C", "app-2", "do", "session.select", "session_id=session:abc", "window_id=win-1"}):
			return nil, nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "focus", "-s", "block-1", "--", "block-1"}):
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("unexpected rex call %q", args)
	}}
	a.focusRex = f.runner()
	if _, err := exec(t, a, "", "focus", "worker"); err != nil {
		t.Fatalf("focus: %v", err)
	}
	if len(f.calls) != 4 {
		t.Errorf("rex calls = %q, want four", f.calls)
	}
}

func TestFocusSingleAppWithoutSessionIDsOrWindowID(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("", "", "block-1"))
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		switch {
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}):
			return []byte(`{"session_id":"session:abc","block":{}}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
			return []byte(`{"clients":[{"client_id":"app-1","info":{"kind":"app","name":"studio"}}]}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "-C", "app-1", "do", "session.select", "session_id=session:abc"}):
			return nil, nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "focus", "-s", "block-1", "--", "block-1"}):
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("unexpected rex call %q", args)
	}}
	a.focusRex = f.runner()
	out, err := exec(t, a, "", "focus", "worker")
	if err != nil {
		t.Fatalf("focus: %v", err)
	}
	if got, want := out, "focused worker\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

func TestFocusAttachedAppBeatsRexClient(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	t.Setenv("REX_CLIENT", "app-1")
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		switch {
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}):
			return []byte(`{"session_id":"session:abc","block":{"window_id":"win-1"}}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
			return []byte(`{"clients":[{"client_id":"app-1","info":{"kind":"app","name":"one"}},{"client_id":"app-2","info":{"kind":"app","name":"two"},"session_ids":["session:abc"]}]}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "-C", "app-2", "do", "session.select", "session_id=session:abc", "window_id=win-1"}):
			return nil, nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "focus", "-s", "block-1", "--", "block-1"}):
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("unexpected rex call %q", args)
	}}
	a.focusRex = f.runner()
	if _, err := exec(t, a, "", "focus", "worker"); err != nil {
		t.Fatalf("focus: %v", err)
	}
	if len(f.calls) != 4 {
		t.Errorf("rex calls = %q, want four", f.calls)
	}
}

func TestFocusSeveralAppsHonoursRexClient(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sessions []string
	}{
		{"both attached", []string{`["session:abc"]`, `["session:abc"]`}},
		{"neither attached", []string{"", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
			t.Setenv("REX_CLIENT", "app-2")
			clients := []string{
				`{"client_id":"app-1","info":{"kind":"app","name":"one"}`,
				`{"client_id":"app-2","info":{"kind":"app","name":"two"}`,
			}
			for i, s := range tc.sessions {
				if s != "" {
					clients[i] += `,"session_ids":` + s
				}
				clients[i] += `}`
			}
			f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
				switch {
				case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}):
					return []byte(`{"session_id":"session:abc","block":{"window_id":"win-1"}}`), nil, nil
				case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
					return []byte(`{"clients":[` + strings.Join(clients, ",") + `]}`), nil, nil
				case reflect.DeepEqual(args, []string{"--autostart=false", "-C", "app-2", "do", "session.select", "session_id=session:abc", "window_id=win-1"}):
					return nil, nil, nil
				case reflect.DeepEqual(args, []string{"--autostart=false", "block", "focus", "-s", "block-1", "--", "block-1"}):
					return nil, nil, nil
				}
				return nil, nil, fmt.Errorf("unexpected rex call %q", args)
			}}
			a.focusRex = f.runner()
			if _, err := exec(t, a, "", "focus", "worker"); err != nil {
				t.Fatalf("focus: %v", err)
			}
			if len(f.calls) != 4 {
				t.Errorf("rex calls = %q, want four", f.calls)
			}
		})
	}
}

func TestFocusSeveralAppsUnsettledListsThemWithoutChangingRex(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	t.Setenv("REX_CLIENT", "")
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		switch {
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}):
			return []byte(`{"session_id":"session:abc","block":{"window_id":"win-1"}}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
			return []byte(`{"clients":[{"client_id":"app-1","info":{"kind":"app","name":"one"}},{"client_id":"app-2","info":{"kind":"app","name":"two"}}]}`), nil, nil
		}
		return nil, nil, fmt.Errorf("unexpected rex call %q", args)
	}}
	a.focusRex = f.runner()
	_, err := exec(t, a, "", "focus", "worker")
	if exitCode(err) != 1 {
		t.Fatalf("focus unsettled apps: exit %d, want 1 (err %v)", exitCode(err), err)
	}
	for _, part := range []string{"REX_CLIENT", "one (app-1)", "two (app-2)"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("err = %v, want it to contain %q", err, part)
		}
	}
	want := [][]string{
		{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"},
		{"--autostart=false", "client", "ls", "--json"},
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("rex calls = %q, want only inspect and client ls %q", f.calls, want)
	}
}

func TestFocusBlockIsAlwaysReadAsABlock(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "--autostart=false"))
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		want := []string{"--autostart=false", "block", "inspect", "--json", "-s", "--autostart=false", "--", "--autostart=false"}
		if !reflect.DeepEqual(args, want) {
			return nil, nil, fmt.Errorf("unexpected rex call %q", args)
		}
		return nil, []byte("Error: block target \"--autostart=false\" not found: session scope: session \"--autostart=false\" not found\n"), fmt.Errorf("exit status 1")
	}}
	a.focusRex = f.runner()
	_, err := exec(t, a, "", "focus", "worker")
	if exitCode(err) != 1 {
		t.Fatalf("focus flag-like block: exit %d, want 1 (err %v)", exitCode(err), err)
	}
	if !strings.Contains(err.Error(), "Rex block no longer exists") {
		t.Errorf("err = %v, want Rex block no longer exists", err)
	}
	want := [][]string{{"--autostart=false", "block", "inspect", "--json", "-s", "--autostart=false", "--", "--autostart=false"}}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("rex calls = %q, want only %q", f.calls, want)
	}
}

func TestFocusBlockFocusFailureSaysTheSessionWasShown(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		switch {
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}):
			return []byte(`{"session_id":"session:abc","block":{"window_id":"win-1"}}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
			return []byte(`{"clients":[{"client_id":"app-1","info":{"kind":"app","name":"studio"}}]}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "-C", "app-1", "do", "session.select", "session_id=session:abc", "window_id=win-1"}):
			return nil, nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "focus", "-s", "block-1", "--", "block-1"}):
			return nil, []byte("Error: block target \"block-1\" not found: session scope: no open block has ID \"block-1\"\n"), fmt.Errorf("exit status 1")
		}
		return nil, nil, fmt.Errorf("unexpected rex call %q", args)
	}}
	a.focusRex = f.runner()
	_, err := exec(t, a, "", "focus", "worker")
	if exitCode(err) != 1 {
		t.Fatalf("focus after block vanished: exit %d, want 1 (err %v)", exitCode(err), err)
	}
	for _, part := range []string{"Rex block no longer exists", "Rex app now shows the agent's session"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("err = %v, want it to contain %q", err, part)
		}
	}
	want := [][]string{
		{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"},
		{"--autostart=false", "client", "ls", "--json"},
		{"--autostart=false", "-C", "app-1", "do", "session.select", "session_id=session:abc", "window_id=win-1"},
		{"--autostart=false", "block", "focus", "-s", "block-1", "--", "block-1"},
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("rex calls = %q, want %q", f.calls, want)
	}
}

func TestFocusAppRefusalWithNoOutputIsPlain(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		switch {
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}):
			return []byte(`{"session_id":"session:abc","block":{}}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
			return []byte(`{"clients":[{"client_id":"app-1","info":{"kind":"app","name":"studio"}}]}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "-C", "app-1", "do", "session.select", "session_id=session:abc"}):
			return nil, nil, fmt.Errorf("exit status 1")
		}
		return nil, nil, fmt.Errorf("unexpected rex call %q", args)
	}}
	a.focusRex = f.runner()
	_, err := exec(t, a, "", "focus", "worker")
	if exitCode(err) != 1 {
		t.Fatalf("focus without refusal output: exit %d, want 1 (err %v)", exitCode(err), err)
	}
	if got, want := err.Error(), "rex app refused the action"; got != want {
		t.Errorf("err = %q, want %q", got, want)
	}
	if len(f.calls) != 3 {
		t.Errorf("rex calls = %q, want no block focus after the app refused", f.calls)
	}
}

func TestFocusStripsRexErrorPrefix(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		return nil, []byte("Error: no Rex server is running\n"), fmt.Errorf("exit status 1")
	}}
	a.focusRex = f.runner()
	_, err := exec(t, a, "", "focus", "worker")
	if exitCode(err) != 1 {
		t.Fatalf("focus server down: exit %d, want 1 (err %v)", exitCode(err), err)
	}
	if got, want := err.Error(), "rex server does not answer: no Rex server is running"; got != want {
		t.Errorf("err = %q, want %q", got, want)
	}
}

func TestFocusSanitizesRexAndRegistryText(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", fmt.Sprintf(`{"harness":"fake","pid":%d,"name":"\u001b[31mbuild\u001b[0m\u0007","rex_block":"block-1"}`, os.Getpid()))
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		switch {
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}):
			return []byte(`{"session_id":"session:abc","block":{"window_id":"win-1"}}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
			return []byte("{\"clients\":[{\"client_id\":\"app-1\",\"info\":{\"kind\":\"app\",\"name\":\"\u001b]0;bad\u0007\"}},{\"client_id\":\"app-2\",\"info\":{\"kind\":\"app\",\"name\":\"two\"}}]}"), nil, nil
		}
		return nil, nil, fmt.Errorf("unexpected rex call %q", args)
	}}
	a.focusRex = f.runner()
	_, err := exec(t, a, "", "focus", "worker")
	if err == nil {
		t.Fatal("focus with two unattached apps succeeded, want failure listing them")
	}
	if strings.ContainsAny(err.Error(), "\x1b\x07\x00\n\r") {
		t.Errorf("err = %q, want control characters removed", err.Error())
	}

	var calls [][]string
	a.focusRex = successfulJumpRex(&calls)
	out, err := exec(t, a, "", "focus", "worker")
	if err != nil {
		t.Fatalf("focus with one app: %v", err)
	}
	if got, want := out, "focused build (worker)\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
	if strings.ContainsAny(out, "\x1b\x07") {
		t.Errorf("output = %q, want control characters removed", out)
	}
}

func TestFocusSanitizesRexRefusalMessage(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeAgent(t, a, "worker", liveAgent("worker", "build", "block-1"))
	f := &fakeFocusRex{run: func(args []string) ([]byte, []byte, error) {
		switch {
		case reflect.DeepEqual(args, []string{"--autostart=false", "block", "inspect", "--json", "-s", "block-1", "--", "block-1"}):
			return []byte(`{"session_id":"session:abc","block":{"window_id":"win-1"}}`), nil, nil
		case reflect.DeepEqual(args, []string{"--autostart=false", "client", "ls", "--json"}):
			return []byte(`{"clients":[{"client_id":"app-1","info":{"kind":"app","name":"studio"}}]}`), nil, nil
		}
		return nil, []byte("Error: remote \x1b[31mcontrol\x1b[0m \x07is off\n"), fmt.Errorf("exit status 1")
	}}
	a.focusRex = f.runner()
	_, err := exec(t, a, "", "focus", "worker")
	if err == nil {
		t.Fatal("focus refusal succeeded, want failure")
	}
	if got, want := err.Error(), "remote control is off"; got != want {
		t.Errorf("err = %q, want %q", got, want)
	}
}
