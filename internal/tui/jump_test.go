package tui

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/vieitesss/recado/internal/agents"
)

func TestEnterJumpsToSelectedAgentAndKeepsView(t *testing.T) {
	one := liveAgent("one", "/home/me/dotfiles", "idle", 1)
	one.RexBlock = "block-one"
	two := liveAgent("two", "/home/me/site", "idle", 1)
	two.RexBlock = "block-two"
	var jumped []string
	m := testModelWithJump(fixedSource([]agents.Agent{one, two}, nil), nil, func(address string) error {
		jumped = append(jumped, address)
		return nil
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	loadOnce(t, m)
	m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	before := viewText(m)
	selected := m.selected

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("Enter on a live local row with a Rex block did not start a jump")
	}
	if len(jumped) != 0 {
		t.Fatalf("jump ran during Update: %v", jumped)
	}
	msg := cmd()
	if _, ok := msg.(jumpDoneMsg); !ok {
		t.Fatalf("jump returned %T, want jumpDoneMsg", msg)
	}
	if _, next := m.Update(msg); next != nil {
		t.Errorf("finishing the jump returned a command %T, want none", next)
	}
	if len(jumped) != 1 || jumped[0] != "recado://local/two" {
		t.Errorf("jumped to %v, want recado://local/two", jumped)
	}
	if m.detail {
		t.Error("jump opened the detail view")
	}
	if m.selected != selected {
		t.Errorf("selection = %d, want %d", m.selected, selected)
	}
	if viewText(m) != before {
		t.Errorf("successful jump changed the view:\nbefore:\n%s\nafter:\n%s", before, viewText(m))
	}
}

func TestEnterInDetailJumpsToShownAgentAndKeepsView(t *testing.T) {
	one := liveAgent("one", "/home/me/dotfiles", "idle", 1)
	one.RexBlock = "block-one"
	two := liveAgent("two", "/home/me/site", "idle", 1)
	two.RexBlock = "block-two"
	var jumped []string
	m := testModelWithJump(fixedSource([]agents.Agent{one, two}, nil), nil, func(address string) error {
		jumped = append(jumped, address)
		return nil
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	loadOnce(t, m)
	m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !m.detail {
		t.Fatal("d did not open detail")
	}
	before := viewText(m)
	selected, address := m.selected, m.detailAddress

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("Enter in detail did not start a jump")
	}
	m.Update(cmd())
	if len(jumped) != 1 || jumped[0] != "recado://local/two" {
		t.Errorf("jumped to %v, want the shown agent recado://local/two", jumped)
	}
	if !m.detail || m.detailAddress != address || m.selected != selected {
		t.Errorf("detail=%v address=%q selected=%d, want detail view and selection kept", m.detail, m.detailAddress, m.selected)
	}
	if viewText(m) != before {
		t.Errorf("successful detail jump changed the view:\nbefore:\n%s\nafter:\n%s", before, viewText(m))
	}
}

func TestFailedJumpShowsOneCleanLineUntilNextKey(t *testing.T) {
	agent := liveAgent("one", "/home/me/dotfiles", "idle", 1)
	agent.RexBlock = "block-one"
	fail := errors.New("cannot\n\x07jump\x1b[31m")
	var calls int
	m := testModelWithJump(fixedSource([]agents.Agent{agent}, nil), nil, func(string) error {
		calls++
		if calls == 1 {
			return fail
		}
		return nil
	})
	m.Update(tea.WindowSizeMsg{Width: 8, Height: 10})
	loadOnce(t, m)

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("Enter did not start a jump")
	}
	_, next := m.Update(cmd())
	if next != nil {
		t.Fatalf("failed jump returned %T, want no command", next)
	}
	content := viewText(m)
	lines := strings.Split(content, "\n")
	if len(lines) != 10 {
		t.Fatalf("rendered %d lines, want 10:\n%s", len(lines), content)
	}
	found := 0
	for _, line := range lines {
		if line == "cannot …" {
			found++
		}
		if strings.Contains(line, "cannot") && strings.ContainsAny(line, "\x1b\x07") {
			t.Errorf("jump failure kept control characters: %q", line)
		}
	}
	if found != 1 {
		t.Errorf("jump failure not shown once, clipped to width:\n%s", content)
	}

	// Any key press clears the failure line.
	m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if strings.Contains(viewText(m), "cannot") {
		t.Errorf("failure line survived the next key press:\n%s", viewText(m))
	}

	// A successful jump after a failure shows nothing.
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("second Enter did not start a jump")
	}
	m.Update(cmd())
	if strings.Contains(viewText(m), "cannot") || len(m.notes()) != 0 {
		t.Errorf("successful jump left a note: %v\n%s", m.notes(), viewText(m))
	}
}

