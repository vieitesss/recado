package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/machine"
)

// goneRecord returns an open launch record for name on host with a known
// directory and the standard launch facts.
func goneRecord(host, name, dir string) LaunchRecord {
	rec := launchRecord(host, name, "widget")
	rec.CWD = dir
	return rec
}

// fullGoneAgent is a registered agent that is no longer live.
func fullGoneAgent(id, dir string) agents.Agent {
	a := liveAgent(id, dir, "", 2)
	a.Live = false
	a.StateTS = ""
	return a
}

func TestGoneRowForOpenRecordListedNotLive(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "idle", 1)
	sub := fullGoneAgent("sub", "/home/me/sub")
	var asked []bool
	source := func(withGone bool) ([]agents.Agent, []error, error) {
		asked = append(asked, withGone)
		if withGone {
			return []agents.Agent{manager, sub}, nil, nil
		}
		return []agents.Agent{manager}, nil, nil
	}
	rec := goneRecord("local", "sub", "/home/me/sub")
	m := testModelWithRecords(source, func() ([]LaunchRecord, error) { return []LaunchRecord{rec}, nil })
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	finishRecords(t, m, loadOnce(t, m))

	if len(asked) != 1 || asked[0] {
		t.Fatalf("first screen asked for gone agents: %v", asked)
	}
	if len(m.rows) != 1 || m.rows[0].ID != "manager" {
		t.Fatalf("rows after first screen = %+v, want only manager", m.rows)
	}

	_, load := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	if load == nil {
		t.Fatal("r did not start a refresh")
	}
	_, next := m.Update(load())
	if len(asked) < 2 || !asked[len(asked)-1] {
		t.Errorf("refresh with an unmatched open record asked withGone = %v, want true", asked)
	}
	finishRecords(t, m, next)

	r := rowByID(t, m.rows, "sub")
	if r.State != "gone" || r.Age != "-" || r.Waiting || r.Subagent || r.Depth != 1 || r.Dir != "~/sub" {
		t.Errorf("gone row = %+v, want nested gone row with age - and not waiting", r)
	}
	if got := rowByID(t, m.rows, "manager"); !got.Waiting || got.State != "WAITING" {
		t.Errorf("idle creator of gone Subagent = %+v, want WAITING (not busy)", got)
	}
	if got := WaitingCount(m.rows); got != 1 {
		t.Errorf("WaitingCount = %d, want 1 (only the idle creator)", got)
	}
}

func TestUnknownRowUntilMachineAnswers(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "idle", 1)
	rec := goneRecord("pi", "worker", "/srv/worker")
	rec.Caller = "recado://local/manager"
	m := testModelWithRecords(
		fixedSource([]agents.Agent{manager}, nil),
		func() ([]LaunchRecord, error) { return []LaunchRecord{rec}, nil },
		Remote{Machine: "pi", Source: fixedSource(nil, nil)},
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	_, records := m.Update(m.load(0)())
	finishRecords(t, m, records)

	r := rowByID(t, m.rows, "worker")
	if r.Address != "recado://pi/worker" || r.State != "unknown" || r.Dir != "/srv/worker" ||
		r.Harness != "-" || r.Model != "-" || r.Age != "-" || r.Waiting || r.Depth != 1 || r.Group != 0 {
		t.Errorf("unknown row = %+v, want unknown nested under manager with record directory", r)
	}
	if got := rowByID(t, m.rows, "manager"); !got.Waiting || got.State != "WAITING" {
		t.Errorf("idle creator of unknown Subagent = %+v, want WAITING (not busy)", got)
	}
	if got := WaitingCount(m.rows); got != 1 {
		t.Errorf("WaitingCount = %d, want 1 (only the idle creator)", got)
	}

	// Once the machine answers, its listing decides.
	deliver(m, 1, []agents.Agent{}, nil)
	if hasRow(m.rows, "worker") {
		t.Errorf("unknown row stayed after the machine answered without it: %+v", m.rows)
	}
	live := agentOn("pi", "worker", "/srv/worker", "busy", 1)
	live.LaunchedBy = "recado://local/manager"
	deliver(m, 1, []agents.Agent{live}, nil)
	if r := rowByID(t, m.rows, "worker"); r.State != "busy" || r.Waiting || r.Depth != 1 {
		t.Errorf("answered row = %+v, want live busy row from the listing", r)
	}
}

