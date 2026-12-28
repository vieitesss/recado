package tui

import (
	"testing"
	"time"
	"unicode"

	"github.com/vieitesss/recado/internal/agents"
)

var testNow = time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)

func ago(minutes int) string {
	return testNow.Add(-time.Duration(minutes) * time.Minute).Format(time.RFC3339Nano)
}

func liveAgent(id, dir, state string, minutesAgo int) agents.Agent {
	a := agents.Agent{
		ID: id, Address: "recado://local/" + id, Live: true,
		Harness: "claude", CWD: dir, State: state, Started: ago(120),
	}
	if state != "" {
		a.StateTS = ago(minutesAgo)
	}
	return a
}

func localGroup(list []agents.Agent) []Group {
	return []Group{{Machine: "local", Agents: list}}
}

func rowByID(t *testing.T, rows []Row, id string) Row {
	t.Helper()
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("row %q not found in %+v", id, rows)
	return Row{}
}

func TestRowsMarkWhoWaitsOnTheOwner(t *testing.T) {
	list := []agents.Agent{
		liveAgent("idle", "/home/me/one", "idle", 3),
		liveAgent("manager", "/home/me/two", "idle", 4),
		liveAgent("worker", "/home/me/three", "busy", 5),
		liveAgent("sub", "/home/me/four", "idle", 6),
	}
	list[1].LaunchedBy = "recado://local/boss"
	list[2].LaunchedBy = "recado://local/manager"
	list[3].LaunchedBy = "recado://local/idle"
	list = append(list, liveAgent("boss", "/home/me/five", "busy", 7))

	rows := BuildRows(localGroup(list), testNow, "/home/me")

	if r := rowByID(t, rows, "idle"); !r.Waiting || r.State != "WAITING" || r.Age != "3m" {
		t.Errorf("idle = %+v, want waiting for 3m", r)
	}
	// An idle agent with a busy Subagent is not waiting.
	if r := rowByID(t, rows, "manager"); r.Waiting || r.State != "idle" {
		t.Errorf("manager = %+v, want idle and not waiting", r)
	}
	// An idle Subagent never waits on the owner.
	if r := rowByID(t, rows, "sub"); r.Waiting || r.State != "idle" || r.Depth != 1 || r.Subagent {
		t.Errorf("sub = %+v, want nested idle Subagent", r)
	}
	if got := WaitingCount(rows); got != 1 {
		t.Errorf("WaitingCount = %d, want 1", got)
	}
}

func TestRowsShowAskingAgentsAsWaitingEvenSubagents(t *testing.T) {
	parent := liveAgent("parent", "/w/parent", "busy", 1)
	sub := liveAgent("sub", "/w/sub", "asking", 2)
	sub.LaunchedBy = "recado://local/parent"
	idleParent := liveAgent("idle-parent", "/w/idle", "idle", 1)
	askingChild := liveAgent("asking-child", "/w/child", "asking", 2)
	askingChild.LaunchedBy = "recado://local/idle-parent"
	rows := BuildRows(localGroup([]agents.Agent{parent, sub, idleParent, askingChild}), testNow, "/w")

	if r := rowByID(t, rows, "sub"); !r.Waiting || r.State != "WAITING" {
		t.Errorf("asking Subagent = %+v, want WAITING", r)
	}
	if r := rowByID(t, rows, "parent"); r.Waiting || r.State != "busy" {
		t.Errorf("parent of asking Subagent = %+v, want busy and not waiting", r)
	}
	if r := rowByID(t, rows, "idle-parent"); r.Waiting || r.State != "idle" {
		t.Errorf("idle parent of asking Subagent = %+v, want idle and not waiting", r)
	}
	if got := WaitingCount(rows); got != 2 {
		t.Errorf("WaitingCount = %d, want 2", got)
	}
}

func TestRowsNestSubagentsAtAnyDepth(t *testing.T) {
	top := liveAgent("top", "/w/top", "busy", 1)
	mid := liveAgent("mid", "/w/mid", "busy", 1)
	low := liveAgent("low", "/w/low", "idle", 1)
	mid.LaunchedBy = "recado://local/top"
	low.LaunchedBy = "recado://local/mid"

	rows := BuildRows(localGroup([]agents.Agent{low, mid, top}), testNow, "/home")
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	if rows[0].ID != "top" || rows[0].Depth != 0 {
		t.Errorf("rows[0] = %+v, want top at depth 0", rows[0])
	}
	if rows[1].ID != "mid" || rows[1].Depth != 1 {
		t.Errorf("rows[1] = %+v, want mid at depth 1", rows[1])
	}
	if rows[2].ID != "low" || rows[2].Depth != 2 {
		t.Errorf("rows[2] = %+v, want low at depth 2", rows[2])
	}
}

