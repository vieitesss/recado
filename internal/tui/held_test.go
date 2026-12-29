package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/vieitesss/recado/internal/agents"
)

// readLocal runs one read of this Machine and hands its answer to the view. The
// other Machines are not read, so they never answer.
func readLocal(m *Model) {
	m.machines[0].refreshing = false
	m.Update(m.load(0)())
}

func heldModel(counts *map[string]int, err *error) *Model {
	m := testModel(fixedSource(nil, nil),
		Remote{Machine: "pi", Source: fixedSource(nil, nil)},
		Remote{Machine: "nas", Source: fixedSource(nil, nil)},
	).WithHeld(func() (map[string]int, error) { return *counts, *err })
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	return m
}

func TestHeadingShowsHeldCount(t *testing.T) {
	counts := map[string]int{"pi": 2, "local": 7}
	var readErr error
	m := heldModel(&counts, &readErr)
	readLocal(m)

	check := func(machine, want string) {
		t.Helper()
		if got := lineWith(t, m, machine); got != want {
			t.Errorf("heading = %q, want %q", got, want)
		}
	}
	check("pi", "pi   2 held   connecting")
	check("nas", "nas   connecting") // not a Peer: no count
	check("local", "local")

	deliver(m, 1, nil, errors.New("no route"))
	check("pi", "pi   2 held   unreachable: no route")
	deliver(m, 1, nil, nil)
	check("pi", "pi   2 held")
	deliver(m, 1, nil, errors.New("no route"))
	check("pi", "pi   2 held   unreachable, as of 0s ago: no route")

	// The count follows this Machine's reads while the other doesn't answer.
	counts = map[string]int{"pi": 3}
	readLocal(m)
	check("pi", "pi   3 held   unreachable, as of 0s ago: no route")

	counts = map[string]int{"pi": 0}
	readLocal(m)
	check("pi", "pi   unreachable, as of 0s ago: no route")
}

func TestHeldReadErrorShowsNoCount(t *testing.T) {
	counts := map[string]int{"pi": 2}
	var readErr error
	m := heldModel(&counts, &readErr)
	readLocal(m)

	readErr = errors.New("permission denied")
	readLocal(m)
	if got := lineWith(t, m, "pi"); got != "pi   connecting" {
		t.Errorf("heading = %q, want no count", got)
	}
	if strings.Contains(viewText(m), "permission denied") {
		t.Errorf("view shows the read error:\n%s", viewText(m))
	}
}

func TestNarrowHeadingKeepsHeldCount(t *testing.T) {
	counts := map[string]int{"pi": 2}
	var readErr error
	m := heldModel(&counts, &readErr)
	readLocal(m)
	deliver(m, 1, []agents.Agent{
		agentOn("pi", "one", "/srv/one", "idle", 1),
		agentOn("pi", "two", "/srv/two", "idle", 1),
		agentOn("pi", "three", "/srv/three", "idle", 1),
	}, nil)
	deliver(m, 1, nil, errors.New("no route to the other machine"))
	m.Update(tea.WindowSizeMsg{Width: 20, Height: 30})
	if got := lineWith(t, m, "pi   "); got != "pi   2 held   unrea…" {
		t.Errorf("narrow heading = %q", got)
	}

	// Scrolled into pi, its heading stays on top with the count.
	m.Update(tea.WindowSizeMsg{Width: 20, Height: 6})
	for range 2 {
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if got := strings.Split(viewText(m), "\n")[2]; got != "pi   2 held   unrea…" {
		t.Errorf("heading on top = %q:\n%s", got, viewText(m))
	}
}