func TestNoRowForNeverRegisteredUnconfiguredOrClosedGone(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "busy", 1)
	real := fullGoneAgent("real", "/home/me/real")
	orphan := fullGoneAgent("orphan", "/home/me/orphan") // gone, no open record
	records := []LaunchRecord{
		goneRecord("local", "ghost", "/home/me/ghost"),   // never registered
		goneRecord("far", "elsewhere", "/srv/elsewhere"), // machine not configured
		goneRecord("local", "real", "/home/me/real"),
	}
	source := func(withGone bool) ([]agents.Agent, []error, error) {
		if withGone {
			return []agents.Agent{manager, real, orphan}, nil, nil
		}
		return []agents.Agent{manager}, nil, nil
	}
	m := testModelWithRecords(source, func() ([]LaunchRecord, error) { return records, nil })
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	finishRecords(t, m, loadOnce(t, m))

	_, load := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	_, next := m.Update(load())
	finishRecords(t, m, next)

	for _, id := range []string{"ghost", "elsewhere", "orphan"} {
		if hasRow(m.rows, id) {
			t.Errorf("row %q shown, but it should not be: %+v", id, m.rows)
		}
	}
	if !hasRow(m.rows, "real") {
		t.Errorf("gone registered agent with an open record is missing: %+v", m.rows)
	}
}

