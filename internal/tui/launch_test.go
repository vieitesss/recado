package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/envelope"
)

func launchRecord(host, name, item string) LaunchRecord {
	return LaunchRecord{
		Host:       host,
		Name:       name,
		Stage:      "review",
		Axis:       "quality",
		Item:       item,
		Caller:     "recado://local/manager",
		Report:     "/repo/.agents/reports/" + item + ".md",
		LaunchTime: time.Date(2026, 8, 1, 11, 30, 0, 0, time.UTC),
	}
}

func finishRecords(t *testing.T, m *Model, cmd tea.Cmd) tea.Cmd {
	t.Helper()
	if cmd == nil {
		t.Fatal("load did not schedule a records read")
	}
	msg := cmd()
	if _, ok := msg.(recordsMsg); !ok {
		t.Fatalf("load returned %T, want recordsMsg", msg)
	}
	_, next := m.Update(msg)
	return next
}

func detailTextAfterLoad(t *testing.T, m *Model) string {
	t.Helper()
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	finishRecords(t, m, loadOnce(t, m))
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !m.detail {
		t.Fatal("d did not open the detail view")
	}
	return viewText(m)
}

func TestDetailShowsLocalLaunchRecord(t *testing.T) {
	a := detailAgent(1, nil)
	rec := launchRecord("local", "one", "widget")
	m := testModelWithRecords(
		fixedSource([]agents.Agent{a}, nil),
		func() ([]LaunchRecord, error) { return []LaunchRecord{rec}, nil },
	)
	content := detailTextAfterLoad(t, m)
	wantLines := []string{
		"Stage: review quality",
		"Item: widget",
		"Launched by: recado://local/manager",
		"Report: /repo/.agents/reports/widget.md",
		"Launched: " + envelope.FormatTime(rec.LaunchTime),
	}
	lines := strings.Split(content, "\n")
	last := -1
	for _, want := range wantLines {
		at := -1
		for i, line := range lines {
			if line == want {
				at = i
				break
			}
		}
		if at < 0 {
			t.Errorf("detail missing %q:\n%s", want, content)
			continue
		}
		if at <= last {
			t.Errorf("detail line %q out of order:\n%s", want, content)
		}
		last = at
	}
	lastMessage := strings.Index(content, "Last message text:")
	if lastMessage < 0 || lastMessage > strings.Index(content, "Stage:") {
		t.Errorf("launch fields not after existing lines:\n%s", content)
	}
}

func TestDetailShowsRemoteLaunchRecord(t *testing.T) {
	remoteAgent := agentOn("pi", "worker", "/srv/worker", "busy", 1)
	rec := launchRecord("pi", "worker", "remote-widget")
	m := testModelWithRecords(
		fixedSource(nil, nil),
		func() ([]LaunchRecord, error) { return []LaunchRecord{rec}, nil },
		Remote{Machine: "pi", Source: fixedSource([]agents.Agent{remoteAgent}, nil)},
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	_, records := m.Update(m.load(0)())
	finishRecords(t, m, records)
	m.Update(m.load(1)())
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !m.detail {
		t.Fatal("d did not open the detail view")
	}
	content := viewText(m)
	for _, want := range []string{
		"Address: recado://pi/worker",
		"Stage: review quality",
		"Item: remote-widget",
		"Report: /repo/.agents/reports/remote-widget.md",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("detail missing %q:\n%s", want, content)
		}
	}
}

func TestDetailMatchesRecordsByAddressNotName(t *testing.T) {
	local := liveAgent("same", "/home/me/local", "idle", 1)
	local.Name = "same"
	remote := agentOn("pi", "same", "/srv/same", "idle", 1)
	localRec := launchRecord("local", "same", "local-widget")
	remoteRec := launchRecord("pi", "same", "remote-widget")
	m := testModelWithRecords(
		fixedSource([]agents.Agent{local}, nil),
		func() ([]LaunchRecord, error) { return []LaunchRecord{localRec, remoteRec}, nil },
		Remote{Machine: "pi", Source: fixedSource([]agents.Agent{remote}, nil)},
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	_, records := m.Update(m.load(0)())
	finishRecords(t, m, records)
	m.Update(m.load(1)())

	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	localContent := viewText(m)
	if !strings.Contains(localContent, "Address: recado://local/same") || !strings.Contains(localContent, "Item: local-widget") {
		t.Errorf("local detail did not show the local record:\n%s", localContent)
	}
	if strings.Contains(localContent, "remote-widget") {
		t.Errorf("local detail showed the remote record:\n%s", localContent)
	}

	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	remoteContent := viewText(m)
	if !strings.Contains(remoteContent, "Address: recado://pi/same") || !strings.Contains(remoteContent, "Item: remote-widget") {
		t.Errorf("remote detail did not show the remote record:\n%s", remoteContent)
	}
	if strings.Contains(remoteContent, "local-widget") {
		t.Errorf("remote detail showed the local record:\n%s", remoteContent)
	}
}

func TestDetailWithoutRecordOmitsLaunchLines(t *testing.T) {
	a := detailAgent(1, nil)
	other := launchRecord("local", "someone-else", "widget")
	m := testModelWithRecords(
		fixedSource([]agents.Agent{a}, nil),
		func() ([]LaunchRecord, error) { return []LaunchRecord{other}, nil },
	)
	content := detailTextAfterLoad(t, m)
	for _, line := range []string{"Stage:", "Item:", "Launched by:", "Report:", "Launched:"} {
		if strings.Contains(content, line) {
			t.Errorf("detail for an agent without a record has %q:\n%s", line, content)
		}
	}
}

func TestDetailShowsDashForEmptyLaunchRecordValues(t *testing.T) {
	a := detailAgent(1, nil)
	rec := LaunchRecord{Host: "local", Name: "one"}
	m := testModelWithRecords(
		fixedSource([]agents.Agent{a}, nil),
		func() ([]LaunchRecord, error) { return []LaunchRecord{rec}, nil },
	)
	content := detailTextAfterLoad(t, m)
	for _, want := range []string{
		"Stage: -",
		"Item: -",
		"Launched by: -",
		"Report: -",
		"Launched: -",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("detail missing %q:\n%s", want, content)
		}
	}
}