func TestFailedJumpInDetailShowsReasonAndKeepsView(t *testing.T) {
	agent := liveAgent("one", "/home/me/dotfiles", "idle", 1)
	agent.RexBlock = "block-one"
	m := testModelWithJump(fixedSource([]agents.Agent{agent}, nil), nil, func(string) error {
		return errors.New("boom\nsecond\x07")
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 12})
	loadOnce(t, m)
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	selected, address := m.selected, m.detailAddress

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("Enter in detail did not start a jump")
	}
	m.Update(cmd())
	if !m.detail || m.detailAddress != address || m.selected != selected {
		t.Errorf("failed detail jump left detail=%v address=%q selected=%d", m.detail, m.detailAddress, m.selected)
	}
	content := viewText(m)
	lines := strings.Split(content, "\n")
	if len(lines) != 12 {
		t.Fatalf("detail rendered %d lines, want 12:\n%s", len(lines), content)
	}
	if lines[len(lines)-1] != detailKeysLine {
		t.Errorf("last line = %q, want %q", lines[len(lines)-1], detailKeysLine)
	}
	if strings.Contains(content, "\x1b") || strings.Contains(content, "\x07") {
		t.Errorf("detail kept control characters: %q", content)
	}
	if !strings.Contains(content, "boom second") {
		t.Errorf("detail missing jump failure:\n%s", content)
	}
	if strings.Count(content, "boom second") != 1 {
		t.Errorf("jump failure not on one line:\n%s", content)
	}

	m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if strings.Contains(viewText(m), "boom second") {
		t.Errorf("detail failure survived the next key press:\n%s", viewText(m))
	}
}

func TestJumpRunsInBackgroundAndBlocksSecondEnter(t *testing.T) {
	one := liveAgent("one", "/home/me/dotfiles", "idle", 1)
	one.RexBlock = "block-one"
	two := liveAgent("two", "/home/me/site", "idle", 1)
	two.RexBlock = "block-two"
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	m := testModelWithJump(fixedSource([]agents.Agent{one, two}, nil), nil, func(string) error {
		calls.Add(1)
		close(entered)
		<-release
		return nil
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	loadOnce(t, m)

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("Enter did not start a jump")
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("jump did not start in the background")
	}

	if _, next := m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"}); next != nil {
		t.Errorf("j during jump returned %T, want no command", next)
	}
	if m.selected != 1 {
		t.Errorf("selection = %d, want 1 after j during jump", m.selected)
	}
	if _, next := m.Update(tickMsg{machine: 0, gen: m.machines[0].tickGen}); next == nil {
		t.Error("a refresh tick during jump did not start a read")
	}
	if _, next := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); next != nil {
		t.Error("second Enter during jump started another jump")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("jump calls = %d, want 1 while the first is running", got)
	}

	close(release)
	select {
	case msg := <-done:
		m.Update(msg)
	case <-time.After(2 * time.Second):
		t.Fatal("jump did not finish after release")
	}
	if m.jumpRunning {
		t.Error("model still freeing the jump after it finished")
	}
}