func TestGoneCreatorAndTopLevelMark(t *testing.T) {
	reg := liveAgent("reg", "/w/reg", "busy", 1)
	caller := liveAgent("caller", "/w/caller", "busy", 1)
	fromRegistry := fullGoneAgent("from-registry", "/w/fr")
	fromRegistry.LaunchedBy = "recado://local/reg"
	fromCaller := fullGoneAgent("from-caller", "/w/fc")
	fromUpstream := fullGoneAgent("from-upstream", "/w/fu")
	orphan := fullGoneAgent("orphan-gone", "/w/orphan")
	records := []LaunchRecord{
		goneRecord("local", "from-registry", "/w/fr"),
		goneRecord("local", "from-caller", "/w/fc"),
		goneRecord("local", "from-upstream", "/w/fu"),
		goneRecord("local", "orphan-gone", "/w/orphan"),
	}
	records[0].Caller = "recado://local/caller" // registry's wins
	records[1].Caller = "recado://local/caller"
	records[2].Caller = "recado+upstream://self-id/caller"
	records[3].Caller = "recado://local/absent"

	m := testModelWithRecords(
		fixedSource([]agents.Agent{reg, caller}, nil),
		func() ([]LaunchRecord, error) { return records, nil },
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	finishRecords(t, m, loadOnce(t, m))
	m.Update(loadMsg{machine: 0, list: []agents.Agent{
		reg, caller, fromRegistry, fromCaller, fromUpstream, orphan,
	}})

	for id, wantDepth := range map[string]int{
		"from-registry": 1,
		"from-caller":   1,
		"from-upstream": 1,
	} {
		r := rowByID(t, m.rows, id)
		if r.Depth != wantDepth || r.State != "gone" || r.Subagent {
			t.Errorf("%s = %+v, want nested gone under its creator", id, r)
		}
	}
	// Check the actual parent ordering: creator comes before nested children.
	indexOf := func(id string) int {
		for i, r := range m.rows {
			if r.ID == id {
				return i
			}
		}
		return -1
	}
	if indexOf("reg") > indexOf("from-registry") {
		t.Errorf("from-registry not nested under reg: %v", rowIDs(m.rows))
	}
	if indexOf("caller") > indexOf("from-caller") || indexOf("caller") > indexOf("from-upstream") {
		t.Errorf("record caller did not nest rows: %v", rowIDs(m.rows))
	}
	if r := rowByID(t, m.rows, "orphan-gone"); r.Depth != 0 || !r.Subagent {
		t.Errorf("orphan gone row = %+v, want top level marked subagent", r)
	}
}

func TestUnknownTopLevelBelongsToItsMachine(t *testing.T) {
	rec := goneRecord("pi", "worker", "/srv/worker")
	rec.Caller = "recado://local/absent"
	m := testModelWithRecords(
		fixedSource([]agents.Agent{liveAgent("manager", "/w/m", "busy", 1)}, nil),
		func() ([]LaunchRecord, error) { return []LaunchRecord{rec}, nil },
		Remote{Machine: "pi", Source: fixedSource(nil, nil)},
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	_, records := m.Update(m.load(0)())
	finishRecords(t, m, records)

	r := rowByID(t, m.rows, "worker")
	if r.Depth != 0 || !r.Subagent || r.Group != 1 || r.Machine != "" || r.Address != "recado://pi/worker" {
		t.Errorf("unknown orphan = %+v, want top level of pi marked subagent", r)
	}
	if line := RenderRows([]Row{r}, 100)[0]; !strings.HasSuffix(line, "subagent") {
		t.Errorf("line = %q, want subagent mark", line)
	}
}

func TestGoneAndUnknownComeAfterLiveSiblings(t *testing.T) {
	parent := liveAgent("parent", "/w/parent", "busy", 1)
	liveZ := liveAgent("live-z", "/w/zzz-b", "busy", 1)
	liveZ.LaunchedBy = "recado://local/parent"
	liveA := liveAgent("live-a", "/w/zzz-a", "busy", 1)
	liveA.LaunchedBy = "recado://local/parent"
	gone := fullGoneAgent("gone-a", "/w/aaa")
	gone.State = "gone"
	gone.LaunchedBy = "recado://local/parent"
	unknown := fullGoneAgent("unknown-a", "/w/aab")
	unknown.State = "unknown"
	unknown.LaunchedBy = "recado://local/parent"

	rows := BuildRows(localGroup([]agents.Agent{parent, gone, unknown, liveZ, liveA}), testNow, "/w")
	want := []string{"parent", "live-a", "live-z", "gone-a", "unknown-a"}
	if len(rows) != len(want) {
		t.Fatalf("rows = %v, want %v", rowIDs(rows), want)
	}
	for i, id := range want {
		if rows[i].ID != id {
			t.Errorf("rows = %v, want %v", rowIDs(rows), want)
			break
		}
	}
}

func TestDetailShowsGoneAndUnknownRowsAndTheirLaunchLines(t *testing.T) {
	t.Run("gone", func(t *testing.T) {
		manager := liveAgent("manager", "/home/me/work", "busy", 1)
		sub := fullGoneAgent("sub", "/home/me/sub")
		sub.Name = "sub-name"
		sub.Started = ago(45)
		rec := goneRecord("local", "sub", "/home/me/from-record")
		rec.Caller = "recado://local/manager"
		m := testModelWithRecords(
			fixedSource([]agents.Agent{manager, sub}, nil),
			func() ([]LaunchRecord, error) { return []LaunchRecord{rec}, nil },
		)
		m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
		finishRecords(t, m, loadOnce(t, m))
		// The listing contains a non-live entry only when fetched with gone.
		m.Update(loadMsg{machine: 0, list: []agents.Agent{manager, sub}})
		selectRow(t, m, "sub")
		m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
		content := viewText(m)
		for _, want := range []string{
			"Name: sub-name",
			"Address: recado://local/sub",
			"Directory: ~/sub",
			"Started: " + ago(45),
			"Unread: -",
			"Last message from: -",
			"Last message age: -",
			"Last message text: -",
			"Stage: review quality",
			"Item: widget",
			"Launched by: recado://local/manager",
			"Report: /repo/.agents/reports/widget.md",
		} {
			if !strings.Contains(content, want) {
				t.Errorf("gone detail missing %q:\n%s", want, content)
			}
		}
	})

	t.Run("unknown", func(t *testing.T) {
		rec := goneRecord("pi", "worker", "/srv/worker")
		rec.Caller = "recado://local/manager"
		rec.Item = "remote-widget"
		m := testModelWithRecords(
			fixedSource([]agents.Agent{liveAgent("manager", "/w/m", "busy", 1)}, nil),
			func() ([]LaunchRecord, error) { return []LaunchRecord{rec}, nil },
			Remote{Machine: "pi", Source: fixedSource(nil, nil)},
		)
		m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
		_, records := m.Update(m.load(0)())
		finishRecords(t, m, records)
		selectRow(t, m, "worker")
		m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
		content := viewText(m)
		for _, want := range []string{
			"Name: worker",
			"Address: recado://pi/worker",
			"Directory: /srv/worker",
			"Started: -",
			"Unread: -",
			"Last message from: -",
			"Last message age: -",
			"Last message text: -",
			"Item: remote-widget",
			"Launched by: recado://local/manager",
		} {
			if !strings.Contains(content, want) {
				t.Errorf("unknown detail missing %q:\n%s", want, content)
			}
		}
	})
}

func TestClosingRemovesGoneRowAndOpenDetailSaysNoLongerListed(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "busy", 1)
	sub := fullGoneAgent("sub", "/home/me/sub")
	var records []LaunchRecord
	source := func(withGone bool) ([]agents.Agent, []error, error) {
		if withGone {
			return []agents.Agent{manager, sub}, nil, nil
		}
		return []agents.Agent{manager}, nil, nil
	}
	m := testModelWithRecords(source, func() ([]LaunchRecord, error) { return records, nil })
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	finishRecords(t, m, loadOnce(t, m))
	records = []LaunchRecord{goneRecord("local", "sub", "/home/me/sub")}
	// The first refresh reloads records; the next one, with the record known,
	// asks for gone agents.
	_, load := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	_, next := m.Update(load())
	finishRecords(t, m, next)
	_, load = m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	_, next = m.Update(load())
	finishRecords(t, m, next)
	selectRow(t, m, "sub")
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !m.detail || !strings.Contains(viewText(m), "Item: widget") {
		t.Fatalf("detail did not open on gone row:\n%s", viewText(m))
	}

	records = nil
	_, load = m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	_, next = m.Update(load())
	finishRecords(t, m, next)
	if hasRow(m.rows, "sub") {
		t.Errorf("closed Subagent stayed as a row: %+v", m.rows)
	}
	if !m.detail {
		t.Fatal("closing the Subagent closed the detail view")
	}
	content := viewText(m)
	if !strings.Contains(content, "agent no longer listed") || !strings.Contains(content, "recado://local/sub") {
		t.Errorf("open detail does not say the agent is no longer listed:\n%s", content)
	}
}

func TestClosingUnknownRemovesRowAndOpenDetailSaysNoLongerListed(t *testing.T) {
	var records []LaunchRecord
	rec := goneRecord("pi", "worker", "/srv/worker")
	rec.Caller = "recado://local/manager"
	records = []LaunchRecord{rec}
	manager := liveAgent("manager", "/w/m", "busy", 1)
	m := testModelWithRecords(
		fixedSource([]agents.Agent{manager}, nil),
		func() ([]LaunchRecord, error) { return records, nil },
		Remote{Machine: "pi", Source: fixedSource(nil, nil)},
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	_, next := m.Update(m.load(0)())
	finishRecords(t, m, next)
	selectRow(t, m, "worker")
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !m.detail || !strings.Contains(viewText(m), "Directory: /srv/worker") {
		t.Fatalf("detail did not open on unknown row:\n%s", viewText(m))
	}
	records = nil
	_, next = m.Update(m.load(0)())
	finishRecords(t, m, next)
	if hasRow(m.rows, "worker") {
		t.Errorf("closed unknown Subagent stayed as a row: %+v", m.rows)
	}
	content := viewText(m)
	if !strings.Contains(content, "agent no longer listed") || !strings.Contains(content, "recado://pi/worker") {
		t.Errorf("open detail does not say the unknown agent is no longer listed:\n%s", content)
	}
}

func TestRefreshAsksGoneOnlyWhenOpenRecordHasNoLiveAgent(t *testing.T) {
	live := liveAgent("one", "/w/one", "busy", 1)
	var asked []bool
	listed := []agents.Agent{live}
	source := func(withGone bool) ([]agents.Agent, []error, error) {
		asked = append(asked, withGone)
		return listed, nil, nil
	}
	records := []LaunchRecord{goneRecord("local", "one", "/w/one")}
	m := testModelWithRecords(source, func() ([]LaunchRecord, error) { return records, nil })
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	finishRecords(t, m, loadOnce(t, m))

	// The record matches the live agent: refresh lists live agents only.
	_, load := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	_, next := m.Update(load())
	finishRecords(t, m, next)
	if len(asked) < 2 || asked[len(asked)-1] {
		t.Errorf("refresh asked withGone = %v, want false while the record matches a live agent", asked)
	}

	// The live agent ends while the record stays open: the live-only refresh
	// asks at once for gone agents instead of waiting for the next refresh.
	listed = nil
	_, load = m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	_, next = m.Update(load())
	runCommands(t, m, next)
	if len(asked) < 4 || asked[2] || !asked[3] {
		t.Errorf("after the live agent ended asked withGone = %v, want false then true at once", asked)
	}
	if asked[0] {
		t.Errorf("first screen asked withGone = true, want false: %v", asked)
	}
}

func TestEndingLiveSubagentKeepsSelectedRowUntilGoneAnswer(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "idle", 1)
	sub := liveAgent("sub", "/home/me/sub", "busy", 1)
	sub.LaunchedBy = "recado://local/manager"
	gone := fullGoneAgent("sub", "/home/me/sub")
	gone.LaunchedBy = "recado://local/manager"
	rec := goneRecord("local", "sub", "/home/me/sub")
	rec.Caller = "recado://local/manager"
	records := []LaunchRecord{rec}
	current := []agents.Agent{manager, sub}
	var asked []bool
	source := func(withGone bool) ([]agents.Agent, []error, error) {
		asked = append(asked, withGone)
		if withGone {
			return []agents.Agent{manager, gone}, nil, nil
		}
		return current, nil, nil
	}
	m := testModelWithRecords(source, func() ([]LaunchRecord, error) { return records, nil })
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	finishRecords(t, m, loadOnce(t, m))
	selectRow(t, m, "sub")

	current = []agents.Agent{manager}
	_, load := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	_, next := m.Update(load())

	if r := rowByID(t, m.rows, "sub"); r.State != "busy" || r.Dir != "~/sub" {
		t.Errorf("row while the gone answer is pending = %+v, want it as it was (busy, ~/sub)", r)
	}
	if m.rows[m.selected].ID != "sub" {
		t.Errorf("selection = %q, want sub kept while the gone answer is pending", m.rows[m.selected].ID)
	}
	if !m.machines[0].refreshing {
		t.Error("model did not ask the machine at once for gone agents")
	}
	if _, extra := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"}); extra != nil {
		t.Error("r started another read while the gone read was in flight")
	}
	if _, extra := m.Update(tickMsg{machine: 0, gen: m.machines[0].tickGen}); extra != nil {
		t.Error("a tick started another read while the gone read was in flight")
	}

	runCommands(t, m, next)
	if r := rowByID(t, m.rows, "sub"); r.State != "gone" || r.Age != "-" {
		t.Errorf("row after the gone answer = %+v, want gone with age -", r)
	}
	if m.rows[m.selected].ID != "sub" {
		t.Errorf("selection = %q, want sub kept through the whole change", m.rows[m.selected].ID)
	}
	if len(asked) < 3 || asked[1] || !asked[2] {
		t.Errorf("asked withGone = %v, want initial false, death false, then true at once", asked)
	}
}