func TestUnreadableLaunchRecordsKeepTheListAndAddOneNote(t *testing.T) {
	a := liveAgent("one", "/home/me/dotfiles", "idle", 1)
	m := testModelWithRecords(
		fixedSource([]agents.Agent{a}, nil),
		func() ([]LaunchRecord, error) { return nil, errors.New("cannot read\nrecords") },
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 14})
	finishRecords(t, m, loadOnce(t, m))
	content := viewText(m)
	if !strings.Contains(content, "~/dotfiles") {
		t.Errorf("list emptied when launch records failed:\n%s", content)
	}
	if !strings.Contains(content, "launch records unreadable: cannot read records") {
		t.Errorf("view missing unreadable records note:\n%s", content)
	}
	if got := strings.Count(content, "launch records"); got != 1 {
		t.Errorf("launch records note appears %d times, want one line:\n%s", got, content)
	}
}

func TestLaunchRecordAppearsAndDisappearsOnRefresh(t *testing.T) {
	a := detailAgent(1, nil)
	var current []LaunchRecord
	m := testModelWithRecords(
		fixedSource([]agents.Agent{a}, nil),
		func() ([]LaunchRecord, error) { return current, nil },
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	finishRecords(t, m, loadOnce(t, m))
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if strings.Contains(viewText(m), "Stage:") {
		t.Fatalf("detail showed launch lines before any record:\n%s", viewText(m))
	}

	current = []LaunchRecord{launchRecord("local", "one", "widget")}
	_, load := m.Update(tickMsg{machine: 0, gen: m.machines[0].tickGen})
	if load == nil {
		t.Fatal("a tick stopped refreshing while detail was open")
	}
	_, records := m.Update(load())
	if finishRecords(t, m, records) == nil {
		t.Fatal("refresh did not schedule the next tick")
	}
	if content := viewText(m); !strings.Contains(content, "Item: widget") || !strings.Contains(content, "Stage: review quality") {
		t.Errorf("detail did not pick up the new record:\n%s", content)
	}

	current = nil
	_, load = m.Update(tickMsg{machine: 0, gen: m.machines[0].tickGen})
	if load == nil {
		t.Fatal("a tick stopped refreshing after the record changed")
	}
	_, records = m.Update(load())
	if finishRecords(t, m, records) == nil {
		t.Fatal("refresh after the record disappeared did not schedule the next tick")
	}
	if content := viewText(m); strings.Contains(content, "Stage:") || strings.Contains(content, "Item:") {
		t.Errorf("detail kept the removed record:\n%s", content)
	}
}

func TestLaunchRecordValuesAreCleanedLikeOtherDetailLines(t *testing.T) {
	a := detailAgent(1, nil)
	rec := LaunchRecord{
		Host:       "local",
		Name:       "one",
		Stage:      "build\nSTAGE_FAKE",
		Axis:       "\x1b[31mfast",
		Item:       "wi\x1b[31mdget\nITEM_FAKE",
		Caller:     "recado://local/\x1b[31mmanager",
		Report:     "/tmp/re\nport",
		LaunchTime: time.Date(2026, 8, 1, 11, 30, 0, 0, time.UTC),
	}
	m := testModelWithRecords(
		fixedSource([]agents.Agent{a}, nil),
		func() ([]LaunchRecord, error) { return []LaunchRecord{rec}, nil },
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	finishRecords(t, m, loadOnce(t, m))
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	content := viewText(m)
	if strings.Contains(content, "\x1b") {
		t.Errorf("detail carries a raw escape character:\n%q", content)
	}
	lines := strings.Split(content, "\n")
	if len(lines) != 20 {
		t.Errorf("detail rendered %d lines, want 20:\n%s", len(lines), content)
	}
	for _, line := range lines {
		if line == "STAGE_FAKE" || line == "ITEM_FAKE" || line == "FAKE" {
			t.Errorf("control character in a value made a new line %q:\n%s", line, content)
		}
	}
	for _, want := range []string{
		"Stage: build STAGE_FAKE [31mfast",
		"Item: wi[31mdget ITEM_FAKE",
		"Launched by: recado://local/[31mmanager",
		"Report: /tmp/re port",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("detail missing cleaned value %q:\n%s", want, content)
		}
	}
}
