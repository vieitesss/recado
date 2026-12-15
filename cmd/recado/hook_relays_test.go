package main

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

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

func TestMachineAddSkipsEnrollmentWithoutLiveLocalAgent(t *testing.T) {
	cases := []struct {
		name string
		addr string
		dead bool
	}{
		{name: "no address"},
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
