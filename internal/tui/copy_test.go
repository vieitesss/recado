package tui

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/vieitesss/recado/internal/agents"
)

type clipboardStub struct {
	copied    []string
	upstreams []string
	startErr  error
	wait      func() error
	waits     []func() error
	osc52     bool
}

func (c *clipboardStub) copy(text string) (CopyResult, error) {
	c.copied = append(c.copied, text)
	if c.startErr != nil {
		return CopyResult{}, c.startErr
	}
	if len(c.waits) > 0 {
		wait := c.waits[0]
		c.waits = c.waits[1:]
		return CopyResult{Wait: wait}, nil
	}
	return CopyResult{OSC52: c.osc52, Wait: c.wait}, nil
}

func (c *clipboardStub) upstream(id string) (string, error) {
	c.upstreams = append(c.upstreams, id)
	return "recado+upstream://inst-1/" + id, nil
}

func clipboardModel(stub *clipboardStub, source Source, records RecordSource, remotes ...Remote) *Model {
	m := testModelWithRecords(source, records, remotes...)
	m.WithClipboard(stub.copy, stub.upstream)
	return m
}

func TestYInListCopiesSelectedAddressUntilNextKey(t *testing.T) {
	one := liveAgent("one", "/home/me/one", "idle", 2)
	two := liveAgent("two", "/home/me/two", "busy", 1)
	stub := &clipboardStub{}
	m := clipboardModel(stub, fixedSource([]agents.Agent{one, two}, nil), nil)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	loadOnce(t, m)
	m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	selected := m.selected

	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"}); cmd != nil {
		t.Fatalf("y returned a command %T, want none", cmd())
	}
	if len(stub.copied) != 1 || stub.copied[0] != "recado://local/two" {
		t.Fatalf("copied = %q, want the selected address recado://local/two", stub.copied)
	}
	if len(stub.upstreams) != 0 {
		t.Errorf("y looked up upstream: %q", stub.upstreams)
	}
	if m.detail || m.selected != selected {
		t.Errorf("y changed view detail=%v selected=%d, want list selection kept", m.detail, m.selected)
	}
	content := viewText(m)
	if strings.Count(content, "Copied recado://local/two") != 1 {
		t.Errorf("copy line not shown once:\n%s", content)
	}
	if strings.Contains(content, "Copied recado://local/one") {
		t.Errorf("copy line names another address:\n%s", content)
	}

	m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if strings.Contains(viewText(m), "Copied ") || len(m.notes()) != 0 {
		t.Errorf("copy line survived the next key press:\n%s", viewText(m))
	}
}

func TestYInDetailCopiesTheAgentShown(t *testing.T) {
	one := liveAgent("one", "/home/me/one", "idle", 2)
	two := liveAgent("two", "/home/me/two", "busy", 1)
	stub := &clipboardStub{}
	m := clipboardModel(stub, fixedSource([]agents.Agent{one, two}, nil), nil)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	loadOnce(t, m)
	m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !m.detail || m.detailAddress != "recado://local/two" {
		t.Fatalf("detail=%v address=%q, want the second agent", m.detail, m.detailAddress)
	}
	m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if len(stub.copied) != 1 || stub.copied[0] != "recado://local/two" {
		t.Fatalf("copied = %q, want the detail agent recado://local/two", stub.copied)
	}
	if !m.detail || m.detailAddress != "recado://local/two" {
		t.Errorf("y left detail view: detail=%v address=%q", m.detail, m.detailAddress)
	}
	content := viewText(m)
	if !strings.Contains(content, "Copied recado://local/two") {
		t.Errorf("detail missing copy line:\n%s", content)
	}
	if lines := strings.Split(content, "\n"); lines[len(lines)-1] != detailKeysLine {
		t.Errorf("last detail line = %q, want keys %q", lines[len(lines)-1], detailKeysLine)
	}
}

func TestUppercaseYCopiesUpstreamAddress(t *testing.T) {
	one := liveAgent("one", "/home/me/one", "idle", 2)
	two := liveAgent("two", "/home/me/two", "busy", 1)
	for _, key := range []tea.KeyPressMsg{
		{Code: 'Y', Text: "Y"},
		{Code: 'y', Mod: tea.ModShift},
	} {
		t.Run(key.String(), func(t *testing.T) {
			stub := &clipboardStub{}
			m := clipboardModel(stub, fixedSource([]agents.Agent{one, two}, nil), nil)
			m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
			loadOnce(t, m)
			m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			m.Update(key)
			if len(stub.copied) != 1 || stub.copied[0] != "recado+upstream://inst-1/two" {
				t.Fatalf("copied = %q, want upstream address for two", stub.copied)
			}
			if len(stub.upstreams) != 1 || stub.upstreams[0] != "two" {
				t.Errorf("upstream asked for %q, want two", stub.upstreams)
			}
			if !strings.Contains(viewText(m), "Copied recado+upstream://inst-1/two") {
				t.Errorf("view missing upstream copy line:\n%s", viewText(m))
			}
		})
	}
}