func TestEnterRejectsRowsThatCannotJumpWithoutCallingRex(t *testing.T) {
	runEnter := func(t *testing.T, m *Model) tea.Cmd {
		t.Helper()
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		return cmd
	}

	t.Run("another machine", func(t *testing.T) {
		remote := agentOn("pi", "worker", "/srv/worker", "busy", 1)
		remote.RexBlock = "block-pi"
		var calls atomic.Int32
		m := testModelWithJump(
			fixedSource(nil, nil), nil,
			func(string) error { calls.Add(1); return nil },
			Remote{Machine: "pi", Source: fixedSource(nil, nil)},
		)
		m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
		loadOnce(t, m)
		deliver(m, 1, []agents.Agent{remote}, nil)
		selectRow(t, m, "worker")
		cmd := runEnter(t, m)
		if cmd != nil || calls.Load() != 0 {
			t.Fatalf("remote row called the jump: cmd=%v calls=%d", cmd, calls.Load())
		}
		line := lineWith(t, m, "other Machines yet")
		for _, want := range []string{"pi", "Machine pi"} {
			if !strings.Contains(line, want) {
				t.Errorf("remote failure = %q, want %q", line, want)
			}
		}
	})

	t.Run("gone", func(t *testing.T) {
		manager := liveAgent("manager", "/home/me/work", "idle", 1)
		sub := fullGoneAgent("sub", "/home/me/sub")
		sub.Name = "sub-name"
		rec := goneRecord("local", "sub", "/home/me/sub")
		rec.Caller = "recado://local/manager"
		var calls atomic.Int32
		m := testModelWithJump(
			fixedSource([]agents.Agent{manager}, nil),
			func() ([]LaunchRecord, error) { return []LaunchRecord{rec}, nil },
			func(string) error { calls.Add(1); return nil },
		)
		m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
		finishRecords(t, m, loadOnce(t, m))
		m.Update(loadMsg{machine: 0, list: []agents.Agent{manager, sub}})
		selectRow(t, m, "sub")
		cmd := runEnter(t, m)
		if cmd != nil || calls.Load() != 0 {
			t.Fatalf("gone row called the jump: cmd=%v calls=%d", cmd, calls.Load())
		}
		if line := lineWith(t, m, "agent sub-name is gone"); line != "agent sub-name is gone" {
			t.Errorf("gone failure = %q, want agent sub-name is gone", line)
		}
	})

	t.Run("unknown", func(t *testing.T) {
		rec := goneRecord("pi", "worker", "/srv/worker")
		rec.Caller = "recado://local/manager"
		var calls atomic.Int32
		m := testModelWithJump(
			fixedSource([]agents.Agent{liveAgent("manager", "/home/me/work", "idle", 1)}, nil),
			func() ([]LaunchRecord, error) { return []LaunchRecord{rec}, nil },
			func(string) error { calls.Add(1); return nil },
			Remote{Machine: "pi", Source: fixedSource(nil, nil)},
		)
		m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
		_, records := m.Update(m.load(0)())
		finishRecords(t, m, records)
		selectRow(t, m, "worker")
		cmd := runEnter(t, m)
		if cmd != nil || calls.Load() != 0 {
			t.Fatalf("unknown row called the jump: cmd=%v calls=%d", cmd, calls.Load())
		}
		line := lineWith(t, m, "unknown")
		for _, want := range []string{"worker", "unknown", "pi"} {
			if !strings.Contains(line, want) {
				t.Errorf("unknown failure = %q, want %q", line, want)
			}
		}
	})

	t.Run("no Rex block", func(t *testing.T) {
		var calls atomic.Int32
		m := testModelWithJump(
			fixedSource([]agents.Agent{liveAgent("one", "/home/me/dotfiles", "idle", 1)}, nil),
			nil,
			func(string) error { calls.Add(1); return nil },
		)
		m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
		loadOnce(t, m)
		cmd := runEnter(t, m)
		if cmd != nil || calls.Load() != 0 {
			t.Fatalf("row without a block called the jump: cmd=%v calls=%d", cmd, calls.Load())
		}
		if line := lineWith(t, m, "no recorded Rex block"); line != "agent one has no recorded Rex block" {
			t.Errorf("no-block failure = %q, want agent one has no recorded Rex block", line)
		}
	})
}

func TestEnterWithNoRowSelectedDoesNothing(t *testing.T) {
	var calls atomic.Int32
	m := testModelWithJump(fixedSource(nil, nil), nil, func(string) error {
		calls.Add(1)
		return fmt.Errorf("unexpected jump")
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 12})
	loadOnce(t, m)
	before := viewText(m)
	if _, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
		t.Fatalf("Enter with no row returned %T, want no command", cmd)
	}
	if calls.Load() != 0 {
		t.Errorf("Enter with no row called the jump %d times", calls.Load())
	}
	if viewText(m) != before {
		t.Errorf("Enter with no row changed the view:\nbefore:\n%s\nafter:\n%s", before, viewText(m))
	}
}

