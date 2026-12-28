package tui

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/vieitesss/recado/internal/agents"
)

func testModel(source Source, remotes ...Remote) *Model {
	return testModelWithRecords(source, nil, remotes...)
}

func testModelWithRecords(source Source, records RecordSource, remotes ...Remote) *Model {
	return testModelWithJump(source, records, nil, remotes...)
}

func testModelWithJump(source Source, records RecordSource, jump Jump, remotes ...Remote) *Model {
	m := New(source, records, jump, remotes...)
	m.now = func() time.Time { return testNow }
	m.home = "/home/me"
	return m
}

func loadOnce(t *testing.T, m *Model) tea.Cmd {
	t.Helper()
	cmd := m.Init()
	if cmd == nil {
		t.Fatal("Init returned no command")
	}
	updated, next := m.Update(cmd())
	if updated != m {
		t.Fatal("Update returned a different model")
	}
	return next
}

func fixedSource(list []agents.Agent, damaged []error) Source {
	return func(bool) ([]agents.Agent, []error, error) { return list, damaged, nil }
}

func viewText(m *Model) string {
	return m.View().Content
}

func TestViewShowsCountRowsAndKeys(t *testing.T) {
	one := liveAgent("one", "/home/me/dotfiles", "idle", 14)
	two := liveAgent("two", "/home/me/site", "idle", 3)
	busy := liveAgent("busy", "/home/me/recado", "busy", 2)
	m := testModel(fixedSource([]agents.Agent{one, two, busy}, nil))
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	next := loadOnce(t, m)
	if next == nil {
		t.Fatal("a load did not schedule the next refresh")
	}
	lines := strings.Split(viewText(m), "\n")
	if lines[0] != "2 waiting on you" {
		t.Errorf("first line = %q, want 2 waiting on you", lines[0])
	}
	if lines[2] != "local" {
		t.Errorf("line 2 = %q, want local", lines[2])
	}
	if len(lines) != 20 {
		t.Errorf("rendered %d lines, want 20", len(lines))
	}
	if lines[len(lines)-1] != keysLine {
		t.Errorf("last line = %q, want keys %q", lines[len(lines)-1], keysLine)
	}
	content := viewText(m)
	if !strings.Contains(content, "WAITING") || !strings.Contains(content, "~/dotfiles") || !strings.Contains(content, "busy") {
		t.Errorf("view missing rows:\n%s", content)
	}
}

func TestViewSaysWhenNothingWaitsOrNoAgents(t *testing.T) {
	m := testModel(fixedSource(nil, nil))
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 12})
	loadOnce(t, m)
	content := viewText(m)
	if !strings.Contains(content, "nothing waiting on you") || !strings.Contains(content, "no live agents") {
		t.Errorf("empty view = %q", content)
	}
	lines := strings.Split(content, "\n")
	if lines[len(lines)-1] != keysLine {
		t.Errorf("last line = %q, want keys", lines[len(lines)-1])
	}
}

func TestViewNotesDamagedEntriesOnOneLine(t *testing.T) {
	a := liveAgent("one", "/home/me/dotfiles", "idle", 1)
	m := testModel(fixedSource([]agents.Agent{a}, []error{errors.New("bad\nentry")}))
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 12})
	loadOnce(t, m)
	content := viewText(m)
	if !strings.Contains(content, "damaged registry entry left out: bad entry") {
		t.Errorf("view missing damaged note:\n%s", content)
	}
	if strings.Count(content, "damaged registry entry") != 1 {
		t.Errorf("damaged note not on one line:\n%s", content)
	}
}

func TestViewKeepsEachAgentOnOneLine(t *testing.T) {
	a := liveAgent("one", "/home/me/dir\nFAKE_ROW", "idle", 1)
	a.Model = "mod\nLINE2"
	a.Harness = "pi\x1b[31m"
	m := testModel(fixedSource([]agents.Agent{a}, []error{errors.New("bad\n\x1b[31mentry")}))
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 10})
	loadOnce(t, m)
	content := viewText(m)
	lines := strings.Split(content, "\n")
	if len(lines) != 10 {
		t.Fatalf("rendered %d lines, want 10:\n%s", len(lines), content)
	}
	if strings.Contains(content, "\x1b[31m") {
		t.Errorf("view still carries a raw red escape sequence:\n%q", content)
	}
	for _, want := range []string{"~/dir FAKE_ROW", "mod LINE2", "damaged registry entry left out: bad [31mentry"} {
		if !strings.Contains(content, want) {
			t.Errorf("view missing %q:\n%s", want, content)
		}
	}
	if !strings.HasSuffix(content, keysLine) {
		t.Errorf("key line pushed off the view:\n%s", content)
	}
}