func TestYOnOtherMachineAgentCopiesItsAddress(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "idle", 2)
	worker := agentOn("pi", "worker", "/srv/work", "busy", 1)
	worker.LaunchedBy = "recado://local/manager"
	stub := &clipboardStub{}
	m := clipboardModel(stub,
		fixedSource([]agents.Agent{manager}, nil),
		nil,
		Remote{Machine: "pi", Source: fixedSource([]agents.Agent{worker}, nil)},
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	deliver(m, 0, []agents.Agent{manager}, nil)
	deliver(m, 1, []agents.Agent{worker}, nil)
	selectRow(t, m, "worker")

	m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if len(stub.copied) != 1 || stub.copied[0] != "recado://pi/worker" {
		t.Fatalf("copied = %q, want recado://pi/worker", stub.copied)
	}
	if len(stub.upstreams) != 0 {
		t.Errorf("y looked up upstream: %q", stub.upstreams)
	}
}

func TestYOnOtherMachineAgentCopiesNothingAndSaysWhy(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "idle", 2)
	worker := agentOn("pi", "worker", "/srv/work", "busy", 1)
	worker.LaunchedBy = "recado://local/manager"
	stub := &clipboardStub{}
	m := clipboardModel(stub,
		fixedSource([]agents.Agent{manager}, nil),
		nil,
		Remote{Machine: "pi", Source: fixedSource([]agents.Agent{worker}, nil)},
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	deliver(m, 0, []agents.Agent{manager}, nil)
	deliver(m, 1, []agents.Agent{worker}, nil)
	selectRow(t, m, "worker")

	m.Update(tea.KeyPressMsg{Code: 'Y', Text: "Y"})
	if len(stub.copied) != 0 {
		t.Fatalf("Y copied %q for an agent on another Machine", stub.copied)
	}
	if len(stub.upstreams) != 0 {
		t.Errorf("Y looked up upstream for another Machine: %q", stub.upstreams)
	}
	want := "upstream addresses are only for this machine's agents"
	if strings.Count(viewText(m), want) != 1 {
		t.Errorf("view missing %q once:\n%s", want, viewText(m))
	}
	// The refusal is a line until the next key, like Enter's failure.
	m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if strings.Contains(viewText(m), want) {
		t.Errorf("refusal survived the next key press:\n%s", viewText(m))
	}
}

func TestUppercaseYWorksForLocalAgentNestedUnderAnotherMachine(t *testing.T) {
	boss := agentOn("pi", "boss", "/srv/boss", "idle", 2)
	local := liveAgent("local-child", "/home/me/child", "busy", 1)
	local.LaunchedBy = "recado://pi/boss"
	stub := &clipboardStub{}
	m := clipboardModel(stub,
		fixedSource([]agents.Agent{local}, nil),
		nil,
		Remote{Machine: "pi", Source: fixedSource([]agents.Agent{boss}, nil)},
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	deliver(m, 0, []agents.Agent{local}, nil)
	deliver(m, 1, []agents.Agent{boss}, nil)
	selectRow(t, m, "local-child")

	m.Update(tea.KeyPressMsg{Code: 'Y', Text: "Y"})
	if len(stub.copied) != 1 || stub.copied[0] != "recado+upstream://inst-1/local-child" {
		t.Fatalf("copied = %q, want the local agent's upstream address", stub.copied)
	}
	if len(stub.upstreams) != 1 || stub.upstreams[0] != "local-child" {
		t.Errorf("upstream asked for %q, want local-child", stub.upstreams)
	}
}

func TestCopiesGoneAndUnknownAgents(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "idle", 2)
	gone := fullGoneAgent("gone-local", "/home/me/gone")
	records := []LaunchRecord{goneRecord("local", "gone-local", "/home/me/gone")}
	stub := &clipboardStub{}
	m := clipboardModel(stub, fixedSource([]agents.Agent{manager, gone}, nil), func() ([]LaunchRecord, error) {
		return records, nil
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	finishRecords(t, m, loadOnce(t, m))
	selectRow(t, m, "gone-local")

	m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if len(stub.copied) != 1 || stub.copied[0] != "recado://local/gone-local" {
		t.Fatalf("y on gone agent copied %q", stub.copied)
	}
	m.Update(tea.KeyPressMsg{Code: 'Y', Text: "Y"})
	if len(stub.copied) != 2 || stub.copied[1] != "recado+upstream://inst-1/gone-local" {
		t.Fatalf("Y on gone agent copied %q, want its upstream address", stub.copied)
	}

	remoteRec := goneRecord("pi", "unknown-worker", "/srv/worker")
	remoteRec.Caller = "recado://local/manager"
	stub = &clipboardStub{}
	m = clipboardModel(stub, fixedSource([]agents.Agent{manager}, nil), func() ([]LaunchRecord, error) {
		return []LaunchRecord{remoteRec}, nil
	}, Remote{Machine: "pi", Source: fixedSource(nil, nil)})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	m.machines[0].records = []LaunchRecord{remoteRec}
	deliver(m, 0, []agents.Agent{manager}, nil)
	// The remote Machine has never answered, so the record shows as unknown.
	selectRow(t, m, "unknown-worker")
	if row := m.rows[m.selected]; row.State != "unknown" {
		t.Fatalf("row state = %q, want unknown", row.State)
	}
	m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if len(stub.copied) != 1 || stub.copied[0] != "recado://pi/unknown-worker" {
		t.Fatalf("y on unknown agent copied %q", stub.copied)
	}
	m.Update(tea.KeyPressMsg{Code: 'Y', Text: "Y"})
	if len(stub.copied) != 1 {
		t.Fatalf("Y on unknown remote agent copied %q, want nothing", stub.copied)
	}
	if !strings.Contains(viewText(m), "upstream addresses are only for this machine's agents") {
		t.Errorf("unknown remote refusal missing:\n%s", viewText(m))
	}
}

func TestCopyKeysDoNothingWithNothingSelected(t *testing.T) {
	stub := &clipboardStub{}
	m := clipboardModel(stub, fixedSource(nil, nil), nil)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 12})
	loadOnce(t, m)
	for _, key := range []tea.KeyPressMsg{
		{Code: 'y', Text: "y"},
		{Code: 'Y', Text: "Y"},
	} {
		if _, cmd := m.Update(key); cmd != nil {
			t.Errorf("%s on an empty list returned a command", key.String())
		}
	}
	if len(stub.copied) != 0 || len(stub.upstreams) != 0 {
		t.Errorf("empty list copied %q upstream %q", stub.copied, stub.upstreams)
	}
	if len(m.notes()) != 0 {
		t.Errorf("empty list left notes: %v", m.notes())
	}
}