func TestEndingLiveSubagentKeepsOpenDetail(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "idle", 1)
	sub := liveAgent("sub", "/home/me/sub", "busy", 1)
	sub.Name = "sub-name"
	sub.LaunchedBy = "recado://local/manager"
	gone := fullGoneAgent("sub", "/home/me/sub")
	gone.Name = "sub-name"
	gone.LaunchedBy = "recado://local/manager"
	rec := goneRecord("local", "sub", "/home/me/sub")
	rec.Caller = "recado://local/manager"
	records := []LaunchRecord{rec}
	current := []agents.Agent{manager, sub}
	source := func(withGone bool) ([]agents.Agent, []error, error) {
		if withGone {
			return []agents.Agent{manager, gone}, nil, nil
		}
		return current, nil, nil
	}
	m := testModelWithRecords(source, func() ([]LaunchRecord, error) { return records, nil })
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	finishRecords(t, m, loadOnce(t, m))
	selectRow(t, m, "sub")
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !m.detail {
		t.Fatal("d did not open detail")
	}

	current = []agents.Agent{manager}
	_, load := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	_, next := m.Update(load())
	content := viewText(m)
	if !m.detail || m.detailAddress != "recado://local/sub" {
		t.Errorf("detail = %v on %q, want it kept on sub while the gone answer is pending", m.detail, m.detailAddress)
	}
	if strings.Contains(content, "agent no longer listed") || !strings.Contains(content, "Name: sub-name") {
		t.Errorf("detail while the gone answer is pending lost its agent:\n%s", content)
	}

	runCommands(t, m, next)
	content = viewText(m)
	if !m.detail || m.detailAddress != "recado://local/sub" {
		t.Errorf("detail = %v on %q, want it kept on the gone agent", m.detail, m.detailAddress)
	}
	if strings.Contains(content, "agent no longer listed") || !strings.Contains(content, "Name: sub-name") || !strings.Contains(content, "Stage: review quality") {
		t.Errorf("detail after the gone answer lost its agent:\n%s", content)
	}
	if r := rowByID(t, m.rows, "sub"); r.State != "gone" {
		t.Errorf("row = %+v, want gone", r)
	}
}