func TestRowsPutSubagentsWithoutTheirCreatorAtTheTop(t *testing.T) {
	gone := liveAgent("gone", "/w/gone", "idle", 1)
	gone.LaunchedBy = "recado://local/missing"

	remote := liveAgent("remote", "/w/remote", "idle", 1)
	remote.LaunchedBy = "recado://rpi/manager"

	localManager := liveAgent("manager", "/w/manager", "busy", 1)

	unknown := liveAgent("unknown", "/w/unknown", "idle", 1)
	unknown.LaunchedBy = "bogus/path"

	rows := BuildRows(localGroup([]agents.Agent{gone, remote, localManager, unknown}), testNow, "/home")
	for _, id := range []string{"gone", "remote", "unknown"} {
		r := rowByID(t, rows, id)
		if r.Depth != 0 || !r.Subagent {
			t.Errorf("%s = %+v, want top-level row marked subagent", id, r)
		}
	}
	if r := rowByID(t, rows, "manager"); r.Depth != 0 || r.Subagent {
		t.Errorf("manager = %+v, want ordinary top-level row", r)
	}
}

func TestRowsBreakCreatorCycles(t *testing.T) {
	a := liveAgent("a", "/w/a", "idle", 1)
	b := liveAgent("b", "/w/b", "idle", 1)
	a.LaunchedBy = "recado://local/b"
	b.LaunchedBy = "recado://local/a"
	self := liveAgent("self", "/w/self", "idle", 1)
	self.LaunchedBy = "recado://local/self"

	rows := BuildRows(localGroup([]agents.Agent{a, b, self}), testNow, "/home")
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	for _, id := range []string{"a", "b", "self"} {
		r := rowByID(t, rows, id)
		if r.Depth != 0 || !r.Subagent {
			t.Errorf("%s = %+v, want top-level row marked subagent", id, r)
		}
	}
}

func TestRowsOrderWaitingFirstThenStable(t *testing.T) {
	recent := liveAgent("recent", "/w/recent", "idle", 3)
	middle := liveAgent("middle", "/w/middle", "idle", 5)
	oldest := liveAgent("oldest", "/w/oldest", "idle", 14)
	busyZ := liveAgent("busy-z", "/w/z", "busy", 2)
	busyA := liveAgent("busy-a", "/w/a", "busy", 2)
	goneIdle := liveAgent("gone-idle", "/w/gone", "idle", 20)
	goneIdle.Live = false

	list := []agents.Agent{recent, busyZ, middle, busyA, oldest, goneIdle}
	rows := BuildRows(localGroup(list), testNow, "/home")

	want := []string{"oldest", "middle", "recent", "busy-a", "busy-z", "gone-idle"}
	if len(rows) != len(want) {
		t.Fatalf("rows = %d, want %d", len(rows), len(want))
	}
	for i, id := range want {
		if rows[i].ID != id {
			t.Errorf("rows[%d] = %q, want %q (all: %v)", i, rows[i].ID, id, rowIDs(rows))
		}
	}

	later := testNow.Add(10 * time.Minute)
	rowsLater := BuildRows(localGroup([]agents.Agent{oldest, busyZ, recent, busyA, middle, goneIdle}), later, "/home")
	// The ages changed, but not the order.
	for i := range want {
		if rowsLater[i].ID != want[i] {
			t.Errorf("after time passed rows[%d] = %q, want %q", i, rowsLater[i].ID, want[i])
		}
	}
}