func TestCopyFailureShowsOneCleanLine(t *testing.T) {
	agent := liveAgent("one", "/home/me/one", "idle", 1)
	stub := &clipboardStub{startErr: errors.New("cannot\n\x07copy\x1b[31m")}
	m := clipboardModel(stub, fixedSource([]agents.Agent{agent}, nil), nil)
	m.Update(tea.WindowSizeMsg{Width: 12, Height: 10})
	loadOnce(t, m)
	m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	content := viewText(m)
	lines := strings.Split(content, "\n")
	if len(lines) != 10 {
		t.Fatalf("rendered %d lines, want 10:\n%s", len(lines), content)
	}
	if strings.Contains(content, "\x1b[31m") || strings.Contains(content, "\x07") {
		t.Errorf("copy failure kept control characters: %q", content)
	}
	if !strings.Contains(content, "cannot copy") {
		t.Errorf("copy failure missing or not clipped:\n%s", content)
	}
	if strings.Count(content, "cannot") != 1 {
		t.Errorf("copy failure not on one line:\n%s", content)
	}
	m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if strings.Contains(viewText(m), "cannot") {
		t.Errorf("copy failure survived the next key press:\n%s", viewText(m))
	}
}

func TestCopyReportsFailureAfterTheCommandStarted(t *testing.T) {
	agent := liveAgent("one", "/home/me/one", "idle", 1)
	stub := &clipboardStub{wait: func() error { return errors.New("wl-copy: exit status 1") }}
	m := clipboardModel(stub, fixedSource([]agents.Agent{agent}, nil), nil)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 10})
	loadOnce(t, m)
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if cmd == nil {
		t.Fatal("y returned no wait command for a delayed clipboard failure")
	}
	if !strings.Contains(viewText(m), "Copied recado://local/one") {
		t.Fatalf("copy line missing while waiting:\n%s", viewText(m))
	}
	msg := cmd()
	if _, ok := msg.(copyDoneMsg); !ok {
		t.Fatalf("copy wait returned %T, want copyDoneMsg", msg)
	}
	m.Update(msg)
	if !strings.Contains(viewText(m), "wl-copy: exit status 1") {
		t.Errorf("late copy failure missing:\n%s", viewText(m))
	}
}