func TestEndingLiveSubagentOnAnotherMachineKeepsRow(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "busy", 1)
	worker := agentOn("pi", "worker", "/srv/worker", "busy", 1)
	worker.LaunchedBy = "recado://local/manager"
	gone := worker
	gone.Live = false
	gone.StateTS = ""
	rec := goneRecord("pi", "worker", "/srv/worker")
	rec.Caller = "recado://local/manager"
	records := []LaunchRecord{rec}
	remoteList := []agents.Agent{worker}
	var asked []bool
	remote := func(withGone bool) ([]agents.Agent, []error, error) {
		asked = append(asked, withGone)
		if withGone {
			return []agents.Agent{gone}, nil, nil
		}
		return remoteList, nil, nil
	}
	m := testModelWithRecords(
		func(bool) ([]agents.Agent, []error, error) { return []agents.Agent{manager}, nil, nil },
		func() ([]LaunchRecord, error) { return records, nil },
		Remote{Machine: "pi", Source: remote},
	)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	_, recordsCmd := m.Update(m.load(0)())
	finishRecords(t, m, recordsCmd)
	deliver(m, 1, []agents.Agent{worker}, nil)
	selectRow(t, m, "worker")

	remoteList = nil
	_, load := m.Update(tickMsg{machine: 1, gen: m.machines[1].tickGen})
	if load == nil {
		t.Fatal("remote timer did not start a refresh")
	}
	_, next := m.Update(load())
	if r := rowByID(t, m.rows, "worker"); r.State != "busy" || r.Group != 0 || r.Machine != "pi" || r.Depth != 1 {
		t.Errorf("remote row while the gone answer is pending = %+v, want it as it was under manager on pi", r)
	}
	if m.rows[m.selected].ID != "worker" {
		t.Errorf("selection = %q, want worker kept while the gone answer is pending", m.rows[m.selected].ID)
	}
	if !m.machines[1].refreshing {
		t.Error("view did not ask the other machine at once for gone agents")
	}

	runCommands(t, m, next)
	if r := rowByID(t, m.rows, "worker"); r.State != "gone" || r.Group != 0 || r.Machine != "pi" || r.Depth != 1 || r.Age != "-" {
		t.Errorf("remote row after the gone answer = %+v, want gone under manager on pi", r)
	}
	if m.rows[m.selected].ID != "worker" {
		t.Errorf("selection = %q, want worker kept on the gone row", m.rows[m.selected].ID)
	}
	if len(asked) < 2 || asked[0] || !asked[1] {
		t.Errorf("remote asked withGone = %v, want false then true at once", asked)
	}
}