func TestFailedJumpKeepsSelectedRowVisible(t *testing.T) {
	list := func() []agents.Agent {
		return []agents.Agent{
			liveAgent("a1", "/home/me/a1", "busy", 1),
			liveAgent("a2", "/home/me/a2", "busy", 1),
			liveAgent("a3", "/home/me/a3", "busy", 1),
			liveAgent("a4", "/home/me/a4", "busy", 1),
		}
	}
	assertVisible := func(t *testing.T, m *Model) {
		t.Helper()
		if !strings.Contains(viewText(m), "~/a4") {
			t.Fatalf("selected row left the view:\n%s", viewText(m))
		}
	}
	t.Run("rejected at once", func(t *testing.T) {
		m := testModelWithJump(fixedSource(list(), nil), nil, func(string) error {
			return errors.New("unexpected jump")
		})
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 7})
		loadOnce(t, m)
		selectRow(t, m, "a4")
		before := viewText(m)
		assertVisible(t, m)

		m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if !strings.Contains(viewText(m), "no recorded Rex block") {
			t.Fatalf("failure line missing:\n%s", viewText(m))
		}
		assertVisible(t, m)

		m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
		if strings.Contains(viewText(m), "no recorded Rex block") {
			t.Fatalf("failure line survived the next key:\n%s", viewText(m))
		}
		assertVisible(t, m)
		if viewText(m) != before {
			t.Errorf("clearing the failure changed the view:\nbefore:\n%s\nafter:\n%s", before, viewText(m))
		}
	})
	t.Run("fails later", func(t *testing.T) {
		rows := list()
		rows[3].RexBlock = "block-four"
		m := testModelWithJump(fixedSource(rows, nil), nil, func(string) error {
			return errors.New("boom")
		})
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 7})
		loadOnce(t, m)
		selectRow(t, m, "a4")
		before := viewText(m)
		assertVisible(t, m)

		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if cmd == nil {
			t.Fatal("Enter did not start a jump")
		}
		m.Update(cmd())
		if !strings.Contains(viewText(m), "boom") {
			t.Fatalf("failure line missing:\n%s", viewText(m))
		}
		assertVisible(t, m)

		m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
		if strings.Contains(viewText(m), "boom") {
			t.Fatalf("failure line survived the next key:\n%s", viewText(m))
		}
		assertVisible(t, m)
		if viewText(m) != before {
			t.Errorf("clearing the failure changed the view:\nbefore:\n%s\nafter:\n%s", before, viewText(m))
		}
	})
}

func TestFailedJumpLineSurvivesSmallWindows(t *testing.T) {
	for height := 5; height >= 1; height-- {
		t.Run(fmt.Sprintf("height %d", height), func(t *testing.T) {
			agent := liveAgent("a1", "/home/me/a1", "busy", 1)
			m := testModelWithJump(fixedSource([]agents.Agent{agent}, nil), nil, func(string) error {
				return errors.New("unexpected jump")
			})
			m.Update(tea.WindowSizeMsg{Width: 80, Height: height})
			loadOnce(t, m)
			m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

			content := viewText(m)
			lines := strings.Split(content, "\n")
			if len(lines) != height {
				t.Fatalf("rendered %d lines, want %d:\n%s", len(lines), height, content)
			}
			if !strings.Contains(content, "no recorded Rex block") {
				t.Errorf("failure line missing at height %d:\n%s", height, content)
			}
			keys := false
			for _, line := range lines {
				if line == keysLine {
					keys = true
				}
			}
			if want := height >= 3; keys != want {
				t.Errorf("key line shown = %v at height %d, want %v:\n%s", keys, height, want, content)
			}
			if height >= 2 && !strings.Contains(content, "~/a1") {
				t.Errorf("selected row missing at height %d:\n%s", height, content)
			}
		})
	}
}

func TestKeyLinesNameEnter(t *testing.T) {
	if !strings.Contains(keysLine, "Enter jump") {
		t.Errorf("list key line = %q, want Enter jump", keysLine)
	}
	if !strings.Contains(detailKeysLine, "Enter jump") {
		t.Errorf("detail key line = %q, want Enter jump", detailKeysLine)
	}
}
