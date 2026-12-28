package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/machine"
)

func agentOn(machineName, id, dir, state string, minutesAgo int) agents.Agent {
	a := liveAgent(id, dir, state, minutesAgo)
	a.Address = "recado://" + machineName + "/" + id
	return a
}

// deliver finishes one read of the numbered machine.
func deliver(m *Model, machine int, list []agents.Agent, err error) {
	m.Update(loadMsg{machine: machine, list: list, err: err})
}

func lineWith(t *testing.T, m *Model, text string) string {
	t.Helper()
	for _, line := range strings.Split(viewText(m), "\n") {
		if strings.Contains(line, text) {
			return line
		}
	}
	t.Fatalf("no line with %q:\n%s", text, viewText(m))
	return ""
}

func piModel(height int) *Model {
	m := testModel(fixedSource(nil, nil), Remote{Machine: "pi", Source: fixedSource(nil, nil)})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: height})
	return m
}

func TestRowsNestSubagentsAcrossMachines(t *testing.T) {
	manager := liveAgent("manager", "/home/me/a", "idle", 1)
	away := agentOn("pi", "away", "/home/me/b", "busy", 1)
	away.LaunchedBy = "recado://local/manager"
	same := agentOn("pi", "manager", "/srv/c", "idle", 1) // same id, another Machine
	rows := BuildRows([]Group{
		{Machine: "local", Agents: []agents.Agent{manager}},
		{Machine: "pi", Agents: []agents.Agent{same, away}},
	}, testNow, "/home/me")

	if len(rows) != 3 {
		t.Fatalf("rows = %+v, want 3", rows)
	}
	if r := rows[0]; r.Address != "recado://local/manager" || r.Waiting {
		t.Errorf("rows[0] = %+v, want the local manager, not waiting while its Subagent is busy", r)
	}
	if r := rows[1]; r.ID != "away" || r.Depth != 1 || r.Group != 0 || r.Machine != "pi" || r.Dir != "/home/me/b" {
		t.Errorf("rows[1] = %+v, want away nested, marked pi, with its absolute directory", r)
	}
	if r := rows[2]; r.Address != "recado://pi/manager" || r.Group != 1 || r.Machine != "" || !r.Waiting {
		t.Errorf("rows[2] = %+v, want pi's own manager waiting in its group", r)
	}
	if line := RenderRows(rows, 100)[1]; !strings.HasSuffix(line, "@pi") {
		t.Errorf("line = %q, want @pi", line)
	}
}