func TestCopyLineSurvivesSmallWindows(t *testing.T) {
	for height := 5; height >= 1; height-- {
		t.Run(fmt.Sprintf("height %d", height), func(t *testing.T) {
			agent := liveAgent("a1", "/home/me/a1", "busy", 1)
			stub := &clipboardStub{}
			m := clipboardModel(stub, fixedSource([]agents.Agent{agent}, nil), nil)
			m.Update(tea.WindowSizeMsg{Width: 80, Height: height})
			loadOnce(t, m)
			m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
			content := viewText(m)
			lines := strings.Split(content, "\n")
			if len(lines) != height {
				t.Fatalf("rendered %d lines, want %d:\n%s", len(lines), height, content)
			}
			if !strings.Contains(content, "Copied recado://local/a1") {
				t.Errorf("copy line missing at height %d:\n%s", height, content)
			}
			if height >= 2 && !strings.Contains(content, "~/a1") {
				t.Errorf("selected row missing at height %d:\n%s", height, content)
			}
		})
	}
}

func TestUppercaseYReportsUpstreamLookupFailure(t *testing.T) {
	agent := liveAgent("one", "/home/me/one", "idle", 1)
	stub := &clipboardStub{}
	m := clipboardModel(stub, fixedSource([]agents.Agent{agent}, nil), nil)
	m.WithClipboard(stub.copy, func(string) (string, error) {
		return "", errors.New("installation id: unreadable\nconfig")
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 10})
	loadOnce(t, m)
	m.Update(tea.KeyPressMsg{Code: 'Y', Text: "Y"})
	if len(stub.copied) != 0 {
		t.Errorf("Y copied %q after upstream lookup failed", stub.copied)
	}
	content := viewText(m)
	if !strings.Contains(content, "installation id: unreadable config") || strings.Count(content, "installation id") != 1 {
		t.Errorf("upstream lookup failure missing or not on one line:\n%s", content)
	}
	m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if strings.Contains(viewText(m), "installation id") {
		t.Errorf("upstream lookup failure survived the next key press:\n%s", viewText(m))
	}
}

func TestLateCopyFailureDoesNotOverwriteLaterCopyNotice(t *testing.T) {
	one := liveAgent("one", "/home/me/one", "idle", 2)
	two := liveAgent("two", "/home/me/two", "idle", 1)
	stub := &clipboardStub{waits: []func() error{
		func() error { return errors.New("wl-copy: exit status 1") },
		nil,
	}}
	m := clipboardModel(stub, fixedSource([]agents.Agent{one, two}, nil), nil)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	loadOnce(t, m)
	_, first := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if first == nil {
		t.Fatal("first y returned no wait command")
	}
	firstDone := first()
	m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	if _, second := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"}); second != nil {
		t.Fatalf("second y returned a command %T, want none", second())
	}
	m.Update(firstDone)
	content := viewText(m)
	if !strings.Contains(content, "Copied recado://local/two") {
		t.Errorf("later copy line was overwritten:\n%s", content)
	}
	if strings.Contains(content, "wl-copy: exit status 1") {
		t.Errorf("stale copy failure appeared:\n%s", content)
	}
}

func TestLateCopyFailureDoesNotReappearAfterNextKey(t *testing.T) {
	agent := liveAgent("one", "/home/me/one", "idle", 1)
	stub := &clipboardStub{wait: func() error { return errors.New("wl-copy: exit status 1") }}
	m := clipboardModel(stub, fixedSource([]agents.Agent{agent}, nil), nil)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	loadOnce(t, m)
	_, wait := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if wait == nil {
		t.Fatal("y returned no wait command")
	}
	done := wait()
	m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	m.Update(done)
	content := viewText(m)
	if strings.Contains(content, "wl-copy: exit status 1") || len(m.notes()) != 0 {
		t.Errorf("stale copy failure appeared after the next key:\n%s", content)
	}
}

func TestYOverSSHHandsOSC52ToBubbleTeaClipboard(t *testing.T) {
	agent := liveAgent("one", "/home/me/one", "idle", 1)
	stub := &clipboardStub{osc52: true}
	m := clipboardModel(stub, fixedSource([]agents.Agent{agent}, nil), nil)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	loadOnce(t, m)
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if cmd == nil {
		t.Fatal("y over SSH returned no Bubble Tea clipboard command")
	}
	got := cmd()
	want := tea.SetClipboard("recado://local/one")()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("copy command returned %T %v, want %T %v", got, got, want, want)
	}
	if !strings.Contains(viewText(m), "Copied recado://local/one") {
		t.Errorf("copy line missing:\n%s", viewText(m))
	}
}

func TestKeyLinesNameCopyAndFitEightyColumns(t *testing.T) {
	for name, line := range map[string]string{"list": keysLine, "detail": detailKeysLine} {
		if lipgloss.Width(line) > 80 {
			t.Errorf("%s key line is %d columns, want at most 80: %q", name, lipgloss.Width(line), line)
		}
		for _, want := range []string{"y copy", "Y upstream"} {
			if !strings.Contains(line, want) {
				t.Errorf("%s key line = %q, want %q", name, line, want)
			}
		}
	}
}