func TestFailedReadKeepsLastRowsAndShowsErrorOnOneLine(t *testing.T) {
	a := liveAgent("one", "/home/me/dotfiles", "idle", 3)
	calls := 0
	source := func(bool) ([]agents.Agent, []error, error) {
		calls++
		if calls == 1 {
			return []agents.Agent{a}, nil, nil
		}
		return nil, nil, errors.New("cannot read\nregistry")
	}
	m := testModel(source)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 14})
	loadOnce(t, m)

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	if cmd == nil {
		t.Fatal("r did not start a read")
	}
	_, next := m.Update(cmd())
	if next == nil {
		t.Fatal("failed read did not schedule the next refresh")
	}
	lines := strings.Split(viewText(m), "\n")
	if lines[0] != "1 waiting on you" {
		t.Errorf("first line = %q, want last count kept", lines[0])
	}
	if !strings.Contains(viewText(m), "~/dotfiles") {
		t.Errorf("last rows were dropped:\n%s", viewText(m))
	}
	errorLines := 0
	for _, line := range lines {
		if strings.Contains(line, "error:") {
			errorLines++
			if !strings.Contains(line, "cannot read registry") {
				t.Errorf("error line = %q", line)
			}
		}
	}
	if errorLines != 1 {
		t.Errorf("error lines = %d, want 1:\n%s", errorLines, viewText(m))
	}
	if lines[len(lines)-1] != keysLine {
		t.Errorf("last line = %q, want keys", lines[len(lines)-1])
	}
}

func TestSlowReadNeverOverlapsTheNext(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var calls, active, peak atomic.Int32
	source := func(bool) ([]agents.Agent, []error, error) {
		calls.Add(1)
		n := active.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		once.Do(func() { close(entered) })
		<-release
		active.Add(-1)
		return []agents.Agent{liveAgent("one", "/w/one", "busy", 1)}, nil, nil
	}
	m := testModel(source)
	cmd := m.Init()
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	<-entered

	if _, next := m.Update(tickMsg{}); next != nil {
		t.Error("a tick started a second read while one was in flight")
	}
	if _, next := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"}); next != nil {
		t.Error("r started a second read while one was in flight")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("source calls = %d, want 1 while the first is in flight", got)
	}
	close(release)
	msg := <-done
	if _, next := m.Update(msg); next == nil {
		t.Error("finished read did not schedule the next refresh")
	}
	time.Sleep(10 * time.Millisecond)
	if got := peak.Load(); got != 1 {
		t.Errorf("peak concurrent reads = %d, want 1", got)
	}
	if m.machines[0].refreshing {
		t.Error("model still refreshing after the read finished")
	}
}

func TestRefreshKeepsAtMostOneTimer(t *testing.T) {
	list := []agents.Agent{liveAgent("one", "/w/one", "busy", 1)}
	m := testModel(fixedSource(list, nil))
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 10})

	first := loadOnce(t, m)
	if first == nil {
		t.Fatal("first load did not schedule a timer")
	}
	for i := 0; i < 5; i++ {
		_, load := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
		if load == nil {
			t.Fatalf("r press %d did not start a read", i+1)
		}
		_, next := m.Update(load())
		if next == nil {
			t.Fatalf("read after r press %d did not schedule a timer", i+1)
		}
	}

	for gen := uint64(1); gen < m.machines[0].tickGen; gen++ {
		if _, next := m.Update(tickMsg{gen: gen}); next != nil {
			t.Errorf("superseded timer %d started a read", gen)
		}
	}
	if _, next := m.Update(tickMsg{}); next != nil {
		t.Error("a superseded tick started a read")
	}
	if _, load := m.Update(tickMsg{gen: m.machines[0].tickGen}); load == nil {
		t.Error("the current timer did not start a read")
	}
}