func TestCreatorFromHere(t *testing.T) {
	for in, want := range map[string]string{
		"":                             "",
		"recado://local/boss":          "recado://pi/boss",
		"recado+upstream://me/boss":    "recado://local/boss",
		"recado+upstream://other/boss": unknownCreator,
		"recado://third/boss":          unknownCreator,
		"not an address":               unknownCreator,
	} {
		if got := creatorFromHere(in, "pi", "me"); got != want {
			t.Errorf("creatorFromHere(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRemoteSourceReadsAndTranslates(t *testing.T) {
	const script = `echo '{"agents":[{"id":"sub","live":true,"launched_by":"recado+upstream://me/boss","last_message":{"from":"recado+upstream://me/alice","time":"2026-08-01T10:04:00.000Z","text":"hi"}},{"id":"peer","live":true,"last_message":{"from":"recado://local/carol","time":"2026-08-01T10:04:00.000Z","text":"yo"}},{"id":"old","live":true}]}'`
	registry := &machine.Registry{Path: t.TempDir() + "/machines.toml", Kinds: map[string]machine.Kind{
		// The words recado adds become the script's arguments.
		"ssh": func(string) []string { return []string{"/bin/sh", "-c", script, "sh"} },
	}}
	if err := registry.Add("pi", "ssh", "pi"); err != nil {
		t.Fatal(err)
	}
	list, _, err := RemoteSource(context.Background(), agents.Lister{Machines: registry}, "pi", "me")(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Address != "recado://pi/sub" || list[0].LaunchedBy != "recado://local/boss" || list[2].LaunchedBy != "" {
		t.Errorf("list = %+v", list)
	}
	for i, want := range map[int]string{0: "recado://local/alice", 1: "recado://pi/carol"} {
		if lm := list[i].LastMessage; lm == nil || lm.From != want {
			t.Errorf("list[%d].LastMessage = %+v, want from %q", i, lm, want)
		}
	}
}

func TestViewGroupsByMachine(t *testing.T) {
	m := piModel(20)
	if got := lineWith(t, m, "pi"); got != "pi   connecting" {
		t.Errorf("heading before the first read = %q", got)
	}
	deliver(m, 0, []agents.Agent{liveAgent("one", "/home/me/one", "idle", 1)}, nil)
	if !strings.Contains(viewText(m), "~/one") {
		t.Error("local rows wait for the other machine")
	}
	deliver(m, 1, []agents.Agent{agentOn("pi", "two", "/srv/two", "idle", 1)}, nil)
	lines := strings.Split(viewText(m), "\n")
	if lines[0] != "2 waiting on you" || lines[2] != "local" || lines[4] != "" || lines[5] != "pi" || !strings.Contains(lines[6], "/srv/two") {
		t.Errorf("view:\n%s", viewText(m))
	}

	deliver(m, 1, nil, nil)
	if !strings.Contains(viewText(m), "no live agents") {
		t.Errorf("empty machine:\n%s", viewText(m))
	}
	sub := agentOn("pi", "sub", "/srv/sub", "busy", 1)
	sub.LaunchedBy = "recado://local/one"
	deliver(m, 1, []agents.Agent{sub}, nil)
	if strings.Contains(viewText(m), "no live agents") || !strings.Contains(viewText(m), "only Subagents") {
		t.Errorf("machine whose agents are nested elsewhere:\n%s", viewText(m))
	}
}

func TestUnreachableMachineKeepsItsRowsUntilItRecovers(t *testing.T) {
	m := piModel(20)
	deliver(m, 0, nil, nil)
	deliver(m, 1, nil, errors.New("no\nroute"))
	if got := lineWith(t, m, "pi"); got != "pi   unreachable: no route" {
		t.Errorf("never reached = %q", got)
	}
	if got := m.machines[1].interval(); got != retryInterval {
		t.Errorf("interval while failing = %s", got)
	}

	list := []agents.Agent{agentOn("pi", "two", "/srv/two", "busy", 1)}
	deliver(m, 1, list, nil)
	m.now = func() time.Time { return testNow.Add(2 * time.Minute) }
	deliver(m, 1, nil, errors.New("no route"))
	if got := lineWith(t, m, "unreachable"); got != "pi   unreachable, as of 2m ago: no route" {
		t.Errorf("heading = %q", got)
	}
	if len(m.rows) != 1 || !m.rows[0].Stale {
		t.Errorf("rows = %+v, want the last one, stale", m.rows)
	}

	deliver(m, 1, list, nil)
	if strings.Contains(viewText(m), "unreachable") || m.rows[0].Stale {
		t.Errorf("still stale after recovering:\n%s", viewText(m))
	}
	if got := m.machines[1].interval(); got != remoteInterval {
		t.Errorf("interval once recovered = %s", got)
	}
}

func TestSlowMachineIsReadOnceAndDoesNotDelayLocal(t *testing.T) {
	m := piModel(20)
	m.Init()
	deliver(m, 0, nil, nil) // pi has not answered
	if _, cmd := m.Update(tickMsg{machine: 0, gen: m.machines[0].tickGen}); cmd == nil {
		t.Error("a slow machine stopped the local refresh")
	}
	if _, cmd := m.Update(tickMsg{machine: 1, gen: m.machines[1].tickGen}); cmd != nil {
		t.Error("pi was read twice at once")
	}
	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"}); cmd != nil {
		t.Error("r read machines already being read")
	}
}

func TestScrollReachesEveryMachine(t *testing.T) {
	m := piModel(7) // header, blank, heading, three body lines, keys
	deliver(m, 0, []agents.Agent{
		liveAgent("a", "/w/a", "busy", 1), liveAgent("b", "/w/b", "busy", 1), liveAgent("c", "/w/c", "busy", 1),
	}, nil)
	deliver(m, 1, []agents.Agent{
		agentOn("pi", "d", "/w/d", "busy", 1), agentOn("pi", "e", "/w/e", "busy", 1), agentOn("pi", "f", "/w/f", "busy", 1),
	}, nil)
	for i, dir := range []string{"/w/a", "/w/b", "/w/c", "/w/d", "/w/e", "/w/f"} {
		if i > 0 {
			m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
		}
		lineWith(t, m, dir)
		if got := len(strings.Split(viewText(m), "\n")); got != 7 {
			t.Fatalf("%s: %d lines, want 7", dir, got)
		}
	}
	if got := strings.Split(viewText(m), "\n")[2]; got != "pi" {
		t.Errorf("fixed heading = %q, want pi", got)
	}

	// The last row brings in a machine that has none.
	deliver(m, 1, nil, errors.New("no route"))
	deliver(m, 1, nil, nil)
	deliver(m, 1, nil, errors.New("no route"))
	m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	lineWith(t, m, "pi   unreachable")
}
