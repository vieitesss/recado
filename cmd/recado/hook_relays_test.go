package main

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

func addMachine(t *testing.T, a *app, name string) {
	t.Helper()
	if err := a.Machines.Add(name, "ssh", name); err != nil {
		t.Fatal(err)
	}
}

func relaySenders(t *testing.T, a *app, machine string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(a.Root, "relay", machine+".senders"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSessionStartEnrollsConfiguredMachinesAndStartsRelays(t *testing.T) {
	a, _ := newTestApp(t, false)
	for _, name := range []string{"rpi", "web"} {
		addMachine(t, a, name)
	}
	var started []string
	a.startRelay = func(machine string) error {
		started = append(started, machine)
		return nil
	}
	t.Setenv("RECADO_ADDR", "manager")
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))

	mustExec(t, a, "", "hook", "fake", "session-start")

	sort.Strings(started)
	if strings.Join(started, ",") != "rpi,web" {
		t.Errorf("started relays = %v, want rpi and web", started)
	}
	for _, name := range []string{"rpi", "web"} {
		if got := relaySenders(t, a, name); got != "manager\n" {
			t.Errorf("%s senders = %q, want manager enrolled", name, got)
		}
	}
}

func TestSessionStartIgnoresRelayStartFailure(t *testing.T) {
	a, _ := newTestApp(t, false)
	addMachine(t, a, "rpi")
	a.startRelay = func(string) error { return errors.New("relay start failed") }
	t.Setenv("RECADO_ADDR", "manager")
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))

	mustExec(t, a, "", "hook", "fake", "session-start")

	if got := relaySenders(t, a, "rpi"); got != "manager\n" {
		t.Errorf("senders = %q, want manager enrolled despite the start failure", got)
	}
}

func TestMachineAddEnrollsLiveLocalAgentAndStartsRelay(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "manager")
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	mustExec(t, a, "", "hook", "fake", "session-start")

	var started []string
	a.startRelay = func(machine string) error {
		started = append(started, machine)
		return nil
	}
	mustExec(t, a, "", "machine", "add", "rpi", "ssh", "rpi")

	if got := relaySenders(t, a, "rpi"); got != "manager\n" {
		t.Errorf("senders = %q, want manager enrolled", got)
	}
	if strings.Join(started, ",") != "rpi" {
		t.Errorf("started relays = %v, want rpi", started)
	}
}

func TestMachineAddEnrollsTheAgentWhoamiNames(t *testing.T) {
	const thread = "01a22336-0000-7000-8000-969a76713fa4"
	const conversation = "1208f8ee-309e-4f0b-bf0c-6a0aa1262060"
	cases := []struct {
		name    string
		harness harness.Harness
		env     map[string]string
		want    string
	}{
		{name: "codex session", harness: &harness.Codex{}, env: map[string]string{"CODEX_THREAD_ID": thread}, want: "76713fa4"},
		{name: "antigravity session", harness: &harness.Agy{}, env: map[string]string{"ANTIGRAVITY_CONVERSATION_ID": conversation}, want: "1208f8ee"},
		{name: "child of a launched agent", harness: &harness.Fake{}, env: map[string]string{
			"RECADO_ADDR": "parent", "RECADO_HARNESS": "pi", "FAKE_AGENT_ID": "child",
		}, want: "child"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			a.Harnesses = harness.Set{c.harness}
			for _, name := range []string{"RECADO_ADDR", "CODEX_THREAD_ID", "CODEX_SESSION_ID", "ANTIGRAVITY_CONVERSATION_ID"} {
				t.Setenv(name, c.env[name])
			}
			for name, value := range c.env {
				t.Setenv(name, value)
			}
			st, err := a.store()
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"parent", c.want} {
				if err := st.Register(store.Agent{ID: id, PID: os.Getpid()}); err != nil {
					t.Fatal(err)
				}
			}

			mustExec(t, a, "", "machine", "add", "rpi", "ssh", "rpi")

			if got := relaySenders(t, a, "rpi"); got != c.want+"\n" {
				t.Errorf("senders = %q, want %s enrolled", got, c.want)
			}
		})
	}
}

func TestMachineAddSkipsEnrollmentWithoutLiveLocalAgent(t *testing.T) {
	cases := []struct {
		name string
		addr string
		dead bool
	}{
		{name: "no address"},
		{name: "bad address", addr: "Nope!"},
		{name: "unknown agent", addr: "ghost"},
		{name: "dead agent", addr: "manager", dead: true},
		{name: "upstream address", addr: "recado+upstream://host/manager"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			if c.dead {
				st, err := a.store()
				if err != nil {
					t.Fatal(err)
				}
				if err := st.Register(store.Agent{ID: "manager"}); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("RECADO_ADDR", c.addr)
			var started []string
			a.startRelay = func(machine string) error {
				started = append(started, machine)
				return nil
			}

			mustExec(t, a, "", "machine", "add", "rpi", "ssh", "rpi")

			if len(started) != 0 {
				t.Errorf("started relays = %v, want none", started)
			}
			if _, err := os.Stat(filepath.Join(a.Root, "relay")); !os.IsNotExist(err) {
				t.Errorf("relay state created without a live local agent: %v", err)
			}
		})
	}
}