func TestSecondListingFailsThenWorks(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "busy", 1)
	sub := liveAgent("sub", "/home/me/sub", "busy", 1)
	sub.LaunchedBy = "recado://local/manager"
	gone := fullGoneAgent("sub", "/home/me/sub")
	gone.LaunchedBy = "recado://local/manager"
	rec := goneRecord("local", "sub", "/home/me/sub")
	rec.Caller = "recado://local/manager"
	records := []LaunchRecord{rec}
	current := []agents.Agent{manager, sub}
	failGone := false
	var asked []bool
	source := func(withGone bool) ([]agents.Agent, []error, error) {
		asked = append(asked, withGone)
		if withGone {
			if failGone {
				return nil, nil, errors.New("machine did not answer")
			}
			return []agents.Agent{manager, gone}, nil, nil
		}
		return current, nil, nil
	}
	m := testModelWithRecords(source, func() ([]LaunchRecord, error) { return records, nil })
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	finishRecords(t, m, loadOnce(t, m))
	selectRow(t, m, "sub")

	current = []agents.Agent{manager}
	_, load := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	_, next := m.Update(load())
	if r := rowByID(t, m.rows, "sub"); r.State != "busy" {
		t.Errorf("row while the gone answer is pending = %+v, want busy", r)
	}
	failGone = true
	runCommands(t, m, next)
	if r := rowByID(t, m.rows, "sub"); r.State != "busy" || m.rows[m.selected].ID != "sub" {
		t.Errorf("row after the failed gone answer = %+v, selection %q, want the row and selection kept", r, m.rows[m.selected].ID)
	}
	if m.machines[0].err == nil || m.machines[0].refreshing {
		t.Errorf("after failed read: err=%v refreshing=%v, want error and read finished", m.machines[0].err, m.machines[0].refreshing)
	}

	failGone = false
	_, load = m.Update(tickMsg{machine: 0, gen: m.machines[0].tickGen})
	if load == nil {
		t.Fatal("refresh after the failed read did not start")
	}
	_, _ = m.Update(load())
	if m.machines[0].err != nil {
		t.Error("successful read left the machine error set")
	}
	if r := rowByID(t, m.rows, "sub"); r.State != "gone" || m.rows[m.selected].ID != "sub" {
		t.Errorf("row after the working gone answer = %+v, selection %q, want gone and still selected", r, m.rows[m.selected].ID)
	}
	if !asked[len(asked)-1] {
		t.Errorf("retry asked withGone = %v, want true", asked)
	}
}