func rowIDs(rows []Row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

func TestRowsFormatColumns(t *testing.T) {
	a := liveAgent("a", "/home/me/dotfiles", "idle", 14)
	a.Model = "anthropic/claude-opus-5-6"
	a.Harness = "pi"
	a.StateTS = ago(14)
	b := liveAgent("b", "/home/me/work", "", 0)
	b.Model = ""
	b.Harness = ""
	b.StateTS = ""
	b.Started = ""
	b.State = ""
	c := liveAgent("c", "/home/me/site", "busy", 3)
	c.Model = "claude-sonnet-4-5"
	c.Harness = "opencode"
	c.StateTS = ago(120)
	c.Started = ""
	d := liveAgent("d", "/home/me/old", "idle", 9)
	d.Model = "deepseek-v4.1"
	d.Harness = "agy"
	d.StateTS = ago(3 * 24 * 60)
	d.Started = ago(3 * 24 * 60)

	rows := BuildRows(localGroup([]agents.Agent{a, b, c, d}), testNow, "/home/me")
	if r := rowByID(t, rows, "a"); r.Dir != "~/dotfiles" || r.Harness != "Pi" || r.Model != "opus-5-6" || r.Age != "14m" {
		t.Errorf("a = %+v", r)
	}
	if r := rowByID(t, rows, "b"); r.Dir != "~/work" || r.Harness != "-" || r.Model != "-" || r.Age != "-" || r.State != "-" {
		t.Errorf("b = %+v, want missing values as -", r)
	}
	if r := rowByID(t, rows, "c"); r.Harness != "OC" || r.Model != "sonnet-4-5" || r.Age != "2h" {
		t.Errorf("c = %+v", r)
	}
	if r := rowByID(t, rows, "d"); r.Harness != "AG" || r.Age != "3d" {
		t.Errorf("d = %+v", r)
	}
}

func TestRowsFutureStateShowsZeroAge(t *testing.T) {
	a := liveAgent("future", "/w/future", "idle", 1)
	a.StateTS = testNow.Add(5 * time.Minute).Format(time.RFC3339Nano)
	rows := BuildRows(localGroup([]agents.Agent{a}), testNow, "/home")
	if r := rowByID(t, rows, "future"); r.Age != "0s" {
		t.Errorf("future state age = %q, want 0s", r.Age)
	}
}

func TestRowsHarnessAbbreviations(t *testing.T) {
	for harness, want := range map[string]string{
		"claude": "CC", "pi": "Pi", "opencode": "OC", "agy": "AG", "codex": "CX", "": "-",
	} {
		a := liveAgent("a", "/w", "idle", 1)
		a.Harness = harness
		rows := BuildRows(localGroup([]agents.Agent{a}), testNow, "/home")
		if got := rows[0].Harness; got != want {
			t.Errorf("harness %q shows %q, want %q", harness, got, want)
		}
	}
}

func TestRowsSanitizeControlCharacters(t *testing.T) {
	a := liveAgent("a", "/tmp/dir\nFAKE_ROW", "idle", 1)
	a.Model = "mod\nLINE2"
	a.Harness = "custom\tharness\x1b[31m"
	b := liveAgent("b", "/tmp/a\tb\tc", "busy\x1b[0m", 1)
	c := liveAgent("c", "/tmp/\x1b[31mRED\x1b[0m/dir", "idle", 1)
	d := liveAgent("d", "/tmp/\x1b]0;title\aX", "idle", 1)
	e := liveAgent("e", "/tmp/\u009b31mY\u009b0m", "idle", 1)

	rows := BuildRows(localGroup([]agents.Agent{a, b, c, d, e}), testNow, "/home")
	if r := rowByID(t, rows, "a"); r.Dir != "/tmp/dir FAKE_ROW" || r.Model != "mod LINE2" || r.Harness != "custom harness[31m" {
		t.Errorf("a = %+v, want control characters gone", r)
	}
	if r := rowByID(t, rows, "b"); r.Dir != "/tmp/a b c" || r.State != "busy[0m" {
		t.Errorf("b = %+v, want tab as space and control gone", r)
	}
	if r := rowByID(t, rows, "c"); r.Dir != "/tmp/[31mRED[0m/dir" {
		t.Errorf("c = %+v, want escape control gone", r)
	}
	if r := rowByID(t, rows, "d"); r.Dir != "/tmp/]0;titleX" {
		t.Errorf("d = %+v, want escape and bell gone", r)
	}
	if r := rowByID(t, rows, "e"); r.Dir != "/tmp/31mY0m" {
		t.Errorf("e = %+v, want C1 controls gone", r)
	}
	for _, r := range rows {
		for _, s := range []string{r.State, r.Dir, r.Harness, r.Model, r.Age} {
			for _, ch := range s {
				if !unicode.IsPrint(ch) {
					t.Errorf("row %s has unprintable %q in %q", r.ID, ch, s)
				}
			}
		}
	}
}
