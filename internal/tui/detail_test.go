package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/vieitesss/recado/internal/agents"
)

func detailAgent(unread int, last *agents.LastMessage) agents.Agent {
	a := liveAgent("one", "/home/me/dotfiles", "idle", 1)
	a.Name = "dotfiles"
	a.Address = "recado://local/one"
	a.Started = ago(120)
	a.Unread = &unread
	a.LastMessage = last
	return a
}

func TestDOpensDetailWithAgentFields(t *testing.T) {
	last := &agents.LastMessage{From: "recado://local/boss", Time: ago(5), Text: "hello there"}
	m := testModel(fixedSource([]agents.Agent{detailAgent(2, last)}, nil))
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	loadOnce(t, m)

	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"}); cmd != nil {
		t.Fatal("d returned a command")
	}
	if !m.detail {
		t.Fatal("d did not open the detail view")
	}
	content := viewText(m)
	wantLines := []string{
		"Name: dotfiles",
		"Address: recado://local/one",
		"Directory: ~/dotfiles",
		"Started: " + ago(120),
		"Unread: 2",
		"Last message from: recado://local/boss",
		"Last message age: 5m",
		"Last message text: hello there",
	}
	lines := strings.Split(content, "\n")
	for _, want := range wantLines {
		found := false
		for _, line := range lines {
			if line == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("detail missing line %q:\n%s", want, content)
		}
	}
	if lines[len(lines)-1] != detailKeysLine {
		t.Errorf("last detail line = %q, want %q", lines[len(lines)-1], detailKeysLine)
	}

	if _, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape}); cmd != nil {
		t.Fatal("esc from detail returned a command")
	}
	if m.detail {
		t.Fatal("esc did not return to the list")
	}
	if !strings.HasSuffix(viewText(m), keysLine) {
		t.Errorf("list after esc does not end with keys %q:\n%s", keysLine, viewText(m))
	}
}

func TestEnterChangesNothingInEitherView(t *testing.T) {
	one := liveAgent("one", "/home/me/dotfiles", "idle", 1)
	two := liveAgent("two", "/home/me/site", "idle", 1)
	m := testModel(fixedSource([]agents.Agent{one, two}, nil))
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	loadOnce(t, m)
	m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})

	listBefore := viewText(m)
	if _, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
		t.Fatal("enter on the list returned a command")
	}
	if m.detail {
		t.Fatal("enter on the list opened the detail view")
	}
	if viewText(m) != listBefore {
		t.Errorf("enter on the list changed the view:\nbefore:\n%s\nafter:\n%s", listBefore, viewText(m))
	}

	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	detailBefore := viewText(m)
	if _, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
		t.Fatal("enter in the detail view returned a command")
	}
	if !m.detail {
		t.Fatal("enter in the detail view closed it")
	}
	if viewText(m) != detailBefore {
		t.Errorf("enter in the detail view changed the view:\nbefore:\n%s\nafter:\n%s", detailBefore, viewText(m))
	}
}

func TestDetailShowsDashForFieldsOlderRecadoOmits(t *testing.T) {
	a := liveAgent("old", "/home/me/dotfiles", "idle", 1)
	a.Name = ""
	a.CWD = ""
	a.Started = ""
	m := testModel(fixedSource([]agents.Agent{a}, nil))
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	loadOnce(t, m)
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})

	content := viewText(m)
	for _, want := range []string{
		"Name: -",
		"Address: recado://local/old",
		"Directory: -",
		"Started: -",
		"Unread: -",
		"Last message from: -",
		"Last message age: -",
		"Last message text: -",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("detail missing %q:\n%s", want, content)
		}
	}
}

func TestDetailKeepsRefreshingAndSaysWhenAgentDisappears(t *testing.T) {
	var current []agents.Agent
	source := func(bool) ([]agents.Agent, []error, error) { return current, nil, nil }
	m := testModel(source)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	current = []agents.Agent{detailAgent(1, &agents.LastMessage{From: "recado://local/boss", Time: ago(1), Text: "one"})}
	loadOnce(t, m)
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !m.detail || !strings.Contains(viewText(m), "Last message text: one") {
		t.Fatalf("detail not showing the first message:\n%s", viewText(m))
	}

	current = []agents.Agent{detailAgent(3, &agents.LastMessage{From: "recado://local/boss", Time: ago(1), Text: "two"})}
	_, cmd := m.Update(tickMsg{machine: 0, gen: m.machines[0].tickGen})
	if cmd == nil {
		t.Fatal("a tick stopped refreshing while the detail was open")
	}
	_, next := m.Update(cmd())
	if next == nil {
		t.Fatal("refresh while detail open did not schedule the next tick")
	}
	if !m.detail {
		t.Fatal("refresh closed the detail view")
	}
	content := viewText(m)
	if !strings.Contains(content, "Unread: 3") || !strings.Contains(content, "Last message text: two") {
		t.Errorf("detail did not keep up with the refresh:\n%s", content)
	}

	current = nil
	_, cmd = m.Update(tickMsg{machine: 0, gen: m.machines[0].tickGen})
	if cmd == nil {
		t.Fatal("a tick stopped refreshing after the agent disappeared")
	}
	_, next = m.Update(cmd())
	if next == nil {
		t.Fatal("refresh after disappearance did not schedule the next tick")
	}
	if !m.detail {
		t.Fatal("disappearing agent closed the detail view")
	}
	content = viewText(m)
	if !strings.Contains(content, "no longer listed") || !strings.Contains(content, "recado://local/one") {
		t.Errorf("detail does not say the agent disappeared:\n%s", content)
	}
}

func TestDetailKeysAndHostileTextFitTheWindow(t *testing.T) {
	a := detailAgent(0, &agents.LastMessage{
		From: "recado://local/boss",
		Time: ago(1),
		Text: "\x1b[31mred\x1b[0m\nFAKE_ROW",
	})
	m := testModel(fixedSource([]agents.Agent{a}, nil))
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 12})
	loadOnce(t, m)

	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	content := viewText(m)
	lines := strings.Split(content, "\n")
	if len(lines) != 12 {
		t.Errorf("detail rendered %d lines, want 12:\n%s", len(lines), content)
	}
	if lines[len(lines)-1] != detailKeysLine {
		t.Errorf("last detail line = %q, want %q", lines[len(lines)-1], detailKeysLine)
	}
	if strings.Contains(content, "\x1b") || strings.Contains(content, "FAKE_ROW") {
		t.Errorf("detail carries hostile text through:\n%q", content)
	}
	if !strings.Contains(content, "Last message text: red") {
		t.Errorf("detail missing sanitized text:\n%s", content)
	}

	// q and ctrl+c quit from the detail view as well as from the list.
	for _, key := range []tea.KeyPressMsg{
		{Code: 'q', Text: "q"},
		{Code: 'c', Mod: tea.ModCtrl},
	} {
		_, cmd := m.Update(key)
		if cmd == nil {
			t.Errorf("key %v in detail did not quit", key)
			continue
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Errorf("key %v in detail returned %T, want tea.QuitMsg", key, cmd())
		}
	}
}