func TestKeysMoveSelectionAndScrollTheWindow(t *testing.T) {
	var list []agents.Agent
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		list = append(list, liveAgent(id, "/w/"+id, "busy", 1))
	}
	m := testModel(fixedSource(list, nil))
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 6})
	loadOnce(t, m)
	if got := m.visibleHeight(); got != 2 {
		t.Fatalf("visibleHeight = %d, want 2", got)
	}
	press := func(key rune, text string) {
		t.Helper()
		_, cmd := m.Update(tea.KeyPressMsg{Code: key, Text: text})
		if cmd != nil {
			t.Fatalf("key %q returned a command", text)
		}
	}
	press('j', "j")
	if m.selected != 1 || m.offset != 0 {
		t.Errorf("after j: selected=%d offset=%d, want 1,0", m.selected, m.offset)
	}
	press('j', "j")
	if m.selected != 2 || m.offset != 1 {
		t.Errorf("after j j: selected=%d offset=%d, want 2,1", m.selected, m.offset)
	}
	for i := 0; i < 5; i++ {
		press('j', "j")
	}
	if m.selected != 4 || m.offset != 3 {
		t.Errorf("after many j: selected=%d offset=%d, want 4,3", m.selected, m.offset)
	}
	press('k', "k")
	if m.selected != 3 || m.offset != 3 {
		t.Errorf("after k: selected=%d offset=%d, want 3,3", m.selected, m.offset)
	}
	press('k', "k")
	if m.selected != 2 || m.offset != 2 {
		t.Errorf("after k k: selected=%d offset=%d, want 2,2", m.selected, m.offset)
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if cmd != nil {
		t.Error("up returned a command")
	}
	if m.selected != 1 {
		t.Errorf("after up: selected=%d, want 1", m.selected)
	}
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if cmd != nil {
		t.Error("down returned a command")
	}
	if m.selected != 2 {
		t.Errorf("after down: selected=%d, want 2", m.selected)
	}
}

func TestViewFitsShortWindows(t *testing.T) {
	var list []agents.Agent
	for _, id := range []string{"a", "b", "c", "d"} {
		list = append(list, liveAgent(id, "/home/me/"+id, "busy", 1))
	}
	for _, withNote := range []bool{false, true} {
		for height := 2; height <= 7; height++ {
			var damaged []error
			if withNote {
				damaged = []error{errors.New("note")}
			}
			m := testModel(fixedSource(list, damaged))
			m.Update(tea.WindowSizeMsg{Width: 80, Height: height})
			loadOnce(t, m)
			for i := 0; i < 3; i++ {
				if _, cmd := m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"}); cmd != nil {
					t.Fatalf("j returned a command")
				}
			}
			lines := strings.Split(viewText(m), "\n")
			if len(lines) != height {
				t.Fatalf("height %d with note %v rendered %d lines, want %d:\n%s", height, withNote, len(lines), height, strings.Join(lines, "\n"))
			}
			if lines[len(lines)-1] != keysLine {
				t.Errorf("height %d with note %v last line = %q, want keys", height, withNote, lines[len(lines)-1])
			}

			wantHeader, wantBlank, wantLocal, wantNote := true, true, true, withNote
			switch {
			case height >= 6:
			case height == 5:
				wantBlank = !withNote
			case height == 4:
				wantBlank, wantNote = false, false
			case height == 3:
				wantBlank, wantLocal, wantNote = false, false, false
			case height == 2:
				wantHeader, wantBlank, wantLocal, wantNote = false, false, false, false
			}
			has := func(match func(string) bool) bool {
				for _, line := range lines {
					if match(line) {
						return true
					}
				}
				return false
			}
			checks := []struct {
				name string
				got  bool
				want bool
			}{
				{"header", has(func(s string) bool { return s == "nothing waiting on you" }), wantHeader},
				{"blank", has(func(s string) bool { return s == "" }), wantBlank},
				{"local", has(func(s string) bool { return s == "local" }), wantLocal},
				{"note", has(func(s string) bool { return strings.Contains(s, "damaged registry entry") }), wantNote},
				{"selected", has(func(s string) bool { return strings.Contains(s, "~/d") }), true},
			}
			for _, c := range checks {
				if c.got != c.want {
					t.Errorf("height %d with note %v: %s shown = %v, want %v:\n%s", height, withNote, c.name, c.got, c.want, strings.Join(lines, "\n"))
				}
			}
		}
	}
}

func TestQuitKeys(t *testing.T) {
	m := testModel(fixedSource(nil, nil))
	for _, key := range []tea.KeyPressMsg{
		{Code: 'q', Text: "q"},
		{Code: tea.KeyEscape},
		{Code: 'c', Mod: tea.ModCtrl},
	} {
		_, cmd := m.Update(key)
		if cmd == nil {
			t.Errorf("key %v did not quit", key)
			continue
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Errorf("key %v returned %T, want tea.QuitMsg", key, cmd())
		}
	}
}
