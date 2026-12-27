package agents_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// deadPID is above Linux's and macOS's pid ceilings, so it is never live.
const deadPID = 1 << 22

// hermetic points everything a listing reads at temporary directories and
// returns the registry to fill. rex is not on PATH until stubRex puts it there.
func hermetic(t *testing.T) *store.Store {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv("RECADO_STATE_DIR", root)
	t.Setenv("PATH", t.TempDir())
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// stubRex puts on PATH a rex that runs body, a shell script.
func stubRex(t *testing.T, body string) {
	t.Helper()
	stubCommand(t, "rex", body)
}

// stubCommand makes name, running the shell script body, the only command on
// PATH.
func stubCommand(t *testing.T, name, body string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

const rexAnswers = `case "$1 $2" in
"ls --json") echo '{"sessions":[{"session_id":"session:abc","label":"personal_sb"}]}' ;;
"session inspect")
	[ "$3" = block-1 ] || exit 1
	echo '{"session_id":"session:def","label":"personal_slots"}' ;;
*) exit 1 ;;
esac
`

func register(t *testing.T, st *store.Store, entry store.Agent) {
	t.Helper()
	if err := st.Register(entry); err != nil {
		t.Fatal(err)
	}
}

func list(t *testing.T, l agents.Lister, machine string, withGone bool) map[string]agents.Agent {
	t.Helper()
	listed, damaged, err := l.List(context.Background(), machine, withGone)
	if err != nil {
		t.Fatal(err)
	}
	if len(damaged) != 0 {
		t.Fatalf("damaged = %v, want none", damaged)
	}
	byID := map[string]agents.Agent{}
	for _, a := range listed {
		if _, ok := byID[a.ID]; ok {
			t.Fatalf("%s is listed twice: %+v", a.ID, listed)
		}
		byID[a.ID] = a
	}
	return byID
}

func TestListLabelsARecordedSession(t *testing.T) {
	st := hermetic(t)
	stubRex(t, rexAnswers)
	register(t, st, store.Agent{ID: "sub-1", Harness: "fake", PID: os.Getpid(), Name: "recado", CWD: "/work", State: store.AgentIdle, RexSession: "session:abc"})

	got := list(t, agents.Lister{}, "", false)["sub-1"]
	want := agents.Agent{
		ID: "sub-1", Address: "recado://local/sub-1", Name: "recado", Harness: "fake", PID: os.Getpid(),
		Live: true, State: "idle", CWD: "/work", RexSession: "session:abc", RexLabel: "personal_sb",
	}
	if got != want {
		t.Errorf("sub-1 = %+v, want %+v", got, want)
	}
}

func TestListCarriesLaunchedByModelAndTimestamps(t *testing.T) {
	st := hermetic(t)
	started := time.Date(2026, 8, 1, 10, 2, 3, 456000000, time.UTC)
	register(t, st, store.Agent{
		ID: "sub-1", Harness: "claude", PID: os.Getpid(), Started: started,
		LaunchedBy: "recado://local/manager", Model: "claude-sonnet-4-5", State: store.AgentBusy,
	})
	register(t, st, store.Agent{
		ID: "gone", Harness: "claude", PID: deadPID, Started: started,
		LaunchedBy: "recado://local/manager", Model: "claude-sonnet-4-5", State: store.AgentBusy,
	})
	for _, id := range []string{"sub-1", "gone"} {
		if err := st.SetState(id, store.AgentBusy); err != nil {
			t.Fatal(err)
		}
	}

	live := list(t, agents.Lister{}, "", false)["sub-1"]
	if live.LaunchedBy != "recado://local/manager" || live.Model != "claude-sonnet-4-5" {
		t.Errorf("sub-1 = %+v, want launched_by and model carried", live)
	}
	if live.Started != envelope.FormatTime(started) {
		t.Errorf("started = %q, want %q", live.Started, envelope.FormatTime(started))
	}
	if live.StateTS == "" {
		t.Error("live StateTS is empty, want the state change time")
	}

	all := list(t, agents.Lister{}, "", true)
	gone := all["gone"]
	if gone.StateTS != "" {
		t.Errorf("gone state_ts = %q, want none", gone.StateTS)
	}
	if gone.Started != envelope.FormatTime(started) || gone.LaunchedBy != "recado://local/manager" || gone.Model != "claude-sonnet-4-5" {
		t.Errorf("gone = %+v, want its session data kept without state_ts", gone)
	}
}

func TestListLooksUpTheSessionOfABlock(t *testing.T) {
	st := hermetic(t)
	stubRex(t, rexAnswers)
	register(t, st, store.Agent{ID: "sub-1", Harness: "fake", PID: os.Getpid(), RexBlock: "block-1"})

	got := list(t, agents.Lister{}, "local", false)["sub-1"]
	if got.RexSession != "session:def" || got.RexLabel != "personal_slots" || got.RexBlock != "block-1" {
		t.Errorf("sub-1 = %+v, want session:def labelled personal_slots, looked up from block-1", got)
	}
}

func TestListWithoutGoneDoesNotRunRexForGoneRecordedSession(t *testing.T) {
	st := hermetic(t)
	register(t, st, store.Agent{ID: "gone", Harness: "fake", PID: deadPID, RexSession: "session:abc"})
	called := false
	l := agents.Lister{Rex: func(...string) ([]byte, error) {
		called = true
		return nil, nil
	}}

	listed, _, err := l.List(context.Background(), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Error("List ran rex for a gone entry it does not show")
	}
	if len(listed) != 0 {
		t.Errorf("List = %+v, want no live agents", listed)
	}
}

func TestListShowsGoneAgentsOnlyWhenAsked(t *testing.T) {
	st := hermetic(t)
	stubRex(t, rexAnswers)
	register(t, st, store.Agent{ID: "live", Harness: "fake", PID: os.Getpid()})
	register(t, st, store.Agent{ID: "gone", Harness: "fake", PID: deadPID, State: store.AgentBusy, RexSession: "session:abc"})
	register(t, st, store.Agent{ID: "gone-block", Harness: "fake", PID: deadPID, RexBlock: "block-1"})
	archive := filepath.Join(os.Getenv("RECADO_STATE_DIR"), "agents", "gone")
	if err := os.MkdirAll(archive, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archive, "archived.json"), []byte(`{"harness":"fake","pid":4194304}`), 0o600); err != nil {
		t.Fatal(err)
	}

	live := list(t, agents.Lister{}, "", false)
	if _, ok := live["live"]; !ok || len(live) != 1 {
		t.Errorf("without gone = %+v, want only live", live)
	}
	all := list(t, agents.Lister{}, "", true)
	if len(all) != 4 {
		t.Fatalf("with gone = %+v, want live, gone, gone-block and archived", all)
	}
	if got := all["gone"]; got.Live || got.State != "" || got.RexLabel != "personal_sb" {
		t.Errorf("gone = %+v, want not live, no state and its recorded session labelled", got)
	}
	if got := all["gone-block"]; got.RexSession != "" || got.RexLabel != "" {
		t.Errorf("gone-block = %+v, want no session: a gone agent's block is not looked up", got)
	}
}

func TestListReturnsDamagedEntriesAsData(t *testing.T) {
	st := hermetic(t)
	register(t, st, store.Agent{ID: "sub-1", Harness: "fake", PID: os.Getpid()})
	if err := os.WriteFile(filepath.Join(os.Getenv("RECADO_STATE_DIR"), "agents", "broken.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	listed, damaged, err := agents.Lister{}.List(context.Background(), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ID != "sub-1" {
		t.Errorf("listed = %+v, want only sub-1", listed)
	}
	var bad *store.DamagedError
	if len(damaged) != 1 || !errors.As(damaged[0], &bad) || !strings.HasPrefix(damaged[0].Error(), "agents/broken.json: ") {
		t.Errorf("damaged = %v, want one *store.DamagedError naming agents/broken.json", damaged)
	}
}

func TestListLeavesRexFieldsEmptyWithoutAUsableRex(t *testing.T) {
	for name, body := range map[string]string{
		"missing": "",
		"failing": "exit 1\n",
		"junk":    "echo 'not json'\n",
	} {
		t.Run(name, func(t *testing.T) {
			st := hermetic(t)
			if body != "" {
				stubRex(t, body)
			}
			register(t, st, store.Agent{ID: "recorded", Harness: "fake", PID: os.Getpid(), RexSession: "session:abc"})
			register(t, st, store.Agent{ID: "block", Harness: "fake", PID: os.Getpid(), RexBlock: "block-1"})

			got := list(t, agents.Lister{}, "", false)
			if r := got["recorded"]; r.RexSession != "session:abc" || r.RexLabel != "" {
				t.Errorf("recorded = %+v, want its session and no label", r)
			}
			if b := got["block"]; b.RexSession != "" || b.RexLabel != "" || b.RexBlock != "block-1" {
				t.Errorf("block = %+v, want only its block", b)
			}
		})
	}
}

func TestListReturnsWhenContextEndsWhileRexSleeps(t *testing.T) {
	st := hermetic(t)
	started := filepath.Join(t.TempDir(), "rex-started")
	stubRex(t, ": > '"+started+"'\n/bin/sleep 2\n")
	register(t, st, store.Agent{ID: "sub-1", Harness: "fake", PID: os.Getpid(), RexSession: "session:abc"})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := agents.Lister{}.List(ctx, "", false)
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("rex never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("List did not return within 500ms after context ended while rex slept")
	}
}

// remoteLister lists a machine "rpi" whose transport runs script.
func remoteLister(t *testing.T, script string) agents.Lister {
	t.Helper()
	r := &machine.Registry{Path: filepath.Join(t.TempDir(), "machines.toml"), Kinds: map[string]machine.Kind{
		"fake": func(string) []string { return []string{"sh", "-c", script} },
	}}
	if err := r.Add("rpi", "fake", "rpi"); err != nil {
		t.Fatal(err)
	}
	return agents.Lister{Machines: r}
}

func TestListAsksAConfiguredMachineAndAddressesItsAgents(t *testing.T) {
	l := remoteLister(t, `printf '{"agents":[{"id":"sub-1","name":"sb","harness":"fake","pid":7,"live":true,"state":"idle","cwd":"/work","rex_label":"login"},{"id":"sub-2","harness":"fake","pid":8,"live":false,"state":"busy"}]}'`)

	live := list(t, l, "rpi", false)
	want := agents.Agent{ID: "sub-1", Address: "recado://rpi/sub-1", Name: "sb", Harness: "fake", PID: 7, Live: true, State: "idle", CWD: "/work", RexLabel: "login"}
	if len(live) != 1 || live["sub-1"] != want {
		t.Errorf("without gone = %+v, want only %+v", live, want)
	}
	all := list(t, l, "rpi", true)
	if got := all["sub-2"]; len(all) != 2 || got.Live || got.State != "" || got.Address != "recado://rpi/sub-2" {
		t.Errorf("with gone = %+v, want sub-2 gone, with no state", all)
	}
}

func TestListReadsANewerRecadosOptionalFields(t *testing.T) {
	l := remoteLister(t, `printf '{"agents":[{"id":"sub-1","harness":"claude","pid":7,"live":true,"state":"idle","launched_by":"recado://rpi/manager","model":"claude-sonnet-4-5","started":"2026-08-01T10:02:03.456Z","state_ts":"2026-08-01T10:05:00.000Z"},{"id":"sub-2","harness":"claude","pid":8,"live":false,"state":"idle","state_ts":"2026-08-01T10:05:00.000Z"}]}'`)

	live := list(t, l, "rpi", false)["sub-1"]
	if live.LaunchedBy != "recado://rpi/manager" || live.Model != "claude-sonnet-4-5" || live.Started != "2026-08-01T10:02:03.456Z" || live.StateTS != "2026-08-01T10:05:00.000Z" {
		t.Errorf("live = %+v, want the remote optional fields kept", live)
	}
	gone := list(t, l, "rpi", true)["sub-2"]
	if gone.State != "" || gone.StateTS != "" {
		t.Errorf("gone = %+v, want no state or state_ts", gone)
	}
}

func TestListRejectsAnInvalidRemoteResponse(t *testing.T) {
	l := remoteLister(t, `printf '{"agents":[{"id":"../etc"}]}'`)
	_, _, err := l.List(context.Background(), "rpi", false)
	if want := `machine "rpi": invalid agents response: agent id "../etc"`; err == nil || err.Error() != want {
		t.Fatalf("invalid id error = %v, want %q", err, want)
	}

	l = remoteLister(t, `printf 'not json'`)
	_, _, err = l.List(context.Background(), "rpi", false)
	if err == nil || !strings.HasPrefix(err.Error(), `machine "rpi": invalid agents response: `) {
		t.Fatalf("bad JSON error = %v, want an invalid agents response", err)
	}
}

func TestListReadsTheConfiguredMachinesByDefault(t *testing.T) {
	hermetic(t)
	stubCommand(t, "docker", `echo '{"agents":[{"id":"sub-1","live":true}]}'`)
	configured := &machine.Registry{
		Path:  filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "recado", "machines.toml"),
		Kinds: machine.DefaultKinds(),
	}
	if err := configured.Add("box", "docker", "box"); err != nil {
		t.Fatal(err)
	}

	if got := list(t, agents.Lister{}, "box", false)["sub-1"]; got.Address != "recado://box/sub-1" {
		t.Errorf("sub-1 = %+v, want it listed through the configured machine box", got)
	}
	_, _, err := agents.Lister{}.List(context.Background(), "nas", false)
	if !errors.Is(err, machine.ErrUnknownMachine) {
		t.Fatalf("List(nas) = %v, want machine.ErrUnknownMachine from the default registry", err)
	}
}