func TestRecordRemovedAsLiveSubagentEndsRemovesRow(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "busy", 1)
	sub := liveAgent("sub", "/home/me/sub", "busy", 1)
	sub.LaunchedBy = "recado://local/manager"
	gone := fullGoneAgent("sub", "/home/me/sub")
	gone.LaunchedBy = "recado://local/manager"
	rec := goneRecord("local", "sub", "/home/me/sub")
	rec.Caller = "recado://local/manager"
	records := []LaunchRecord{rec}
	current := []agents.Agent{manager, sub}
	source := func(withGone bool) ([]agents.Agent, []error, error) {
		if withGone {
			return []agents.Agent{manager, gone}, nil, nil
		}
		return current, nil, nil
	}
	m := testModelWithRecords(source, func() ([]LaunchRecord, error) {
		out := records
		return out, nil
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	finishRecords(t, m, loadOnce(t, m))
	selectRow(t, m, "sub")
	m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})

	current = []agents.Agent{manager}
	records = nil
	_, load := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	_, next := m.Update(load())
	if !hasRow(m.rows, "sub") {
		t.Fatalf("row vanished before the gone answer: %+v", m.rows)
	}
	runCommands(t, m, next)
	if hasRow(m.rows, "sub") {
		t.Errorf("row stayed after its record was removed: %+v", m.rows)
	}
	if !m.detail || !strings.Contains(viewText(m), "agent no longer listed") {
		t.Errorf("open detail does not say the agent is no longer listed after its record was removed:\n%s", viewText(m))
	}
}

func TestLiveAgentWithoutOpenRecordMissingFromNextListing(t *testing.T) {
	manager := liveAgent("manager", "/home/me/work", "busy", 1)
	sub := liveAgent("sub", "/home/me/sub", "busy", 1)
	sub.LaunchedBy = "recado://local/manager"
	current := []agents.Agent{manager, sub}
	var asked []bool
	source := func(withGone bool) ([]agents.Agent, []error, error) {
		asked = append(asked, withGone)
		return current, nil, nil
	}
	m := testModelWithRecords(source, func() ([]LaunchRecord, error) { return nil, nil })
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	finishRecords(t, m, loadOnce(t, m))
	if !hasRow(m.rows, "sub") {
		t.Fatalf("live row without a launch record not shown: %+v", m.rows)
	}

	current = []agents.Agent{manager}
	_, load := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	_, next := m.Update(load())
	if hasRow(m.rows, "sub") {
		t.Errorf("row stayed after the live agent was missing without an open launch record: %+v", m.rows)
	}
	if m.machines[0].refreshing {
		t.Error("model asked at once for gone agents for a live agent without an open launch record")
	}
	finishRecords(t, m, next)
	if len(asked) != 2 || asked[0] || asked[1] {
		t.Errorf("asked withGone = %v, want two live-only listings and no gone listing", asked)
	}
}

func TestRecordClosingWhileRowRetainedDropsRowWhenRecordsArrive(t *testing.T) {
	for _, tc := range []struct {
		name         string
		failFollowUp bool
	}{
		{name: "before second listing answers"},
		{name: "after second listing failed", failFollowUp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager := liveAgent("manager", "/home/me/work", "busy", 1)
			sub := liveAgent("sub", "/home/me/sub", "busy", 1)
			sub.LaunchedBy = "recado://local/manager"
			rec := goneRecord("local", "sub", "/home/me/sub")
			rec.Caller = "recado://local/manager"
			records := []LaunchRecord{rec}
			current := []agents.Agent{manager, sub}
			source := func(withGone bool) ([]agents.Agent, []error, error) {
				if withGone {
					if tc.failFollowUp {
						return nil, nil, errors.New("machine did not answer")
					}
					return []agents.Agent{manager}, nil, nil
				}
				return current, nil, nil
			}
			m := testModelWithRecords(source, func() ([]LaunchRecord, error) { return records, nil })
			m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
			finishRecords(t, m, loadOnce(t, m))
			selectRow(t, m, "sub")

			current = []agents.Agent{manager}
			records = nil
			_, load := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
			_, next := m.Update(load())
			if !hasRow(m.rows, "sub") || m.rows[m.selected].ID != "sub" {
				t.Fatalf("row or selection not kept while the gone answer is pending: %+v", m.rows)
			}
			if !m.machines[0].refreshing {
				t.Fatal("model did not ask the machine at once for gone agents")
			}
			msg := next()
			batch, ok := msg.(tea.BatchMsg)
			if !ok || len(batch) != 2 {
				t.Fatalf("follow-up returned %T, want batch of load and records", msg)
			}
			followUpLoad, recordsLoad := batch[0], batch[1]
			if tc.failFollowUp {
				_, _ = m.Update(followUpLoad())
				if !hasRow(m.rows, "sub") || m.rows[m.selected].ID != "sub" {
					t.Fatalf("row or selection lost after the failed gone listing: %+v", m.rows)
				}
			}
			_, recordsNext := m.Update(recordsLoad())
			if recordsNext != nil {
				t.Errorf("finishing a records read returned a command, want none")
			}
			if hasRow(m.rows, "sub") {
				t.Errorf("row stayed after its launch record closed: %+v", m.rows)
			}
		})
	}
}

func TestGoneAnswerDecidesLiveAgainOrNoRow(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
	}{
		{name: "live again", want: "idle"},
		{name: "machine does not know it", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager := liveAgent("manager", "/home/me/work", "busy", 1)
			sub := liveAgent("sub", "/home/me/sub", "busy", 1)
			sub.LaunchedBy = "recado://local/manager"
			liveAgain := liveAgent("sub", "/home/me/sub", "idle", 1)
			liveAgain.LaunchedBy = "recado://local/manager"
			rec := goneRecord("local", "sub", "/home/me/sub")
			rec.Caller = "recado://local/manager"
			records := []LaunchRecord{rec}
			current := []agents.Agent{manager, sub}
			answer := []agents.Agent{manager}
			if tc.want != "" {
				answer = []agents.Agent{manager, liveAgain}
			}
			source := func(withGone bool) ([]agents.Agent, []error, error) {
				if withGone {
					return answer, nil, nil
				}
				return current, nil, nil
			}
			m := testModelWithRecords(source, func() ([]LaunchRecord, error) { return records, nil })
			m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
			finishRecords(t, m, loadOnce(t, m))
			selectRow(t, m, "sub")

			current = []agents.Agent{manager}
			_, load := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
			_, next := m.Update(load())
			if !hasRow(m.rows, "sub") || m.rows[m.selected].ID != "sub" {
				t.Fatalf("row or selection lost while the gone answer is pending: %+v", m.rows)
			}
			runCommands(t, m, next)
			if tc.want == "" {
				if hasRow(m.rows, "sub") {
					t.Errorf("machine did not know the Subagent, but its row stayed: %+v", m.rows)
				}
				return
			}
			if r := rowByID(t, m.rows, "sub"); r.State != tc.want || m.rows[m.selected].ID != "sub" {
				t.Errorf("row after the live answer = %+v, selection %q, want %s selected", r, m.rows[m.selected].ID, tc.want)
			}
		})
	}
}

func runCommands(t *testing.T, m *Model, cmd tea.Cmd) []tea.Cmd {
	t.Helper()
	if cmd == nil {
		t.Fatal("no command to run")
	}
	msg := cmd()
	var msgs []tea.Msg
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			msgs = append(msgs, c())
		}
	} else {
		msgs = append(msgs, msg)
	}
	var next []tea.Cmd
	for _, msg := range msgs {
		if _, n := m.Update(msg); n != nil {
			next = append(next, n)
		}
	}
	return next
}

func TestOlderRemoteWorksWithAllAndShowsDashes(t *testing.T) {
	const script = `case " $* " in *" --all "*) ;; *) echo "missing --all: $*" >&2; exit 2;; esac
echo '{"agents":[{"id":"old","live":true}]}'`
	registry := &machine.Registry{Path: t.TempDir() + "/machines.toml", Kinds: map[string]machine.Kind{
		"ssh": func(string) []string { return []string{"/bin/sh", "-c", script, "sh"} },
	}}
	if err := registry.Add("pi", "ssh", "pi"); err != nil {
		t.Fatal(err)
	}
	source := RemoteSource(t.Context(), agents.Lister{Machines: registry}, "pi", "me")
	list, _, err := source(true)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != "old" || list[0].Live != true {
		t.Fatalf("list = %+v, want the older recado's live agent", list)
	}
	m := piModel(20)
	deliver(m, 0, nil, nil)
	deliver(m, 1, list, nil)
	r := rowByID(t, m.rows, "old")
	if r.State != "-" || r.Dir != "-" || r.Harness != "-" || r.Model != "-" || r.Age != "-" {
		t.Errorf("older payload row = %+v, want dashes for missing fields", r)
	}
}

func selectRow(t *testing.T, m *Model, id string) {
	t.Helper()
	for i, r := range m.rows {
		if r.ID == id {
			m.selected = i
			m.clamp()
			return
		}
	}
	t.Fatalf("row %q not found in %v", id, rowIDs(m.rows))
}

func hasRow(rows []Row, id string) bool {
	for _, r := range rows {
		if r.ID == id {
			return true
		}
	}
	return false
}
